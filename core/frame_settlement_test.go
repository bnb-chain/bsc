// Copyright 2026 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package core

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestFrameFeeSplit(t *testing.T) {
	maximum := new(uint256.Int).SetAllOne()
	for _, tc := range []struct {
		name                  string
		gas                   uint64
		base                  *big.Int
		cap                   *uint256.Int
		escrow, tip, returned uint64
	}{
		{"uncapped", 60000, nil, uint256.NewInt(3), 250000, 180000, 70000},
		{"capped", 90000, big.NewInt(0), uint256.NewInt(3), 250000, 250000, 0},
		{"remainder", 90000, big.NewInt(0), uint256.NewInt(3), 250001, 250001, 0},
		{"base burn", 40000, big.NewInt(2), uint256.NewInt(3), 250000, 120000, 50000},
		{"overflowing tip product", 2, big.NewInt(1), maximum, 51, 49, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tip, returned, err := FrameFeeSplit(tc.gas, tc.base, tc.cap, uint256.NewInt(tc.escrow))
			require.NoError(t, err)
			require.Equal(t, *uint256.NewInt(tc.tip), tip)
			require.Equal(t, *uint256.NewInt(tc.returned), returned)
		})
	}
	for _, base := range []*big.Int{big.NewInt(-1), big.NewInt(26), maximum.ToBig(), new(big.Int).Lsh(big.NewInt(1), 256)} {
		_, _, err := FrameFeeSplit(2, base, uint256.NewInt(3), uint256.NewInt(50))
		require.ErrorIs(t, err, ErrFrameTxInvalidExecution)
	}
}

// Reserve exactly 100,000 execution gas. The independent payer has just
// enough to cover the quote. Use a nonzero host blob price throughout.
func newFrameSettlement(t *testing.T, amsterdam bool, stateLimit uint64, extra ...types.Frame) *stateTransition {
	t.Helper()
	db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	cfg := *params.MergedTestChainConfig
	cfg.Parlia = new(params.ParliaConfig)
	cfg.ChainID = big.NewInt(56)
	cfg.PtolemyIITime = new(uint64)
	cfg.AmsterdamTime = nil
	base := params.TxGas
	if amsterdam {
		cfg.AmsterdamTime = new(uint64)
		base = params.FrameTxIntrinsicGas
	}
	ctx := vm.BlockContext{BlockNumber: big.NewInt(1), Random: &common.Hash{}, Coinbase: common.Address{3}, BaseFee: big.NewInt(0), BlobBaseFee: big.NewInt(123)}
	evm := vm.NewEVM(ctx, db, &cfg, vm.Config{})
	t.Cleanup(evm.Release)
	payer := common.Address{2}
	tx := &types.FrameTx{
		Sender: common.Address{1}, Nonce: 7, ChainID: uint256.NewInt(56),
		Frames: []types.Frame{
			{Mode: types.ModeDefault, Flags: types.ApproveExecution, GasLimits: types.Limits{Execution: 5000, State: stateLimit}, Value: new(uint256.Int)},
			{Mode: types.ModeVerify, Target: &payer, Flags: types.ApprovePayment, GasLimits: types.Limits{Execution: 95000 - base - 2*params.FrameTxPerFrameGas}, Value: new(uint256.Int)},
		},
		Fees: types.Fees{MaxFee: uint256.NewInt(250000), MaxPriorityFeePerGas: uint256.NewInt(3)},
	}
	for _, frame := range extra {
		tx.Frames[1].GasLimits.Execution -= params.FrameTxPerFrameGas + frame.GasLimits.Execution
		tx.Frames = append(tx.Frames, frame)
	}
	msg, err := FrameTransactionToMessage(types.NewTx(tx), types.MakeSigner(&cfg, ctx.BlockNumber, ctx.Time), ctx.BaseFee)
	require.NoError(t, err)
	db.SetNonce(tx.Sender, tx.Nonce, tracing.NonceChangeUnspecified)
	db.SetNonce(payer, 13, tracing.NonceChangeUnspecified)
	st := newStateTransition(evm, msg, NewGasPool(max(100000, stateLimit)))
	require.NoError(t, st.preCheckFrame(evm.GetRules()))
	require.Equal(t, uint64(100000), st.frameQuote.Execution)
	require.Equal(t, uint256.NewInt(250000), st.frameMaxCost)
	db.SetBalance(payer, st.frameMaxCost, tracing.BalanceChangeUnspecified)
	evm.FrameContext = &vm.FrameContext{Sender: msg.From, Nonce: msg.Nonce, MaxCost: st.frameMaxCost, Frames: msg.Frames}
	return st
}

