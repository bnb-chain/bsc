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

package vm

import (
	"math"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func frameInstructionEVM(t *testing.T, ptolemy, amsterdam bool) *EVM {
	t.Helper()
	cfg := *params.MergedTestChainConfig
	cfg.Ethash, cfg.Parlia = nil, new(params.ParliaConfig)
	if ptolemy {
		cfg.PtolemyIITime = new(uint64)
	}
	if amsterdam {
		at := uint64(1)
		cfg.AmsterdamTime = &at
	}
	db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	evm := NewEVM(diffBlockCtx(false), db, &cfg, Config{})
	t.Cleanup(evm.Release)
	require.Equal(t, ptolemy, evm.chainRules.IsPtolemyII)
	require.Equal(t, amsterdam, evm.chainRules.IsAmsterdam)
	return evm
}

func TestFrameInstructionFork(t *testing.T) {
	// Construct a P EVM first so a mutated global table is visible to the
	// otherwise identical non-P EVM that follows.
	for _, amsterdam := range []bool{false, true} {
		for _, ptolemy := range []bool{true, false} {
			evm := frameInstructionEVM(t, ptolemy, amsterdam)
			table, err := LookupInstructionSet(evm.chainRules)
			require.NoError(t, err)
			require.Equal(t, amsterdam, table[SLOTNUM].HasCost())
			for _, op := range []OpCode{APPROVE, TXPARAM, FRAMEDATALOAD, FRAMEDATACOPY, FRAMEPARAM, HASCLAIM} {
				require.Equal(t, op, StringToOp(op.String()))
				require.Equal(t, ptolemy, table[op].HasCost(), op.String())
				require.Equal(t, ptolemy, evm.table[op].HasCost(), op.String())
				addr := common.Address{1}
				evm.StateDB.SetCode(addr, asm(PUSH0, PUSH0, PUSH0, PUSH0, op), tracing.CodeChangeUnspecified)
				_, _, err := evm.Call(common.Address{}, addr, nil, NewGasBudget(1000, 0), new(uint256.Int))
				if ptolemy {
					require.ErrorIs(t, err, errNoFrameContext)
				} else {
					require.ErrorAs(t, err, new(*ErrInvalidOpCode))
				}
			}
		}
	}
}

// frameWord executes code leaving a word on the stack and returns that word.
func frameWord(t *testing.T, evm *EVM, code []byte) common.Hash {
	t.Helper()
	target := evm.FrameContext.CurrentTarget()
	evm.StateDB.SetCode(target, asm(code, PUSH0, MSTORE, PUSH1, 32, PUSH0, RETURN), tracing.CodeChangeUnspecified)
	out, _, err := evm.Call(common.Address{}, target, nil, NewFrameGasBudget(100_000, 999), new(uint256.Int))
	require.NoError(t, err)
	require.Len(t, out, 32)
	return common.Hash(out)
}

func TestFrameInstructionParams(t *testing.T) {
	evm := frameInstructionEVM(t, true, true)
	sender := common.HexToAddress("0xabc")
	fc := &FrameContext{
		Sender: sender, Nonce: 7, MaxPriorityFeePerGas: uint256.NewInt(8), MaxFee: uint256.NewInt(9),
		SigHash: common.HexToHash("0x10"), CurrentFrame: 2,
		Frames: []types.Frame{
			{Mode: types.ModeProof, Data: make([]byte, 96)},
			{Mode: types.ModeSender, Flags: types.AtomicBatchFlag, Data: []byte{1, 2, 3}, GasLimits: types.Limits{Execution: 555, State: 777}, Value: uint256.NewInt(11)},
			{Mode: types.ModeSender}, {Mode: types.ModeDefault},
		},
		Receipts: []types.FrameReceipt{{}, {Status: 1, GasUsed: 13, StateGasUsed: 14}},
	}
	evm.SetTxContext(TxContext{FrameContext: fc})
	for _, traced := range []bool{false, true} {
		if traced {
			evm.Config.Tracer = new(tracing.Hooks)
		}
		for selector, want := range map[byte]uint64{0: 6, 1: 7, 2: 0xabc, 3: 8, 4: 9, 7: 0, 8: 0x10, 9: 4, 10: 2, 11: 999} {
			require.Equal(t, common.Hash(uint256.NewInt(want).Bytes32()), frameWord(t, evm, asm(PUSH1, selector, TXPARAM)))
		}
		for selector, want := range []uint64{0xabc, 555, 2, 4, 3, 1, 0, 1, 11, 777, 13, 14} {
			require.Equal(t, common.Hash(uint256.NewInt(want).Bytes32()), frameWord(t, evm, asm(PUSH1, selector, PUSH1, 1, FRAMEPARAM)))
		}
		require.Equal(t, common.Hash{31: 96}, frameWord(t, evm, asm(PUSH1, 4, PUSH0, FRAMEPARAM)))
		require.Equal(t, common.Hash{}, frameWord(t, evm, asm(PUSH0, BLOBHASH)))
		require.Equal(t, common.Hash{2, 3}, frameWord(t, evm, asm(PUSH1, 1, PUSH1, 1, FRAMEDATALOAD)))
		require.Equal(t, common.Hash{}, frameWord(t, evm, asm(PUSH1, 1, PUSH0, NOT, FRAMEDATALOAD)))
		code := asm(PUSH1, 1, PUSH1, 4, PUSH1, 1, PUSH1, 2, FRAMEDATACOPY, PUSH0, MLOAD)
		require.Equal(t, common.Hash{0, 0, 2, 3}, frameWord(t, evm, code))
	}
	for _, code := range [][]byte{
		asm(PUSH1, 5, TXPARAM), asm(PUSH0, NOT, TXPARAM),
		asm(PUSH1, 12, PUSH1, 1, FRAMEPARAM), asm(PUSH0, PUSH1, 4, FRAMEPARAM),
		asm(PUSH0, PUSH0, NOT, FRAMEPARAM), asm(PUSH1, 5, PUSH1, 2, FRAMEPARAM),
		asm(PUSH1, 10, PUSH1, 3, FRAMEPARAM), asm(PUSH1, 11, PUSH1, 2, FRAMEPARAM),
		asm(PUSH0, PUSH0, FRAMEDATALOAD), asm(PUSH0, PUSH1, 1, PUSH0, PUSH0, FRAMEDATACOPY),
	} {
		evm.StateDB.SetCode(sender, code, tracing.CodeChangeUnspecified)
		_, _, err := evm.Call(common.Address{}, sender, nil, NewFrameGasBudget(1000, 0), new(uint256.Int))
		require.ErrorIs(t, err, errInvalidTxParam, "code %x", code)
	}
}

func TestFrameInstructionHasClaim(t *testing.T) {
	evm := frameInstructionEVM(t, true, false)
	verifier := common.Address{1}
	first := types.Frame{Mode: types.ModeProof, Target: &verifier, Data: make([]byte, 64)}
	second := types.Frame{Mode: types.ModeProof, Target: &verifier, Data: make([]byte, 64)}
	first.Data[31], second.Data[31], second.Data[63] = 1, 2, 3
	fc := &FrameContext{Sender: common.Address{2}, SigHash: common.Hash{31: 4}, CurrentFrame: 3,
		Frames: []types.Frame{first, second, first, {Mode: types.ModeVerify}}}
	fc.Claims = types.FrameTxClaims(fc.Frames, fc.Sender, fc.SigHash)
	require.Len(t, fc.Claims, 2)
	evm.SetTxContext(TxContext{FrameContext: fc})
	word := types.AddressClaimKey(verifier)
	query := func(key, msg byte) common.Hash {
		return frameWord(t, evm, asm(PUSH1, msg, PUSH1, key, PUSH32, word[:], HASCLAIM))
	}
	require.Equal(t, common.Hash{31: 1}, query(1, 4))
	require.Equal(t, common.Hash{31: 1}, query(2, 3))
	require.Equal(t, common.Hash{}, query(2, 4))
	require.Equal(t, common.Hash{}, query(1, 0)) // only the proof encoding substitutes a zero digest
	word[0] = 1
	require.Equal(t, common.Hash{}, query(1, 4))
}

// Only payment approval can create the sender. Run the actual opcode in a
// static VERIFY call with exactly enough gas for its pushes and account cost.
func TestFrameApproveAccountGas(t *testing.T) {
	for _, tc := range []struct {
		name                string
		amsterdam, existing bool
		execution, state    uint64
		fail                bool
	}{
		{"P/empty", false, false, 25000, 0, false},
		{"P/short", false, false, 24999, 0, true},
		{"P/funded", false, true, 0, 0, false},
		{"A/empty", true, false, 0, 183600, false},
		{"A/short", true, false, 100000, 183599, true},
		{"A/funded", true, true, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evm := frameInstructionEVM(t, true, tc.amsterdam)
			sender, payer := common.Address{1}, common.Address{2}
			fc := &FrameContext{Sender: sender, MaxCost: uint256.NewInt(90), Frames: []types.Frame{
				{Mode: types.ModeVerify, Flags: types.ApproveExecution},
				{Mode: types.ModeVerify, Flags: types.ApprovePayment, Target: &payer},
			}}
			evm.SetTxContext(TxContext{FrameContext: fc})
			if tc.existing {
				evm.StateDB.SetBalance(sender, uint256.NewInt(1), tracing.BalanceChangeUnspecified)
			}
			evm.StateDB.SetBalance(payer, uint256.NewInt(100), tracing.BalanceChangeUnspecified)
			evm.StateDB.SetCode(payer, asm(PUSH1, 1, PUSH0, PUSH0, APPROVE, INVALID), tracing.CodeChangeUnspecified)
			// Default verification of an EOA requires no gas for execution approval.
			require.NoError(t, FrameApprove(evm, fc, &GasBudget{}, types.ApproveExecution))
			require.True(t, fc.SenderApproved)
			require.Zero(t, evm.StateDB.GetNonce(sender))
			fc.CurrentFrame++
			budget := NewFrameGasBudget(tc.execution+7, tc.state)
			_, left, err := evm.StaticCall(common.Address{}, payer, nil, budget)
			if tc.fail {
				require.ErrorIs(t, err, ErrOutOfGas)
				require.Nil(t, fc.Payer)
				require.Zero(t, evm.StateDB.GetNonce(sender))
				require.Equal(t, uint256.NewInt(100), evm.StateDB.GetBalance(payer))
			} else {
				require.NoError(t, err)
				require.Equal(t, &payer, fc.Payer)
				require.Equal(t, uint64(1), evm.StateDB.GetNonce(sender))
				require.Equal(t, uint256.NewInt(10), evm.StateDB.GetBalance(payer))
				require.Zero(t, left.ExecutionGas)
				require.Zero(t, left.StateGas)
			}
			require.True(t, fc.SenderApproved)
		})
	}
}

