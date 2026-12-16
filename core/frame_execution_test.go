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
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// signedFrameSequence builds a real key || zero || (v || r || s) proof.
// The signed digest commits to the exact frame list and witness length.
func signedFrameSequence(t *testing.T, amsterdam bool, tail []types.Frame) (*vm.EVM, *state.StateDB, *types.Transaction, *Message) {
	t.Helper()
	db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	evm := new7851EVM(t, db, true, amsterdam)
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	addr := crypto.PubkeyToAddress(key.PublicKey)
	db.AddBalance(addr, uint256.NewInt(20000000), tracing.BalanceIncreaseGenesisBalance)
	verifier := params.Secp256k1VerifierAddress
	proof := make([]byte, 129)
	copy(proof[12:32], addr[:])
	frames := []types.Frame{
		{Mode: types.ModeProof, Target: &verifier, Data: proof, GasLimits: types.Limits{Execution: 4000}},
		{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 100}},
	}
	frames = append(frames, tail...)
	for i := range frames {
		if frames[i].Value == nil {
			frames[i].Value = new(uint256.Int)
		}
	}
	cfg := evm.ChainConfig()
	signer := types.MakeSigner(cfg, evm.Context.BlockNumber, evm.Context.Time)
	body := &types.FrameTx{ChainID: uint256.MustFromBig(cfg.ChainID), Sender: addr, Frames: frames, Fees: types.Fees{MaxFee: uint256.NewInt(5000000), MaxPriorityFeePerGas: uint256.NewInt(3)}}
	h := signer.Hash(types.NewTx(body))
	sig, err := crypto.Sign(h[:], key)
	require.NoError(t, err)
	proof[64] = sig[64]
	copy(proof[65:], sig[:64])
	tx := types.NewTx(body)
	msg, err := FrameTransactionToMessage(tx, signer, evm.Context.BaseFee)
	require.NoError(t, err)
	require.Equal(t, h, msg.FrameSigHash)
	db.SetTxContext(tx.Hash(), 0, 1)
	return evm, db, tx, msg
}

func TestFrameProtocolVerifierWarmth(t *testing.T) {
	// The proof in signedFrameSequence uses the secp256k1 verifier. Its
	// private warm set must not leak into the two following BALANCE reads.
	for _, amsterdam := range []bool{false, true} {
		cold := params.ColdAccountAccessCostEIP2929
		if amsterdam {
			cold = params.ColdAccountAccessAmsterdam
		}
		for _, verifier := range []common.Address{params.Secp256k1VerifierAddress, params.LeanSphincsVerifierAddress} {
			target := common.Address{0xaa}
			frame := types.Frame{Mode: types.ModeDefault, Target: &target, GasLimits: types.Limits{Execution: 10000}}
			evm, db, _, msg := signedFrameSequence(t, amsterdam, []types.Frame{frame, frame})
			code := append([]byte{byte(vm.PUSH20)}, verifier[:]...)
			db.SetCode(target, append(code, byte(vm.BALANCE), byte(vm.STOP)), tracing.CodeChangeUnspecified)
			result, err := ApplyMessage(evm, msg, nil)
			require.NoError(t, err)
			require.Len(t, result.FrameReceipts, 4)
			// Each entry pays for its target, PUSH20 and the account read.
			require.Equal(t, 2*cold+3, result.FrameReceipts[2].GasUsed)
			require.Equal(t, 2*params.WarmStorageReadCostEIP2929+3, result.FrameReceipts[3].GasUsed)
		}
	}
}

