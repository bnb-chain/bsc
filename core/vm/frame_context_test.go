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
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func frameChargeKey(i int) FrameChargeKey {
	return FrameChargeKey{Address: common.BytesToAddress([]byte("owned")), Slot: common.BigToHash(big.NewInt(int64(i)))}
}

// TestFrameContextRestore checks that restoring a snapshot undoes every change
// journaled since it, newest first, and nothing before it: approvals, charge
// owners recorded and cleared, and the receipt edits of cross-frame refills.
func TestFrameContextRestore(t *testing.T) {
	payer := common.BytesToAddress([]byte("payer"))
	fc := &FrameContext{
		CurrentFrame: 2,
		Receipts:     []types.FrameReceipt{{StateGasUsed: 1000}, {StateGasUsed: 2000}},
		ChargeOwners: map[FrameChargeKey]int{frameChargeKey(0): 0, frameChargeKey(1): 1},
	}
	// Changes before the snapshot stay.
	fc.setApproval(true, nil)
	if got := fc.CreditStateRefund(frameChargeKey(0), 300); got != 0 {
		t.Fatalf("refund of another frame's charge refilled %d, want 0", got)
	}
	snapshot := fc.Snapshot()

	fc.setApproval(true, &payer)
	fc.SetChargeOwner(frameChargeKey(2))
	fc.SetChargeOwner(frameChargeKey(0)) // the slot's charge is outstanding again
	if got := fc.CreditStateRefund(frameChargeKey(1), 500); got != 0 {
		t.Fatalf("refund of another frame's charge refilled %d, want 0", got)
	}
	if got := fc.CreditStateRefund(frameChargeKey(2), 100); got != 100 {
		t.Fatalf("refund of the executing frame's charge refilled %d, want 100", got)
	}
	fc.Receipts = append(fc.Receipts, types.FrameReceipt{StateGasUsed: 3000})

	fc.RestoreSnapshot(snapshot)

	if !fc.SenderApproved || fc.Payer != nil {
		t.Errorf("approval (%v, %v), want (true, nil)", fc.SenderApproved, fc.Payer)
	}
	if len(fc.Receipts) != 2 || fc.Receipts[0].StateGasUsed != 700 || fc.Receipts[1].StateGasUsed != 2000 {
		t.Errorf("receipts %+v, want [700 2000]", fc.Receipts)
	}
	if len(fc.ChargeOwners) != 1 || fc.ChargeOwners[frameChargeKey(1)] != 1 {
		t.Errorf("charge owners %v, want slot 1 owned by frame 1 only", fc.ChargeOwners)
	}
	if len(fc.journal) != snapshot.journal {
		t.Errorf("journal has %d entries, want %d", len(fc.journal), snapshot.journal)
	}
}

// TestFrameContextSnapshotAllocs checks that taking and restoring a snapshot
// allocates nothing, however many charge owners the context records: every
// CALL takes one, so a frame looping thousands of calls after creating
// thousands of slots must not copy the ownership map each time.
func TestFrameContextSnapshotAllocs(t *testing.T) {
	fc := &FrameContext{ChargeOwners: make(map[FrameChargeKey]int), Receipts: make([]types.FrameReceipt, 8)}
	for i := range 4096 {
		fc.SetChargeOwner(frameChargeKey(i))
	}
	if allocs := testing.AllocsPerRun(1000, func() {
		fc.RestoreSnapshot(fc.Snapshot())
	}); allocs != 0 {
		t.Fatalf("snapshot and restore allocate %v times, want 0", allocs)
	}
}

