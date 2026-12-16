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
	"bytes"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/params"
)

func new7851EVM(t *testing.T, db *state.StateDB, ptolemyII, amsterdam bool) *vm.EVM {
	t.Helper()
	cfg := *params.MergedTestChainConfig
	cfg.Parlia = new(params.ParliaConfig)
	if ptolemyII {
		cfg.PtolemyIITime = new(uint64)
	}
	if amsterdam {
		cfg.AmsterdamTime = new(uint64)
		*cfg.AmsterdamTime = 1
	}
	ctx := vm.BlockContext{
		CanTransfer: CanTransfer, Transfer: Transfer, BlockNumber: big.NewInt(1), Time: 1,
		Difficulty: common.Big0, BaseFee: common.Big0, BlobBaseFee: common.Big0,
		GasLimit: 60_000_000, CostPerStateByte: params.CostPerStateByte,
	}
	evm := vm.NewEVM(ctx, db, &cfg, vm.Config{NoBaseFee: true})
	t.Cleanup(evm.Release)
	return evm
}

func TestEIP7851Activation(t *testing.T) {
	if vm.StringToOp("SETSELFDELEGATE") != 0xa7 || vm.OpCode(0xa7).String() != "SETSELFDELEGATE" {
		t.Fatal("wrong opcode mapping")
	}
	account, target := common.Address{0xaa}, common.Address{0xbb}
	// Check earlier tables again after both PtolemyII variants have run.
	for _, forks := range []struct{ p, a bool }{{true, false}, {true, true}, {false, true}, {false, false}} {
		db := mkState(types.GenesisAlloc{
			account: {Code: types.AddressToEIP7851Delegation(target)},
			target:  {Code: []byte{byte(vm.STOP)}},
		})
		evm := new7851EVM(t, db, forks.p, forks.a)
		table, err := vm.LookupInstructionSet(evm.GetRules())
		if err != nil || table[vm.SETSELFDELEGATE].HasCost() != forks.p {
			t.Fatalf("forks %+v: instruction table mismatch, err %v", forks, err)
		}
		_, _, err = evm.Call(senderAddr, account, nil, vm.NewGasBudget(10_000, 0), common.U2560)
		if (err == nil) != forks.p {
			t.Fatalf("forks %+v: delegation resolution error %v", forks, err)
		}
		// A 7702 indicator resolves on either side of P, so this tests the
		// active EVM opcode table independently of 7851 code resolution.
		db.SetCode(account, types.AddressToDelegation(target), tracing.CodeChangeUnspecified)
		db.SetCode(target, program.New().Push(target).Op(vm.SETSELFDELEGATE).Bytes(), tracing.CodeChangeUnspecified)
		_, _, err = evm.Call(senderAddr, account, nil, vm.NewGasBudget(50_000, 0), common.U2560)
		if (err == nil) != forks.p || (!forks.p && !errors.As(err, new(*vm.ErrInvalidOpCode))) {
			t.Fatalf("forks %+v: SETSELFDELEGATE error %v", forks, err)
		}
	}
}

func TestEIP7851Instruction(t *testing.T) {
	account, impl, other := common.Address{0xaa}, common.Address{0xbb}, common.Address{0xcc}
	old, current := types.AddressToDelegation(impl), types.AddressToEIP7851Delegation(impl)
	zero := common.Address{}
	for _, amsterdam := range []bool{false, true} {
		write := uint64(12_500)
		if amsterdam {
			write = 9_000
		}
		for _, tc := range []struct {
			name            string
			code            []byte
			pending, target common.Address
			cost            uint64
		}{
			{"prefix change", old, zero, impl, 100 + write},
			{"unchanged", current, zero, impl, 100},
			{"new target", current, zero, other, 100 + write},
			{"same pending", old, other, other, 100},
			{"restore original", current, other, impl, 100 + write},
		} {
			for _, short := range []uint64{0, 1} {
				// INVALID is unreachable because SETSELFDELEGATE ends the call.
				code := program.New().Push(tc.target).Op(vm.SETSELFDELEGATE, vm.INVALID).Bytes()
				db := mkState(types.GenesisAlloc{account: {Code: tc.code}, impl: {Code: code}})
				evm := new7851EVM(t, db, true, amsterdam)
				db.SetPendingDelegation(account, tc.pending)
				budget := vm.NewGasBudget(3+tc.cost-short, 0) // PUSH20 + opcode
				out, left, err := evm.Call(senderAddr, account, nil, budget, common.U2560)
				want := tc.target
				var wantErr error
				if short != 0 {
					want, wantErr = tc.pending, vm.ErrOutOfGas
				}
				if !errors.Is(err, wantErr) || len(out) != 0 || left.ExecutionGas != 0 || db.GetPendingDelegation(account) != want || !bytes.Equal(db.GetCode(account), tc.code) {
					t.Fatalf("%s, Amsterdam=%t short=%d: result %x, left %v, err %v, pending %v", tc.name, amsterdam, short, out, left, err, db.GetPendingDelegation(account))
				}
				if db.AddressInAccessList(other) {
					t.Fatal("SETSELFDELEGATE warmed a new target")
				}
			}
		}
	}
	for _, tc := range []struct {
		to, target common.Address
		static     bool
		want       error
	}{
		{impl, other, false, vm.ErrSelfDelegateNoDelegation},
		{account, zero, false, vm.ErrSelfDelegateZeroTarget},
		{account, other, true, vm.ErrWriteProtection},
	} {
		code := program.New().Push(tc.target).Op(vm.SETSELFDELEGATE).Bytes()
		db := mkState(types.GenesisAlloc{account: {Code: old}, impl: {Code: code}})
		evm := new7851EVM(t, db, true, false)
		left := vm.NewGasBudget(50_000, 0)
		var err error
		if tc.static {
			_, left, err = evm.StaticCall(senderAddr, tc.to, nil, left)
		} else {
			_, left, err = evm.Call(senderAddr, tc.to, nil, left, common.U2560)
		}
		if !errors.Is(err, tc.want) || left.ExecutionGas != 0 || db.GetPendingDelegation(tc.to) != zero {
			t.Fatalf("want exceptional halt %v, got %v, gas %v", tc.want, err, left)
		}
	}
}