func approveFrameSettlement(t *testing.T, st *stateTransition) {
	t.Helper()
	fc := st.evm.FrameContext
	require.NoError(t, vm.FrameApprove(st.evm, fc, &vm.GasBudget{}, types.ApproveExecution))
	fc.CurrentFrame++
	require.NoError(t, vm.FrameApprove(st.evm, fc, &vm.GasBudget{}, types.ApprovePayment))
	require.True(t, st.state.GetBalance(*fc.Payer).IsZero())
}

func TestFrameSettlementEscrow(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		for _, tc := range []struct{ gas, tip, returned uint64 }{{60000, 180000, 70000}, {90000, 250000, 0}} {
			st := newFrameSettlement(t, amsterdam, 0)
			approveFrameSettlement(t, st)
			receipts := []types.FrameReceipt{{Status: 1, GasUsed: 5000}, {Status: 1, GasUsed: tc.gas - 5000 - st.frameQuote.Intrinsic}}
			used, peak, _, err := st.settleFrameGas(receipts)
			require.NoError(t, err)
			require.Equal(t, tc.gas, used)
			require.Equal(t, tc.gas, peak)
			require.Equal(t, tc.gas, st.gp.CumulativeUsed())
			require.Equal(t, tc.gas, st.gp.Used())
			require.Equal(t, uint256.NewInt(tc.tip), st.state.GetBalance(consensus.SystemAddress))
			require.True(t, st.state.GetBalance(st.evm.Context.Coinbase).IsZero())
			fc := st.evm.FrameContext
			require.Equal(t, uint256.NewInt(tc.returned), st.state.GetBalance(*fc.Payer))
			require.Equal(t, uint64(8), st.state.GetNonce(fc.Sender))
			require.Equal(t, uint64(13), st.state.GetNonce(*fc.Payer))
		}
		st := newFrameSettlement(t, amsterdam, 0)
		fc := st.evm.FrameContext
		payer := *fc.Frames[1].Target
		st.state.SetBalance(payer, uint256.NewInt(249999), tracing.BalanceChangeUnspecified)
		require.NoError(t, vm.FrameApprove(st.evm, fc, &vm.GasBudget{}, types.ApproveExecution))
		fc.CurrentFrame++
		require.ErrorIs(t, vm.FrameApprove(st.evm, fc, &vm.GasBudget{}, types.ApprovePayment), vm.ErrExecutionReverted)
		require.Nil(t, fc.Payer)
		require.Equal(t, uint64(7), st.state.GetNonce(fc.Sender))
		require.Equal(t, uint256.NewInt(249999), st.state.GetBalance(payer))
	}
}

func TestFrameSettlementRefundAndFloor(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		for _, floor := range []uint64{80000, 95000} {
			st := newFrameSettlement(t, amsterdam, 0)
			approveFrameSettlement(t, st)
			st.state.AddRefund(15000)
			st.frameQuote.Floor = floor
			type change struct {
				old, next uint64
				reason    tracing.GasChangeReason
			}
			var changes []change
			st.evm.Config.Tracer = &tracing.Hooks{OnGasChangeV2: func(old, next tracing.Gas, reason tracing.GasChangeReason) {
				changes = append(changes, change{old.Execution, next.Execution, reason})
			}}
			receipts := []types.FrameReceipt{{GasUsed: 5000}, {GasUsed: st.msg.Frames[1].GasLimits.Execution}}
			used, peak, usage, err := st.settleFrameGas(receipts)
			require.NoError(t, err)
			require.Equal(t, max(floor, uint64(85000)), used)
			require.Equal(t, uint64(100000), peak)
			require.Equal(t, used, st.gp.CumulativeUsed())
			if amsterdam {
				require.Equal(t, &tracing.TxGasUsage{Block: tracing.Gas{Execution: 100000}, Refund: 15000}, usage)
				require.Equal(t, uint64(100000), st.gp.Used())
			} else {
				require.Nil(t, usage)
				require.Equal(t, used, st.gp.Used())
			}
			want := []change{{0, 15000, tracing.GasChangeTxRefunds}}
			if floor == 95000 {
				want = append(want, change{15000, 5000, tracing.GasChangeTxDataFloor})
			}
			want = append(want, change{100000 - used, 0, tracing.GasChangeTxLeftOverReturned})
			require.Equal(t, want, changes)
		}
	}
}