// TestFrameContextCallAllocs checks that the allocations of a STATICCALL within
// a frame transaction do not grow with the charge owners the context records.
func TestFrameContextCallAllocs(t *testing.T) {
	var (
		caller = common.BytesToAddress([]byte("caller"))
		target = common.BytesToAddress([]byte("target"))
	)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(target)
	evm := amsterdam8037EVM(statedb)
	defer evm.Release()
	measure := func(owners int) float64 {
		fc := &FrameContext{Frames: []types.Frame{{Mode: types.ModeSender}}, ChargeOwners: make(map[FrameChargeKey]int)}
		for i := range owners {
			fc.SetChargeOwner(frameChargeKey(i))
		}
		evm.TxContext.FrameContext = fc
		return testing.AllocsPerRun(100, func() {
			if _, _, err := evm.StaticCall(caller, target, nil, NewGasBudget(100_000, 0)); err != nil {
				t.Fatal(err)
			}
		})
	}
	if none, many := measure(0), measure(4096); many > none {
		t.Fatalf("a call allocates %v times with 4096 charge owners, %v with none", many, none)
	}
}

// Both journals must unwind to the same boundary, including a delegation
// already applied on successful completion of an earlier frame in the batch.
func TestFrameContextBatchRollback(t *testing.T) {
	db, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	hooked := state.NewHookedState(db, nil)
	sender, payer, target := common.Address{1}, common.Address{2}, common.Address{3}
	txHash := common.Hash{4}
	hooked.SetTxContext(txHash, 0, 1)
	hooked.SetBalance(payer, uint256.NewInt(100), tracing.BalanceChangeUnspecified)
	fc := &FrameContext{Sender: sender, Frames: []types.Frame{{Mode: types.ModeVerify}, {Mode: types.ModeSender}}}
	fc.setApproval(true, nil)
	fc.SetChargeOwner(frameChargeKey(0))
	fc.Receipts = append(fc.Receipts, types.FrameReceipt{StateGasUsed: 1000})
	fc.CurrentFrame++
	batch, frames := hooked.Snapshot(), fc.Snapshot()

	fc.setApproval(true, &payer)
	hooked.SubBalance(payer, uint256.NewInt(33), tracing.BalanceChangeUnspecified)
	hooked.SetNonce(sender, 1, tracing.NonceChangeUnspecified)
	hooked.SetPendingDelegation(sender, target)
	hooked.ApplyPendingDelegations()
	hooked.AddLog(&types.Log{Address: sender})
	fc.CreditStateRefund(frameChargeKey(0), 300)
	fc.Receipts = append(fc.Receipts, types.FrameReceipt{})
	require.Equal(t, types.AddressToEIP7851Delegation(target), hooked.GetCode(sender))
	require.Len(t, hooked.GetLogs(txHash, 0, common.Hash{}, 0), 1)
	require.Equal(t, uint64(700), fc.Receipts[0].StateGasUsed)

	hooked.RevertToSnapshot(batch)
	fc.RestoreSnapshot(frames)
	require.True(t, fc.SenderApproved)
	require.Nil(t, fc.Payer)
	require.Equal(t, map[FrameChargeKey]int{frameChargeKey(0): 0}, fc.ChargeOwners)
	require.Equal(t, []types.FrameReceipt{{StateGasUsed: 1000}}, fc.Receipts)
	require.Empty(t, hooked.GetCode(sender))
	require.Equal(t, common.Address{}, hooked.GetPendingDelegation(sender))
	require.Empty(t, hooked.GetLogs(txHash, 0, common.Hash{}, 0))
	require.Zero(t, hooked.GetNonce(sender))
	require.Equal(t, uint256.NewInt(100), hooked.GetBalance(payer))
}