func TestFrameApproveScope(t *testing.T) {
	evm := frameInstructionEVM(t, true, false)
	sender, payer := common.Address{1}, common.Address{2}
	fc := &FrameContext{Sender: sender, MaxCost: uint256.NewInt(90), Frames: []types.Frame{
		{Mode: types.ModeDefault, Flags: types.ApproveExecution},
		{Mode: types.ModeSender, Flags: types.ApprovePayment, Target: &payer},
	}}
	evm.SetTxContext(TxContext{FrameContext: fc})
	budget := NewFrameGasBudget(100000, 0)
	approve := func(scope uint64) error { return FrameApprove(evm, fc, &budget, scope) }
	evm.StateDB.SetBalance(payer, uint256.NewInt(90), tracing.BalanceChangeUnspecified)
	require.ErrorIs(t, approve(0), ErrExecutionReverted)
	require.ErrorIs(t, approve(types.ApproveExecutionAndPayment), ErrExecutionReverted)
	fc.CurrentFrame++
	require.ErrorIs(t, approve(types.ApprovePayment), ErrExecutionReverted) // payment before execution
	fc.CurrentFrame--
	fc.Frames[0].Target = &payer
	require.ErrorIs(t, approve(types.ApproveExecution), ErrExecutionReverted) // wrong target
	fc.Frames[0].Target = nil
	require.False(t, fc.SenderApproved)

	// DEFAULT approves execution and returns a byte of memory. SENDER then
	// calls the payer contract which approves payment.
	evm.StateDB.SetCode(sender, asm(PUSH1, 42, PUSH0, MSTORE8, PUSH1, 2, PUSH1, 1, PUSH0, APPROVE, INVALID), tracing.CodeChangeUnspecified)
	out, _, err := evm.Call(common.Address{}, sender, nil, budget, new(uint256.Int))
	require.NoError(t, err)
	require.Equal(t, []byte{42}, out)
	require.True(t, fc.SenderApproved)
	require.ErrorIs(t, approve(types.ApproveExecution), ErrExecutionReverted)
	fc.CurrentFrame++
	evm.StateDB.SetBalance(payer, uint256.NewInt(89), tracing.BalanceChangeUnspecified)
	require.ErrorIs(t, approve(types.ApprovePayment), ErrExecutionReverted)
	evm.StateDB.SetBalance(payer, uint256.NewInt(90), tracing.BalanceChangeUnspecified)
	evm.StateDB.SetNonce(sender, math.MaxUint64, tracing.NonceChangeUnspecified)
	require.ErrorIs(t, approve(types.ApprovePayment), ErrNonceUintOverflow)
	require.Nil(t, fc.Payer)
	require.Equal(t, uint256.NewInt(90), evm.StateDB.GetBalance(payer))
	evm.StateDB.SetNonce(sender, 7, tracing.NonceChangeUnspecified)
	evm.StateDB.SetCode(payer, asm(PUSH1, 1, PUSH0, PUSH0, APPROVE), tracing.CodeChangeUnspecified)
	_, _, err = evm.Call(sender, payer, nil, budget, new(uint256.Int))
	require.NoError(t, err)
	require.Equal(t, &payer, fc.Payer)
	require.Equal(t, uint64(8), evm.StateDB.GetNonce(sender))
	require.True(t, evm.StateDB.GetBalance(payer).IsZero())
	require.ErrorIs(t, approve(types.ApprovePayment), ErrExecutionReverted)
}