// Reenter the same account with a different target. Both calls must execute
// the original implementation until the outer call succeeds. On a revert,
// the authorization installed before a type-4 transaction's call survives.
func TestEIP7851Transaction(t *testing.T) {
	impl, parent := common.Address{0xaa}, common.Address{0xbb}
	x, y := common.Address{0xcc}, common.Address{0xdd}
	auth, account := signAuth(t, authKeyA, impl, 0)
	set := program.New().Push0().Op(vm.CALLDATALOAD, vm.SETSELFDELEGATE).Bytes()
	for _, amsterdam := range []bool{false, true} {
		for _, setCode := range []bool{false, true} {
			for _, revert := range []bool{false, true} {
				driver := program.New()
				for _, target := range []common.Address{x, y} {
					driver.Push(target).Push0().Op(vm.MSTORE).Call(nil, account, 0, 0, 32, 0, 0).Op(vm.POP)
				}
				if revert {
					driver.Push0().Push0().Op(vm.REVERT)
				}
				alloc := senderAlloc(types.GenesisAlloc{impl: {Code: set}, parent: {Code: driver.Bytes()}})
				tx := callTx(0, parent, 0, 1_000_000, nil)
				if setCode {
					tx = setCodeTx(0, parent, []types.SetCodeAuthorization{auth})
				} else {
					alloc[account] = types.Account{Code: types.AddressToDelegation(impl)}
				}
				db := mkState(alloc)
				evm := new7851EVM(t, db, true, amsterdam)
				msg, err := TransactionToMessage(tx, types.LatestSigner(evm.ChainConfig()), evm.Context.BaseFee)
				if err != nil {
					t.Fatal(err)
				}
				result, err := ApplyMessage(evm, msg, nil)
				if err != nil || result.Failed() != revert || (revert && !errors.Is(result.Err, vm.ErrExecutionReverted)) {
					t.Fatalf("type %d, Amsterdam=%t revert=%t: result %v, err %v", tx.Type(), amsterdam, revert, result, err)
				}
				want := types.AddressToEIP7851Delegation(y)
				if revert {
					want = types.AddressToDelegation(impl)
				}
				if !bytes.Equal(db.GetCode(account), want) || db.GetPendingDelegation(account) != (common.Address{}) || (setCode && db.GetNonce(account) != 1) {
					t.Fatalf("type %d, Amsterdam=%t revert=%t: code %x, want %x", tx.Type(), amsterdam, revert, db.GetCode(account), want)
				}
			}
		}
	}
}

// Protocol calls have their own top-level boundaries. A failed call must not
// leak a pending target into the next call or into the block access list.
func TestEIP7851SystemCalls(t *testing.T) {
	account, impl, target := common.Address{0xaa}, common.Address{0xbb}, common.Address{0xcc}
	callback := program.New().Call(nil, account, 0, 0, 0, 0, 0).Op(vm.POP)
	rollback := program.New().Call(nil, account, 0, 0, 0, 0, 0).Push0().Push0().Op(vm.REVERT)
	old, want := types.AddressToDelegation(impl), types.AddressToEIP7851Delegation(target)
	for _, amsterdam := range []bool{false, true} {
		for _, system := range []common.Address{params.BeaconRootsAddress, params.HistoryStorageAddress, params.WithdrawalQueueAddress} {
			for _, revert := range []bool{false, true} {
				caller := callback
				if revert {
					caller = rollback
				}
				db := mkState(types.GenesisAlloc{
					system:  {Code: caller.Bytes()},
					account: {Code: old},
					impl:    {Code: program.New().Push(target).Op(vm.SETSELFDELEGATE).Bytes()},
				})
				evm := new7851EVM(t, db, true, amsterdam)
				accesses := bal.NewConstructionBlockAccessList()
				switch system {
				case params.BeaconRootsAddress:
					ProcessBeaconBlockRoot(common.Hash{1}, evm, accesses)
				case params.HistoryStorageAddress:
					ProcessParentBlockHash(common.Hash{1}, evm, accesses)
				case params.WithdrawalQueueAddress:
					var requests [][]byte
					if err := ProcessWithdrawalQueue(&requests, evm.GetRules(), evm, 1, accesses); (err != nil) != revert {
						t.Fatalf("withdrawal queue revert=%t: %v", revert, err)
					}
				}
				expected := want
				if revert {
					expected = old
				}
				if !bytes.Equal(db.GetCode(account), expected) || db.GetPendingDelegation(account) != (common.Address{}) {
					t.Fatalf("system %v, Amsterdam=%t revert=%t: code %x, want %x", system, amsterdam, revert, db.GetCode(account), expected)
				}
				if amsterdam {
					entry := findAccount(accesses.ToEncodingObj(), account)
					if revert {
						if entry != nil && len(entry.CodeChanges) != 0 {
							t.Fatal("reverted delegation in block access list")
						}
					} else if entry == nil || len(entry.CodeChanges) != 1 || !bytes.Equal(entry.CodeChanges[0].NewCode, want) {
						t.Fatal("missing delegation in block access list")
					}
				}
			}
		}
	}
}