func TestFrameContextNestedCallRollback(t *testing.T) {
	db, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	evm := amsterdam8037EVM(db)
	defer evm.Release()
	parent, child := common.HexToAddress("0xaa"), common.HexToAddress("0x42")
	fc := &FrameContext{Frames: []types.Frame{{Mode: types.ModeVerify}}}
	evm.SetTxContext(TxContext{FrameContext: fc})
	// Inject an approval at the child's STOP, independently of the APPROVE
	// opcode. The child succeeds but the parent can still revert its effects.
	var visits int
	evm.Config.Tracer = &tracing.Hooks{OnOpcode: func(_ uint64, op byte, _, _ uint64, scope tracing.OpContext, _ []byte, _ int, _ error) {
		if scope.Address() == child && OpCode(op) == STOP {
			visits++
			fc.setApproval(true, &child)
			db.SetNonce(child, 1, tracing.NonceChangeUnspecified)
		}
	}}
	db.SetCode(child, []byte{byte(STOP)}, tracing.CodeChangeUnspecified)
	call := []byte{byte(PUSH0), byte(PUSH0), byte(PUSH0), byte(PUSH0), byte(PUSH0), byte(PUSH1), 0x42, byte(GAS), byte(CALL), byte(POP)}
	db.SetCode(parent, append(call, byte(PUSH0), byte(PUSH0), byte(REVERT)), tracing.CodeChangeUnspecified)
	_, _, err := evm.Call(common.Address{}, parent, nil, NewGasBudget(100_000, 0), new(uint256.Int))
	require.ErrorIs(t, err, ErrExecutionReverted)
	require.Equal(t, 1, visits)
	require.False(t, fc.SenderApproved)
	require.Nil(t, fc.Payer)
	require.Zero(t, db.GetNonce(child))

	db.SetCode(parent, call, tracing.CodeChangeUnspecified)
	_, _, err = evm.Call(common.Address{}, parent, nil, NewGasBudget(100_000, 0), new(uint256.Int))
	require.NoError(t, err)
	require.Equal(t, 2, visits)
	require.True(t, fc.SenderApproved)
	require.Equal(t, &child, fc.Payer)
	require.Equal(t, uint64(1), db.GetNonce(child))
	evm.SetTxContext(TxContext{})
	require.Nil(t, evm.FrameContext)
}

func TestFrameContextWarmth(t *testing.T) {
	db, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	evm := amsterdam8037EVM(db)
	defer evm.Release()
	verifier, target := common.Address{1}, common.Address{2}
	fc := &FrameContext{Sender: target, Frames: []types.Frame{
		{Mode: types.ModeProof, Target: &verifier},
		{Mode: types.ModeDefault}, {Mode: types.ModeSender},
	}}
	evm.SetTxContext(TxContext{FrameContext: fc})
	db.SetCode(verifier, []byte{byte(STOP)}, tracing.CodeChangeUnspecified)
	// A successful verifier's access-list changes are discarded too.
	proof := db.Snapshot()
	require.True(t, fc.InPureContext())
	db.AddAddressToAccessList(fc.CurrentTarget())
	_, _, err := evm.StaticCall(common.Address{}, verifier, nil, NewGasBudget(100_000, 0))
	require.NoError(t, err)
	require.True(t, db.AddressInAccessList(verifier))
	db.RevertToSnapshot(proof)
	require.False(t, db.AddressInAccessList(verifier))

	fc.CurrentFrame++
	require.False(t, fc.InPureContext())
	require.Equal(t, target, fc.CurrentTarget())
	db.SetCode(target, []byte{byte(PUSH1), 42, byte(PUSH0), byte(TSTORE), byte(PUSH0), byte(SLOAD), byte(POP), byte(STOP)}, tracing.CodeChangeUnspecified)
	_, _, err = evm.Call(common.Address{}, target, nil, NewGasBudget(100_000, 0), new(uint256.Int))
	require.NoError(t, err)
	require.Equal(t, common.HexToHash("0x2a"), db.GetTransientState(target, common.Hash{}))
	fc.CurrentFrame++
	db.ClearTransientStorage()
	_, warm := db.SlotInAccessList(target, common.Hash{})
	require.True(t, warm)
	db.SetCode(target, []byte{byte(PUSH0), byte(TLOAD), byte(PUSH0), byte(MSTORE), byte(PUSH1), 32, byte(PUSH0), byte(RETURN)}, tracing.CodeChangeUnspecified)
	out, _, err := evm.Call(common.Address{}, target, nil, NewGasBudget(100_000, 0), new(uint256.Int))
	require.NoError(t, err)
	require.Equal(t, make([]byte, 32), out)
}
