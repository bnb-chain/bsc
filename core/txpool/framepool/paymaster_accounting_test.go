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

package framepool

import (
	"bytes"
	"math/big"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// Use the actual timelock. A request remains reserved even after maturity
// until the owner's execution actually debits the balance.
func TestCanonicalPaymasterWithdrawal(t *testing.T) {
	var payer common.Address
	owner, to := poolAddress(t, 20), poolAddress(t, 40)
	pool, chain, other := setupSelectivePool(t, 10, func(db *state.StateDB) {
		payer, _ = deployPaymaster(t, db, owner)
		db.SetBalance(payer, uint256.NewInt(100), tracing.BalanceChangeUnspecified)
		data := crypto.Keccak256([]byte("requestWithdrawal(address,uint256)"))[:4]
		data = append(data, common.LeftPadBytes(to[:], 32)...)
		data = append(data, common.LeftPadBytes([]byte{10}, 32)...)
		_, _, err := runtime.Call(payer, data, &runtime.Config{State: db, Origin: owner, Time: 100})
		require.NoError(t, err)
		require.Equal(t, common.Hash{31: 10}, db.GetState(payer, withdrawalAmountSlot))
		require.Equal(t, uint64(90), payerBudget(db, payer, true).Uint64())
		require.Equal(t, uint64(100), db.GetBalance(payer).Uint64())
	})
	first := sponsoredPayment(t, 1, 20, payer, 20, 1, nil)
	second := sponsoredPayment(t, 2, 20, payer, 70, 1, nil)
	addPoolTx(t, pool, first, nil)
	addPoolTx(t, pool, sponsoredPayment(t, 2, 20, payer, 71, 1, nil), core.ErrInsufficientFunds)
	addPoolTx(t, pool, second, nil)
	require.Equal(t, uint64(90), pool.payers[payer].reserved.Uint64())
	require.Zero(t, pool.payers[payer].coded)
	require.Len(t, pool.all[first.Hash()].dependencies.slots[payer], 4)
	assertFramePoolConsistent(t, pool)
	old := chain.CurrentBlock()
	next := chain.extend(old, 43300, nil, bal.NewConstructionBlockAccessList(), nil)
	pool.Reset(old, next)
	addPoolTx(t, pool, sponsoredPayment(t, 3, 20, payer, 1, 1, nil), core.ErrInsufficientFunds)
	accesses := bal.NewConstructionBlockAccessList()
	for _, slot := range []common.Hash{withdrawalToSlot, withdrawalAmountSlot, withdrawalReadySlot} {
		accesses.StorageWrite(1, payer, slot, common.Hash{})
	}
	accesses.BalanceChange(1, payer, uint256.NewInt(90))
	accesses.BalanceChange(1, to, uint256.NewInt(10))
	last := chain.extend(next, 43301, nil, accesses, func(db *state.StateDB) {
		data := crypto.Keccak256([]byte("executeWithdrawal()"))[:4]
		cfg := &runtime.Config{State: db, Origin: owner, Time: 43299}
		_, _, err := runtime.Call(payer, data, cfg)
		require.ErrorIs(t, err, vm.ErrExecutionReverted)
		cfg.Time = 43301
		_, _, err = runtime.Call(payer, data, cfg)
		require.NoError(t, err)
		require.Equal(t, uint64(10), db.GetBalance(to).Uint64())
		require.Equal(t, uint64(90), db.GetBalance(payer).Uint64())
		require.Zero(t, db.GetState(payer, withdrawalAmountSlot))
	})
	pool.Reset(next, last)
	assertLive(t, pool, first, true)
	assertLive(t, pool, second, true)
	require.Equal(t, uint64(90), pool.payers[payer].reserved.Uint64())
	addPoolTx(t, pool, sponsoredPayment(t, 3, 20, payer, 1, 1, nil), core.ErrInsufficientFunds)
	// A larger request can exceed the balance. It must never wrap.
	next = chain.advance(last.Time+1, func(db *state.StateDB) {
		db.SetState(payer, withdrawalAmountSlot, common.Hash{31: 91})
	})
	pool.Reset(last, next)
	require.Empty(t, pool.payers)
	assertReleased(t, other, *first.FrameSender())
	assertReleased(t, other, *second.FrameSender())
	assertFramePoolConsistent(t, pool)
}

// Zero cost is admissible with an exactly covered pending withdrawal. A
// negative remaining balance cannot cover any additional sponsorship.
func TestCanonicalPaymasterZeroFee(t *testing.T) {
	var payer common.Address
	pool, chain, other := setupSelectivePool(t, 10, func(db *state.StateDB) {
		payer, _ = deployPaymaster(t, db, poolAddress(t, 20))
		db.SetBalance(payer, uint256.NewInt(100), tracing.BalanceChangeUnspecified)
		db.SetState(payer, withdrawalAmountSlot, common.Hash{31: 100})
	})
	tx := sponsoredPayment(t, 1, 20, payer, 0, 1, nil)
	addPoolTx(t, pool, tx, nil)
	prefix := pool.all[tx.Hash()].prefix
	assertSimulations(t, pool, 1)
	old := chain.CurrentBlock()
	accesses := bal.NewConstructionBlockAccessList()
	accesses.BalanceChange(1, payer, uint256.NewInt(99))
	next := chain.extend(old, 101, nil, accesses, func(db *state.StateDB) {
		db.SetBalance(payer, uint256.NewInt(99), tracing.BalanceChangeUnspecified)
	})
	pool.Reset(old, next)
	assertSimulations(t, pool, 0)
	assertReleased(t, other, *tx.FrameSender())
	require.Empty(t, pool.payers)
	addPoolTx(t, pool, tx, core.ErrInsufficientFunds)
	_, err := simulate(chain.Config(), next, chain.states[next.Root], tx, prefix)
	require.ErrorIs(t, err, core.ErrInsufficientFunds)
	assertFramePoolConsistent(t, pool)
}

func TestCanonicalPaymasterConcurrentReplacement(t *testing.T) {
	var a, b common.Address
	pool, chain, _ := setupSelectivePool(t, 10, func(db *state.StateDB) {
		a, _ = deployPaymaster(t, db, poolAddress(t, 20))
		b, _ = deployPaymaster(t, db, poolAddress(t, 21))
		db.SetBalance(b, uint256.NewInt(100), tracing.BalanceChangeUnspecified)
		db.SetState(b, withdrawalAmountSlot, common.Hash{31: 10})
	})
	old := sponsoredPayment(t, 1, 20, a, 20, 1, nil)
	addPoolTx(t, pool, old, nil)
	replacement := sponsoredPayment(t, 1, 21, b, 40, 2, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	var opened atomic.Int32
	chain.setHook(func(common.Hash) {
		if opened.Add(1) == 1 {
			close(entered)
			<-release
		}
	})
	result := make(chan error, 1)
	go func() { result <- pool.Add([]*types.Transaction{replacement}, true)[0] }()
	<-entered
	competing := sponsoredPayment(t, 2, 21, b, 60, 2, nil)
	err := pool.Add([]*types.Transaction{competing}, true)[0]
	close(release)
	require.NoError(t, err)
	require.ErrorIs(t, <-result, core.ErrInsufficientFunds)
	assertLive(t, pool, old, true)
	require.Equal(t, uint64(20), pool.payers[a].reserved.Uint64())
	require.Equal(t, uint64(60), pool.payers[b].reserved.Uint64())
	addPoolTx(t, pool, sponsoredPayment(t, 1, 21, b, 30, 2, nil), nil)
	require.Nil(t, pool.payers[a])
	require.Equal(t, uint64(90), pool.payers[b].reserved.Uint64())
	addPoolTx(t, pool, sponsoredPayment(t, 1, 21, b, 33, 3, nil), core.ErrInsufficientFunds)
	pool.SetGasTip(big.NewInt(3))
	require.Empty(t, pool.payers)
	assertFramePoolConsistent(t, pool)
}

func TestCanonicalPaymasterRevalidation(t *testing.T) {
	for _, fork := range []string{"PtolemyII", "Amsterdam"} {
		t.Run(fork, func(t *testing.T) {
			var payer, helper, other common.Address
			chain := setupFrameChain(t, func(db *state.StateDB) {
				payer, helper = deployPaymaster(t, db, poolAddress(t, 20))
				other, _ = deployPaymaster(t, db, poolAddress(t, 21))
				db.SetBalance(payer, uint256.NewInt(100), tracing.BalanceChangeUnspecified)
			})
			local := make(map[common.Hash]*state.LocalChanges)
			if fork == "PtolemyII" {
				chain.config.AmsterdamTime = nil
			}
			view := &resetChain{chain, local, fork == "PtolemyII"}
			pool := New(Config{GlobalSlots: 10}, view, nil)
			require.NoError(t, pool.Init(1, chain.head, txpool.NewReservationTracker().NewHandle(0)))
			t.Cleanup(func() { pool.Close() })
			pool.Reset(nil, chain.head)
			one := sponsoredPayment(t, 1, 20, payer, 40, 1, nil)
			two := sponsoredPayment(t, 2, 20, payer, 40, 2, nil)
			unrelated := sponsoredPayment(t, 3, 21, other, 20, 2, nil)
			for _, tx := range []*types.Transaction{one, two, unrelated} {
				addPoolTx(t, pool, tx, nil)
			}
			assertSimulations(t, pool, 3)

			advance := func(op *state.AccountUpdate, accesses *bal.ConstructionBlockAccessList, change func(*state.StateDB), want uint64) {
				t.Helper()
				parent := chain.CurrentBlock()
				next := chain.extend(parent, parent.Time+1, nil, accesses, change)
				if fork == "PtolemyII" {
					updates := map[common.Hash]*state.AccountUpdate{crypto.Keccak256Hash(op.Address[:]): op}
					local[next.Hash()] = state.NewStateUpdate(state.StorageKeyPlain, parent.Root, next.Root, next.Number.Uint64(), nil, updates, nil).LocalChanges()
					require.NotNil(t, local[next.Hash()])
				}
				pool.Reset(parent, next)
				assertSimulations(t, pool, want)
				assertLive(t, pool, unrelated, true)
				assertFramePoolConsistent(t, pool)
			}
			slotChange := func(slot, value common.Hash, want uint64) {
				t.Helper()
				account := types.NewEmptyStateAccount()
				op := &state.AccountUpdate{Address: payer, Origin: account, Data: account,
					Storages:            map[common.Hash]common.Hash{crypto.Keccak256Hash(slot[:]): value},
					StoragesOriginByKey: map[common.Hash]common.Hash{slot: chain.states[chain.head.Root].GetState(payer, slot)},
				}
				accesses := bal.NewConstructionBlockAccessList()
				accesses.StorageWrite(1, payer, slot, value)
				advance(op, accesses, func(db *state.StateDB) { db.SetState(payer, slot, value) }, want)
			}
			slotChange(withdrawalToSlot, common.Hash{31: 1}, 2)
			slotChange(withdrawalReadySlot, common.Hash{31: 2}, 2)
			slotChange(withdrawalAmountSlot, common.Hash{31: 10}, 2)
			prev := types.NewEmptyStateAccount()
			prev.Balance.SetUint64(100)
			next := prev.Copy()
			next.Balance.SetUint64(85)
			accesses := bal.NewConstructionBlockAccessList()
			accesses.BalanceChange(1, payer, next.Balance)
			advance(&state.AccountUpdate{Address: payer, Origin: prev, Data: next}, accesses, func(db *state.StateDB) {
				db.SetBalance(payer, next.Balance, tracing.BalanceChangeUnspecified)
			}, 0)
			require.Len(t, pool.payers[payer].txs, 1)
			slotChange(ownerSlot, types.AddressClaimKey(poolAddress(t, 22)), 1)
			require.Nil(t, pool.payers[payer])
			renewed := sponsoredPayment(t, 4, 22, payer, 40, 3, nil)
			addPoolTx(t, pool, renewed, nil)
			assertSimulations(t, pool, 1)
			code := bytes.Clone(chain.states[chain.head.Root].GetCode(helper))
			prev = types.NewEmptyStateAccount()
			prev.CodeHash = crypto.Keccak256(code)
			code[81] ^= 1
			next = prev.Copy()
			next.CodeHash = crypto.Keccak256(code)
			accesses = bal.NewConstructionBlockAccessList()
			accesses.CodeChange(helper, 1, code)
			advance(&state.AccountUpdate{Address: helper, Origin: prev, Data: next}, accesses, func(db *state.StateDB) {
				db.SetCode(helper, code, tracing.CodeChangeUnspecified)
			}, 1)
			assertLive(t, pool, renewed, false)
			require.Nil(t, pool.payers[payer])
		})
	}
}

func TestCanonicalPaymasterReorg(t *testing.T) {
	var payer common.Address
	pool, chain, other := setupSelectivePool(t, 10, func(db *state.StateDB) {
		payer, _ = deployPaymaster(t, db, poolAddress(t, 20))
		db.SetBalance(payer, uint256.NewInt(100), tracing.BalanceChangeUnspecified)
		db.SetState(payer, withdrawalAmountSlot, common.Hash{31: 10})
	})
	first := sponsoredPayment(t, 1, 20, payer, 20, 1, nil)
	second := sponsoredPayment(t, 2, 20, payer, 70, 2, nil)
	addPoolTx(t, pool, first, nil)
	addPoolTx(t, pool, second, nil)
	ancestor := chain.CurrentBlock()
	included := chain.extend(ancestor, 101, []*types.Transaction{first}, nil, func(db *state.StateDB) {
		db.SetNonce(*first.FrameSender(), 1, tracing.NonceChangeUnspecified)
		db.SetBalance(payer, uint256.NewInt(80), tracing.BalanceChangeUnspecified)
	})
	pool.Reset(ancestor, included)
	assertLive(t, pool, first, false)
	assertReleased(t, other, *first.FrameSender())
	require.Equal(t, uint64(70), pool.payers[payer].reserved.Uint64())
	sibling := chain.extend(ancestor, 102, nil, nil, nil)
	pool.Reset(included, sibling)
	assertLive(t, pool, first, true)
	assertLive(t, pool, second, true)
	require.Equal(t, uint64(90), pool.payers[payer].reserved.Uint64())
	assertFramePoolConsistent(t, pool)
	// An alternate deployment has only the generic one-transaction limit,
	// even if it approves payment unconditionally.
	code := approveCode(program.New(), types.ApprovePayment)
	accesses := bal.NewConstructionBlockAccessList()
	accesses.CodeChange(payer, 1, code)
	replaced := chain.extend(sibling, 103, nil, accesses, func(db *state.StateDB) {
		db.SetCode(payer, code, tracing.CodeChangeUnspecified)
	})
	pool.Reset(sibling, replaced)
	require.Len(t, pool.payers[payer].txs, 1)
	require.Equal(t, 1, pool.payers[payer].coded)
	addPoolTx(t, pool, sponsoredPayment(t, 3, 20, payer, 1, 1, nil), txpool.ErrInflightTxLimitReached)
	assertFramePoolConsistent(t, pool)
}