func TestFrameApproveNested(t *testing.T) {
	evm := frameInstructionEVM(t, true, false)
	sender, library := common.Address{1}, common.Address{2}
	fc := &FrameContext{Sender: sender, MaxCost: uint256.NewInt(5), Frames: []types.Frame{{Mode: types.ModeDefault, Flags: types.ApproveExecutionAndPayment}}}
	evm.SetTxContext(TxContext{FrameContext: fc})
	evm.StateDB.SetBalance(sender, uint256.NewInt(10), tracing.BalanceChangeUnspecified)
	evm.StateDB.SetCode(library, asm(PUSH1, 3, PUSH0, PUSH0, APPROVE), tracing.CodeChangeUnspecified)
	// CALL changes ADDRESS and cannot approve. DELEGATECALL preserves the
	// target's identity, but the outer call can still undo the approval.
	for _, tc := range []struct {
		op               OpCode
		revert, approved bool
	}{
		{CALL, false, false}, {DELEGATECALL, true, false}, {DELEGATECALL, false, true},
	} {
		code := asm(PUSH0, PUSH0, PUSH0, PUSH0)
		if tc.op == CALL {
			code = asm(code, PUSH0)
		}
		code = asm(code, PUSH20, library[:], GAS, tc.op, PUSH0, MSTORE, PUSH1, 32, PUSH0)
		if tc.revert {
			code = asm(code, REVERT)
		} else {
			code = asm(code, RETURN)
		}
		evm.StateDB.SetCode(sender, code, tracing.CodeChangeUnspecified)
		out, _, err := evm.Call(common.Address{}, sender, nil, NewFrameGasBudget(100000, 0), new(uint256.Int))
		if tc.revert {
			require.ErrorIs(t, err, ErrExecutionReverted)
		} else {
			require.NoError(t, err)
		}
		require.Len(t, out, 32)
		require.Equal(t, tc.op == DELEGATECALL, out[31] == 1)
		require.Equal(t, tc.approved, fc.SenderApproved)
		if tc.approved {
			require.Equal(t, &sender, fc.Payer)
			require.Equal(t, uint64(1), evm.StateDB.GetNonce(sender))
			require.Equal(t, uint256.NewInt(5), evm.StateDB.GetBalance(sender))
		} else {
			require.Nil(t, fc.Payer)
			require.Zero(t, evm.StateDB.GetNonce(sender))
			require.Equal(t, uint256.NewInt(10), evm.StateDB.GetBalance(sender))
		}
	}
}