func TestFrameExecutionBatch(t *testing.T) {
	bob, revert, carol, after := common.Address{2}, common.Address{3}, common.Address{4}, common.Address{5}
	for _, a := range []bool{false, true} {
		for _, batch := range []bool{false, true} {
			limits := types.Limits{Execution: 45000}
			if a {
				limits.State = 183600
			}
			var flag uint64
			if batch {
				flag = types.AtomicBatchFlag
			}
			evm, db, _, msg := signedFrameSequence(t, a, []types.Frame{
				{Mode: types.ModeSender, Flags: flag, Target: &bob, Value: uint256.NewInt(10), GasLimits: limits},
				{Mode: types.ModeSender, Flags: flag, Target: &revert, GasLimits: limits},
				{Mode: types.ModeSender, Target: &carol, Value: uint256.NewInt(20), GasLimits: limits},
				{Mode: types.ModeDefault, Target: &after, GasLimits: limits},
			})
			db.SetCode(revert, []byte{byte(vm.PUSH0), byte(vm.PUSH0), byte(vm.REVERT)}, tracing.CodeChangeUnspecified)
			// LOG1(origin) also verifies the caller switch back to ENTRY_POINT.
			db.SetCode(after, []byte{byte(vm.ORIGIN), byte(vm.PUSH0), byte(vm.PUSH0), byte(vm.LOG1)}, tracing.CodeChangeUnspecified)
			st := newStateTransition(evm, msg, NewGasPool(60000000))
			require.NoError(t, st.preCheckFrame(evm.GetRules()))
			st.prepareFrameState(evm.GetRules())
			payer, receipts, err := st.applyFrames()
			require.NoError(t, err)
			require.Equal(t, msg.From, *payer)
			require.Len(t, receipts, 6)
			require.Equal(t, uint64(4000), receipts[0].GasUsed)
			require.Equal(t, uint64(100), receipts[1].GasUsed)
			require.Equal(t, uint64(1), receipts[2].Status)
			require.Equal(t, uint64(0), receipts[3].Status)
			require.Equal(t, uint64(1), receipts[5].Status)
			require.Len(t, receipts[5].Logs, 1)
			require.Equal(t, types.AddressClaimKey(params.FrameTxEntryPoint), receipts[5].Logs[0].Topics[0])
			require.Equal(t, uint64(1), db.GetNonce(msg.From))
			if batch {
				require.True(t, db.GetBalance(bob).IsZero())
				require.True(t, db.GetBalance(carol).IsZero())
				require.Zero(t, receipts[2].StateGasUsed)
				require.NotZero(t, receipts[2].GasUsed)
				require.Equal(t, uint64(2), receipts[4].Status)
				require.Zero(t, receipts[4].GasUsed)
				require.Zero(t, receipts[4].StateGasUsed)
			} else {
				require.Equal(t, uint64(10), db.GetBalance(bob).Uint64())
				require.Equal(t, uint64(20), db.GetBalance(carol).Uint64())
				require.Equal(t, uint64(1), receipts[4].Status)
				require.Equal(t, limits.State, receipts[2].StateGasUsed)
			}
		}
	}
}

func TestFrameExecutionPrefix(t *testing.T) {
	evm, db, _, msg := signedFrameSequence(t, false, []types.Frame{{Mode: types.ModeVerify, GasLimits: types.Limits{Execution: 100}}})
	pool := NewGasPool(60000000)
	original := *pool
	// The third frame cannot approve anything. Prefix simulation stops
	// after the payer and does not execute that frame.
	for _, fee := range []int64{0, 100000} {
		evm.Context.BaseFee = big.NewInt(fee)
		result, err := ApplyFramePrefix(evm, msg, pool, 2)
		require.NoError(t, err)
		require.Equal(t, FramePrefixResult{Payer: msg.From, PayerFrame: 1}, *result)
		require.Equal(t, original, *pool)
		require.Zero(t, db.GetNonce(msg.From))
		require.Equal(t, uint64(20000000), db.GetBalance(msg.From).Uint64())
		require.Nil(t, evm.FrameContext)
	}
	for _, end := range []int{-1, 0, 3} {
		_, err := ApplyFramePrefix(evm, msg, pool, end)
		require.ErrorIs(t, err, ErrFrameTxInvalidExecution)
	}
	bad := *msg
	bad.Frames = append([]types.Frame(nil), msg.Frames...)
	bad.Frames[0].Data = make([]byte, 129)
	copy(bad.Frames[0].Data, msg.Frames[0].Data[:32])
	_, err := ApplyFramePrefix(evm, &bad, pool, 1)
	require.ErrorIs(t, err, ErrFrameTxInvalidExecution)
}