func TestFrameSettlementRefill(t *testing.T) {
	st := newFrameSettlement(t, true, 180000)
	approveFrameSettlement(t, st)
	fc := st.evm.FrameContext
	// The second frame removes some storage paid for by the first.
	fc.CurrentFrame = 0
	slot := vm.FrameChargeKey{Address: fc.Sender}
	fc.SetChargeOwner(slot)
	fc.Receipts = []types.FrameReceipt{{Status: 1, GasUsed: 1000, StateGasUsed: 180000}, {Status: 1, GasUsed: 2000}}
	fc.CurrentFrame++
	require.Zero(t, fc.CreditStateRefund(slot, 30000))
	st.state.AddRefund(200000)
	st.frameQuote.Floor = 14000
	used, peak, usage, err := st.settleFrameGas(fc.Receipts)
	require.NoError(t, err)
	// The capped refund exceeds execution. Charge floor plus net state.
	require.Equal(t, uint64(164000), used)
	require.Equal(t, uint64(165950), peak)
	require.Equal(t, &tracing.TxGasUsage{Block: tracing.Gas{Execution: 15950, State: 150000}, Refund: 33190}, usage)
	require.Equal(t, uint64(150000), st.gp.Used())
	require.Equal(t, used, st.gp.CumulativeUsed())
}

// A rolled-back batch still pays for the two executed frames. Its skipped
// tail and the state growth that was rolled back contribute no gas.
func TestFrameSettlementAtomicBatch(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		inside := types.Frame{Mode: types.ModeSender, Flags: types.AtomicBatchFlag, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 10000}}
		last := inside
		last.Flags = 0
		st := newFrameSettlement(t, amsterdam, 0, inside, inside, last)
		approveFrameSettlement(t, st)
		receipts := []types.FrameReceipt{
			{Status: 1, GasUsed: 2000}, {Status: 1, GasUsed: 3000},
			{Status: 1, GasUsed: 4000}, {Status: 0, GasUsed: 9000}, {Status: 2},
		}
		used, _, _, err := st.settleFrameGas(receipts)
		require.NoError(t, err)
		require.Equal(t, st.frameQuote.Intrinsic+18000, used)
		require.Equal(t, used, st.gp.Used())
		require.Equal(t, uint256.NewInt(used*3), st.state.GetBalance(consensus.SystemAddress))
	}
}

func TestFrameSettlementInvalid(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		st := newFrameSettlement(t, amsterdam, 0)
		pool := st.gp.Snapshot()
		check := func(receipts []types.FrameReceipt) {
			_, _, _, err := st.settleFrameGas(receipts)
			require.ErrorIs(t, err, ErrFrameTxInvalidExecution)
			require.Equal(t, pool, st.gp)
			require.True(t, st.state.GetBalance(consensus.SystemAddress).IsZero())
		}
		check([]types.FrameReceipt{{}, {}})
		snap := st.state.Snapshot()
		approveFrameSettlement(t, st)
		check([]types.FrameReceipt{{}})
		check([]types.FrameReceipt{{GasUsed: 5001}, {}})
		check([]types.FrameReceipt{{}, {StateGasUsed: 1}})
		st.evm.Context.BaseFee = big.NewInt(100)
		check([]types.FrameReceipt{{}, {}})
		payer := *st.evm.FrameContext.Payer
		require.True(t, st.state.GetBalance(payer).IsZero())
		st.state.RevertToSnapshot(snap)
		require.Equal(t, uint256.NewInt(250000), st.state.GetBalance(payer))
		require.Equal(t, uint64(7), st.state.GetNonce(st.msg.From))
	}
}
