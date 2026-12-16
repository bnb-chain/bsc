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
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func newDefaultFrameTest(t *testing.T, amsterdam bool) (*stateTransition, *vm.FrameContext, common.Address) {
	t.Helper()
	db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	evm := new7851EVM(t, db, true, amsterdam)
	sender, payer, delegate := common.Address{1}, common.Address{2}, common.Address{3}
	db.AddBalance(payer, uint256.NewInt(100), tracing.BalanceIncreaseGenesisBalance)
	f := &vm.FrameContext{
		Sender: sender, SigHash: common.Hash{0x42}, MaxCost: uint256.NewInt(25),
		Frames: []types.Frame{
			{Mode: types.ModeVerify, Flags: types.ApproveExecution},
			{Mode: types.ModeSender, Data: append([]byte{0xca, 0x5e, 0xb5, 0xe1}, delegate[:]...)},
			{Mode: types.ModeVerify, Flags: types.ApprovePayment, Target: &payer},
		},
		Claims: make(map[types.Claim]struct{}),
	}
	for _, addr := range []common.Address{sender, payer} {
		key := types.Claim{Verifier: types.AddressClaimKey(params.Secp256k1VerifierAddress), Key: types.AddressClaimKey(addr), Msg: f.SigHash}
		f.Claims[key] = struct{}{}
	}
	evm.TxContext.FrameContext = f
	return newStateTransition(evm, &Message{}, NewGasPool(1000000)), f, delegate
}

func TestFrameDefaultOrder(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		for _, payFirst := range []bool{false, true} {
			st, fc, delegate := newDefaultFrameTest(t, amsterdam)
			db := st.state
			order := []int{0, 1, 2}
			if payFirst {
				order[1], order[2] = 2, 1
			}
			for pos, i := range order {
				fc.CurrentFrame = i
				target := fc.CurrentTarget()
				var e, s uint64
				if pos == 1 {
					if amsterdam {
						s = 183600
					} else {
						e = 25000
					}
				}
				if i == 1 {
					if amsterdam {
						e += 9000
						s += 35190
					} else {
						e += 12500
					}
				}
				var short []vm.GasBudget
				if e > 0 {
					short = append(short, vm.NewFrameGasBudget(e-1, s))
				}
				if s > 0 {
					short = append(short, vm.NewFrameGasBudget(e, s-1))
				}
				for _, gas := range short {
					before := db.GetNonce(fc.Sender)
					handled, err := st.runDefaultFrame(fc, target, db.GetCode(target), &gas)
					require.True(t, handled)
					require.ErrorIs(t, err, vm.ErrOutOfGas)
					require.Equal(t, before, db.GetNonce(fc.Sender))
					require.Zero(t, db.GetPendingDelegation(fc.Sender))
				}
				budget := vm.NewFrameGasBudget(e, s)
				handled, err := st.runDefaultFrame(fc, target, db.GetCode(target), &budget)
				require.True(t, handled)
				require.NoError(t, err)
				require.True(t, budget.IsZero())
				if i == 1 {
					require.Empty(t, db.GetCode(fc.Sender))
					require.Equal(t, delegate, db.GetPendingDelegation(fc.Sender))
				}
				db.ApplyPendingDelegations()
			}
			require.True(t, fc.SenderApproved)
			require.Equal(t, fc.Frames[2].Target, fc.Payer)
			require.Equal(t, uint64(1), db.GetNonce(fc.Sender))
			require.Equal(t, uint64(0), db.GetNonce(*fc.Payer))
			require.Equal(t, uint64(75), db.GetBalance(*fc.Payer).Uint64())
			require.Equal(t, types.AddressToEIP7851Delegation(delegate), db.GetCode(fc.Sender))
		}
	}
}

func TestFrameDefaultRestrictions(t *testing.T) {
	st, fc, _ := newDefaultFrameTest(t, false)
	check := func(index int, frame types.Frame, target common.Address, code []byte, handled bool) {
		t.Helper()
		fc.CurrentFrame = index
		fc.Frames[index] = frame
		gas := vm.NewFrameGasBudget(100000, 0)
		ok, err := st.runDefaultFrame(fc, target, code, &gas)
		require.Equal(t, handled, ok)
		if handled {
			require.ErrorIs(t, err, vm.ErrExecutionReverted)
		} else {
			require.NoError(t, err)
		}
		require.Equal(t, uint64(100000), gas.ExecutionGas)
		require.Zero(t, st.state.GetPendingDelegation(fc.Sender))
		require.False(t, fc.SenderApproved)
	}
	verify, self := fc.Frames[0], fc.Frames[1]
	check(0, types.Frame{Mode: types.ModeVerify}, fc.Sender, nil, true)
	withData := verify
	withData.Data = []byte{0}
	check(0, withData, fc.Sender, nil, true)
	check(0, verify, fc.Sender, []byte{0}, false)
	check(0, verify, params.Secp256k1VerifierAddress, nil, false)
	check(0, verify, common.Address{19: 1}, nil, false)
	check(1, self, common.Address{9}, nil, false)
	short := self
	short.Data = short.Data[:23]
	check(1, short, fc.Sender, nil, true)
	zero := self
	zero.Data = append([]byte{0xca, 0x5e, 0xb5, 0xe1}, make([]byte, 20)...)
	check(1, zero, fc.Sender, nil, true)
	fc.SigHash = common.Hash{5}
	check(0, verify, fc.Sender, nil, true)
	check(1, self, fc.Sender, nil, true)
}
