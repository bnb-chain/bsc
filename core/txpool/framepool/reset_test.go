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
	"errors"
	"fmt"
	"math/big"
	"sync"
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
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func setupSelectivePool(t *testing.T, slots uint64, change func(*state.StateDB)) (*FramePool, *testBlockChain, txpool.Reserver) {
	t.Helper()
	pool, chain, other := setupFramePool(t, slots, change)
	// The first reset following startup always uses the full path.
	pool.Reset(nil, chain.CurrentBlock())
	return pool, chain, other
}

func TestSelectiveResetSenderSlots(t *testing.T) {
	slot, otherSlot := common.HexToHash("0x42"), common.HexToHash("0x43")
	pool, chain, other := setupSelectivePool(t, 10, func(s *state.StateDB) {
		// A nonzero slot makes the verifier take an invalid jump; zero approves.
		code := approveCode(program.New().Push(slot).Op(vm.SLOAD).Push(0).Op(vm.JUMPI), types.ApproveExecutionAndPayment)
		s.SetCode(poolAddress(t, 1), code, tracing.CodeChangeUnspecified)
	})
	dependent := signedPoolTx(t, 1, 0, 0, 20, 2, nil, nil)
	unrelated := signedPoolTx(t, 2, 0, 0, 20, 2, nil, nil)
	addPoolTx(t, pool, dependent, nil)
	addPoolTx(t, pool, unrelated, nil)
	assertSimulations(t, pool, 2)
	old := chain.CurrentBlock()
	accesses := bal.NewConstructionBlockAccessList()
	accesses.StorageWrite(1, poolAddress(t, 1), otherSlot, common.HexToHash("0x01"))
	accesses.StorageRead(poolAddress(t, 1), slot)
	next := chain.extend(old, 101, nil, accesses, func(s *state.StateDB) {
		s.SetState(poolAddress(t, 1), otherSlot, common.HexToHash("0x01"))
	})
	pool.Reset(old, next)
	assertSimulations(t, pool, 0)
	assertLive(t, pool, dependent, true)
	accesses = bal.NewConstructionBlockAccessList()
	accesses.StorageWrite(1, poolAddress(t, 1), slot, common.HexToHash("0x01"))
	last := chain.extend(next, 102, nil, accesses, func(s *state.StateDB) {
		s.SetState(poolAddress(t, 1), slot, common.HexToHash("0x01"))
	})
	pool.Reset(next, last)
	assertSimulations(t, pool, 1)
	assertLive(t, pool, dependent, false)
	assertLive(t, pool, unrelated, true)
	assertReleased(t, other, poolAddress(t, 1))
	assertFramePoolConsistent(t, pool)
}

// Balance changes to a codeless sponsor shared by many pending transactions are
// revalidated by payer accounting alone, never by re-executing their prefixes.
func TestSelectiveResetSharedSponsorBalance(t *testing.T) {
	pool, chain, other := setupSelectivePool(t, 32, nil)
	sponsor := poolAddress(t, 20)
	var sponsored []*types.Transaction
	for id := 1; id <= 16; id++ {
		tx := signedPoolTx(t, id, 20, 0, 20, uint64(id), nil, nil)
		sponsored = append(sponsored, tx)
		addPoolTx(t, pool, tx, nil)
	}
	assertSimulations(t, pool, 16)
	setBalance := func(parent *types.Header, timestamp uint64, balance *uint256.Int) *types.Header {
		accesses := bal.NewConstructionBlockAccessList()
		accesses.BalanceChange(1, sponsor, balance)
		return chain.extend(parent, timestamp, nil, accesses, func(s *state.StateDB) {
			s.SetBalance(sponsor, balance, tracing.BalanceChangeUnspecified)
		})
	}
	old := chain.CurrentBlock()
	next := setBalance(old, 101, uint256.NewInt(1e18+1))
	pool.Reset(old, next)
	assertSimulations(t, pool, 0)
	for _, tx := range sponsored {
		assertLive(t, pool, tx, true)
	}
	assertFramePoolConsistent(t, pool)

	// The sponsor now covers only the ten highest priorities.
	balance := new(uint256.Int)
	for _, tx := range sponsored[6:] {
		balance.Add(balance, txCost(tx))
	}
	last := setBalance(next, 102, balance)
	pool.Reset(next, last)
	assertSimulations(t, pool, 0)
	for i, tx := range sponsored {
		assertLive(t, pool, tx, i >= 6)
		if i < 6 {
			assertReleased(t, other, *tx.FrameSender())
		}
	}
	assertFramePoolConsistent(t, pool)
}

// A balance-only change that flips a dependency account's EIP-161 emptiness can
// change account-creation charges and EXTCODEHASH, so it requires simulation.
func TestSelectiveResetBalanceEmptiness(t *testing.T) {
	for _, fund := range []bool{false, true} {
		t.Run(fmt.Sprintf("fund=%v", fund), func(t *testing.T) {
			pool, chain, _ := setupSelectivePool(t, 10, nil)
			// Sender 40 is unfunded and empty; sender 1 holds a balance.
			flipping, balance := poolAddress(t, 1), new(uint256.Int)
			flipped := signedPoolTx(t, 1, 20, 0, 20, 2, nil, nil)
			if fund {
				flipping, balance = poolAddress(t, 40), uint256.NewInt(1)
				flipped = signedPoolTx(t, 40, 20, 0, 20, 2, nil, nil)
			}
			steady := signedPoolTx(t, 2, 20, 0, 20, 2, nil, nil)
			addPoolTx(t, pool, flipped, nil)
			addPoolTx(t, pool, steady, nil)
			assertSimulations(t, pool, 2)
			accesses := bal.NewConstructionBlockAccessList()
			accesses.BalanceChange(1, flipping, balance)
			accesses.BalanceChange(1, poolAddress(t, 2), uint256.NewInt(1))
			old := chain.CurrentBlock()
			next := chain.extend(old, 101, nil, accesses, func(s *state.StateDB) {
				s.SetBalance(flipping, balance, tracing.BalanceChangeUnspecified)
				s.SetBalance(poolAddress(t, 2), uint256.NewInt(1), tracing.BalanceChangeUnspecified)
			})
			pool.Reset(old, next)
			assertSimulations(t, pool, 1)
			assertLive(t, pool, steady, true)
			assertFramePoolConsistent(t, pool)
		})
	}
}

func TestSelectiveResetUnrelatedAndFieldMasks(t *testing.T) {
	helper := poolAddress(t, 20)
	pool, chain, _ := setupSelectivePool(t, 10, func(s *state.StateDB) {
		s.SetCode(helper, []byte{byte(vm.STOP)}, tracing.CodeChangeUnspecified)
		code := approveCode(program.New().Call(nil, helper, 0, 0, 0, 0, 0).Op(vm.POP), types.ApproveExecutionAndPayment)
		s.SetCode(poolAddress(t, 1), code, tracing.CodeChangeUnspecified)
	})
	tx := signedPoolTx(t, 1, 0, 0, 20, 2, nil, nil)
	addPoolTx(t, pool, tx, nil)
	assertSimulations(t, pool, 1)
	old := chain.CurrentBlock()
	accesses := bal.NewConstructionBlockAccessList()
	accesses.BalanceChange(1, poolAddress(t, 30), uint256.NewInt(1))
	accesses.NonceChange(poolAddress(t, 30), 1, 1)
	accesses.CodeChange(poolAddress(t, 30), 1, []byte{byte(vm.STOP)})
	accesses.StorageWrite(1, poolAddress(t, 30), common.Hash{}, common.HexToHash("0x01"))
	// The helper is a code-only dependency. Its balance and nonce are irrelevant.
	accesses.BalanceChange(1, helper, uint256.NewInt(1))
	accesses.NonceChange(helper, 1, 1)
	next := chain.extend(old, 101, nil, accesses, func(s *state.StateDB) {
		s.SetBalance(helper, uint256.NewInt(1), tracing.BalanceChangeUnspecified)
		s.SetNonce(helper, 1, tracing.NonceChangeUnspecified)
	})
	pool.Reset(old, next)
	assertSimulations(t, pool, 0)
	assertLive(t, pool, tx, true)
	accesses = bal.NewConstructionBlockAccessList()
	accesses.CodeChange(helper, 1, []byte{byte(vm.INVALID)})
	last := chain.extend(next, 102, nil, accesses, func(s *state.StateDB) {
		s.SetCode(helper, []byte{byte(vm.INVALID)}, tracing.CodeChangeUnspecified)
	})
	pool.Reset(next, last)
	assertSimulations(t, pool, 1)
	assertLive(t, pool, tx, false)
	assertFramePoolConsistent(t, pool)
}

func TestSelectiveResetCoalescedHeads(t *testing.T) {
	pool, chain, _ := setupSelectivePool(t, 10, nil)
	var txs []*types.Transaction
	for id := 1; id <= 3; id++ {
		tx := signedPoolTx(t, id, 0, 0, 20, 2, nil, nil)
		txs = append(txs, tx)
		addPoolTx(t, pool, tx, nil)
	}
	assertSimulations(t, pool, 3)
	old, next := chain.CurrentBlock(), chain.CurrentBlock()
	for id := 1; id <= 2; id++ {
		accesses := bal.NewConstructionBlockAccessList()
		accesses.NonceChange(poolAddress(t, id), 1, 1)
		next = chain.extend(next, 100+uint64(id), nil, accesses, func(s *state.StateDB) {
			s.SetNonce(poolAddress(t, id), 1, tracing.NonceChangeUnspecified)
		})
	}
	pool.Reset(old, next)
	assertSimulations(t, pool, 2)
	for i, tx := range txs {
		assertLive(t, pool, tx, i == 2)
	}
	assertFramePoolConsistent(t, pool)
}

func TestSelectiveResetFallback(t *testing.T) {
	for _, reason := range []string{"missing-list", "missing-intermediate-list", "missing-block", "fork", "block-fork", "linear-depth"} {
		t.Run(reason, func(t *testing.T) {
			pool, chain, _ := setupSelectivePool(t, 10, nil)
			if reason == "fork" {
				activation := uint64(101)
				chain.config.OsakaTime = &activation
			}
			if reason == "block-fork" {
				chain.config.EIP158Block = big.NewInt(2)
			}
			valid := signedPoolTx(t, 1, 0, 0, 20, 2, nil, nil)
			invalidated := signedPoolTx(t, 2, 0, 0, 20, 2, nil, nil)
			addPoolTx(t, pool, valid, nil)
			addPoolTx(t, pool, invalidated, nil)
			assertSimulations(t, pool, 2)
			old := chain.CurrentBlock()
			accesses := bal.NewConstructionBlockAccessList()
			if reason == "missing-list" || reason == "missing-intermediate-list" {
				accesses = nil
			}
			next := chain.extend(old, 101, nil, accesses, func(s *state.StateDB) {
				s.SetNonce(poolAddress(t, 2), 1, tracing.NonceChangeUnspecified)
			})
			if reason == "missing-intermediate-list" {
				next = chain.extend(next, 102, nil, bal.NewConstructionBlockAccessList(), nil)
			}
			if reason == "missing-block" {
				chain.lock.Lock()
				delete(chain.blocks, next.Hash())
				chain.lock.Unlock()
			}
			if reason == "linear-depth" {
				for range 64 {
					next = chain.extend(next, next.Time+1, nil, bal.NewConstructionBlockAccessList(), nil)
				}
			}
			pool.Reset(old, next)
			assertSimulations(t, pool, 2)
			assertLive(t, pool, valid, true)
			assertLive(t, pool, invalidated, false)
			assertFramePoolConsistent(t, pool)
		})
	}
}

func TestSelectiveResetExpiry(t *testing.T) {
	pool, chain, other := setupSelectivePool(t, 10, nil)
	deadline := uint64(101)
	tx := signedPoolTx(t, 1, 0, 0, 20, 2, &deadline, nil)
	addPoolTx(t, pool, tx, nil)
	assertSimulations(t, pool, 1)
	old := chain.CurrentBlock()
	// Force equality through an affected dependency, not merely the cached path.
	// The verifier's code is rewritten unchanged, which still requires simulation.
	accesses := bal.NewConstructionBlockAccessList()
	accesses.CodeChange(params.FrameTxExpiryVerifier, 1, params.FrameTxExpiryVerifierCode)
	next := chain.extend(old, deadline, nil, accesses, nil)
	pool.Reset(old, next)
	assertSimulations(t, pool, 1)
	assertLive(t, pool, tx, true)
	last := chain.extend(next, deadline+1, nil, nil, nil) // Full fallback must skip expired prefixes too.
	pool.Reset(next, last)
	assertSimulations(t, pool, 0)
	assertLive(t, pool, tx, false)
	assertReleased(t, other, poolAddress(t, 1))
	assertFramePoolConsistent(t, pool)
}

func TestResetReorgPublicReinjection(t *testing.T) {
	pool, chain, other := setupSelectivePool(t, 10, func(s *state.StateDB) {
		s.SetCode(poolAddress(t, 2), approveCode(program.New().Op(vm.NUMBER, vm.POP), types.ApproveExecutionAndPayment), tracing.CodeChangeUnspecified)
	})
	good := signedPoolTx(t, 1, 0, 0, 20, 2, nil, nil)
	private := signedPoolTx(t, 2, 0, 0, 20, 2, nil, nil)
	included := signedPoolTx(t, 3, 0, 0, 20, 2, nil, nil)
	forged := forgeProof(signedPoolTx(t, 4, 0, 0, 20, 2, nil, nil))
	overbudget := signedPoolTx(t, 5, 0, 0, 20, 2, nil, func(tx *types.FrameTx) { tx.Frames[1].GasLimits.Execution = MaxVerifyGas + 1 })
	// Neither a replaced transaction nor a cleared transaction is recoverable
	// without a displaced block containing it.
	replaced := signedPoolTx(t, 6, 0, 0, 20, 2, nil, nil)
	addPoolTx(t, pool, replaced, nil)
	addPoolTx(t, pool, signedPoolTx(t, 6, 0, 0, 30, 3, nil, nil), nil)
	cleared := signedPoolTx(t, 7, 0, 0, 20, 2, nil, nil)
	addPoolTx(t, pool, cleared, nil)
	pool.Clear()
	addPoolTx(t, pool, good, nil)
	ancestor := chain.CurrentBlock()
	old := chain.extend(ancestor, 101, []*types.Transaction{good, private, included, forged, overbudget}, nil, func(s *state.StateDB) {
		s.SetNonce(poolAddress(t, 1), 1, tracing.NonceChangeUnspecified)
	})
	pool.Reset(ancestor, old)
	assertLive(t, pool, good, false)
	assertReleased(t, other, poolAddress(t, 1))
	newHead := chain.extend(ancestor, 102, []*types.Transaction{included}, bal.NewConstructionBlockAccessList(), nil)
	waitAnnounced(t, pool)
	discover, insert := make(chan core.NewTxsEvent, 10), make(chan core.NewTxsEvent, 10)
	subDiscover := pool.SubscribeTransactions(discover, false)
	subInsert := pool.SubscribeTransactions(insert, true)
	defer subDiscover.Unsubscribe()
	defer subInsert.Unsubscribe()
	pool.Reset(old, newHead)
	waitAnnounced(t, pool)
	assertLive(t, pool, good, true)
	for _, tx := range []*types.Transaction{private, included, forged, overbudget, replaced, cleared} {
		assertLive(t, pool, tx, false)
	}
	select {
	case event := <-insert:
		if len(event.Txs) != 1 || event.Txs[0].Hash() != good.Hash() {
			t.Fatalf("unexpected reinjection event: %v", event.Txs)
		}
	default:
		t.Fatal("missing reorg-inclusive event")
	}
	select {
	case event := <-insert:
		t.Fatalf("unexpected extra reinjection event: %v", event.Txs)
	default:
	}
	select {
	case event := <-discover:
		t.Fatalf("recovered tx announced as discovery: %v", event.Txs)
	default:
	}
	assertFramePoolConsistent(t, pool)
}

func TestAddDuringSelectiveReset(t *testing.T) {
	pool, chain, _ := setupSelectivePool(t, 10, nil)
	existing := signedPoolTx(t, 1, 20, 0, 20, 3, nil, nil)
	incoming := signedPoolTx(t, 2, 20, 0, 20, 2, nil, nil)
	addPoolTx(t, pool, existing, nil)
	old := chain.CurrentBlock()
	balance := new(uint256.Int).Add(txCost(existing), txCost(incoming))
	balance.Sub(balance, uint256.NewInt(1))
	accesses := bal.NewConstructionBlockAccessList()
	accesses.BalanceChange(1, poolAddress(t, 20), balance)
	next := chain.extend(old, 101, nil, accesses, func(s *state.StateDB) {
		s.SetBalance(poolAddress(t, 20), balance, tracing.BalanceChangeUnspecified)
	})
	enteredReset, releaseReset := make(chan struct{}), make(chan struct{})
	enteredAdd, releaseAdd := make(chan struct{}), make(chan struct{})
	var resetOnce, addOnce sync.Once
	chain.setHook(func(root common.Hash) {
		if root == next.Root {
			resetOnce.Do(func() {
				close(enteredReset)
				<-releaseReset
			})
		} else if root == old.Root {
			addOnce.Do(func() {
				close(enteredAdd)
				<-releaseAdd
			})
		}
	})
	result := make(chan error, 1)
	go func() { result <- pool.Add([]*types.Transaction{incoming}, true)[0] }()
	<-enteredAdd // Admission already captured the old generation.
	resetDone := make(chan struct{})
	go func() { pool.Reset(old, next); close(resetDone) }()
	<-enteredReset
	close(releaseAdd) // Stale simulation finishes while Reset is still in flight.
	close(releaseReset)
	<-resetDone
	if err := <-result; !errors.Is(err, core.ErrInsufficientFunds) {
		t.Fatalf("stale payer exposure admitted: %v", err)
	}
	assertLive(t, pool, existing, true)
	assertLive(t, pool, incoming, false)
	assertFramePoolConsistent(t, pool)
}

// resetChain exposes the same head states to full, local and BAL paths.
type resetChain struct {
	*testBlockChain
	local    map[common.Hash]*state.LocalChanges
	hideList bool
}

func (chain *resetChain) GetBlock(hash common.Hash, number uint64) *types.Block {
	b := chain.testBlockChain.GetBlock(hash, number)
	if b != nil && chain.hideList {
		return b.WithAccessListUnsafe(nil)
	}
	return b
}

func (chain *resetChain) LocalStateChanges(hash, parent common.Hash) *state.LocalChanges {
	if b := chain.blocks[hash]; b != nil && b.ParentHash() == parent {
		return chain.local[hash]
	}
	return nil
}

func TestSelectiveResetDifferential(t *testing.T) {
	sender, payer := poolAddress(t, 1), poolAddress(t, 20)
	key := common.HexToHash("0x42")
	code := approveCode(program.New().Push(key).Op(vm.SLOAD).Push(0).Op(vm.JUMPI), types.ApproveExecutionAndPayment)
	chain := setupFrameChain(t, func(s *state.StateDB) {
		s.SetCode(sender, code, tracing.CodeChangeUnspecified)
	})
	activation := uint64(104)
	chain.config.AmsterdamTime = &activation
	hints := make(map[common.Hash]*state.LocalChanges)
	// The first view always falls back to full simulation. The second sees
	// only the local net changes, the third sees both sources after Amsterdam.
	views := []*resetChain{{chain, nil, true}, {chain, hints, true}, {chain, hints, false}}
	deadline := uint64(105)
	sponsored := func(id int, fee, tip uint64) *types.Transaction {
		return signedPoolTx(t, id, 20, 0, fee, tip, nil, func(tx *types.FrameTx) {
			tx.Frames[len(tx.Frames)-1].GasLimits.State = 0
		})
	}
	txs := []*types.Transaction{
		signedPoolTx(t, 1, 0, 0, 100, 2, nil, nil),
		sponsored(2, 100, 2), sponsored(3, 300, 4),
		signedPoolTx(t, 4, 0, 0, 100, 2, &deadline, nil),
		signedPoolTx(t, 5, 0, 0, 100, 2, nil, nil),
	}
	var pools []*FramePool
	var others []txpool.Reserver
	for _, view := range views {
		tracker := txpool.NewReservationTracker()
		pool := New(Config{GlobalSlots: 10}, view, nil)
		require.NoError(t, pool.Init(1, chain.head, tracker.NewHandle(0)))
		t.Cleanup(func() { pool.Close() })
		pools = append(pools, pool)
		others = append(others, tracker.NewHandle(1))
		for _, tx := range txs {
			addPoolTx(t, pool, tx, nil)
		}
		assertSimulations(t, pool, 5)
	}
	advance := func(timestamp uint64, list *bal.ConstructionBlockAccessList, op *state.AccountUpdate, change func(*state.StateDB), counts [3]uint64) {
		t.Helper()
		parent := chain.CurrentBlock()
		head := chain.extend(parent, timestamp, nil, list, change)
		updates := make(map[common.Hash]*state.AccountUpdate)
		if op != nil {
			updates[crypto.Keccak256Hash(op.Address[:])] = op
		}
		// The test chain allocates synthetic roots even for identical states.
		root := head.Root
		if op == nil {
			root = parent.Root
		}
		hints[head.Hash()] = state.NewStateUpdate(state.StorageKeyPlain, parent.Root, root, head.Number.Uint64(), nil, updates, nil).LocalChanges()
		require.NotNil(t, hints[head.Hash()])
		for i, pool := range pools {
			pool.Reset(parent, head)
			assertSimulations(t, pool, counts[i])
			assertFramePoolConsistent(t, pool)
			require.Equal(t, pools[0].slots, pool.slots)
			require.Equal(t, pools[0].byAccount, pool.byAccount)
			require.Equal(t, pools[0].bySlot, pool.bySlot)
			for _, tx := range txs {
				addr := *tx.FrameSender()
				require.Equal(t, pools[0].Nonce(addr), pool.Nonce(addr))
				entry, want := pool.txs[addr], pools[0].txs[addr]
				if want == nil {
					require.Nil(t, entry)
					assertReleased(t, others[i], addr)
					continue
				}
				require.NotNil(t, entry)
				require.Equal(t, want.tx.Hash(), entry.tx.Hash())
				require.Equal(t, want.simResult, entry.simResult)
				require.Equal(t, want.maxGas, entry.maxGas)
				require.Equal(t, want.feeCap, entry.feeCap)
				require.Equal(t, want.effectiveTip, entry.effectiveTip)
				require.Equal(t, pools[0].payers[want.payer].reserved, pool.payers[entry.payer].reserved)
				require.Equal(t, pools[0].payers[want.payer].coded, pool.payers[entry.payer].coded)
			}
		}
	}
	advance(101, nil, nil, nil, [3]uint64{5, 5, 5}) // initial full reset
	// A higher-tip sponsor transaction is individually insolvent. It must
	// not displace the lower-tip transaction the payer can still fund.
	prev := types.NewEmptyStateAccount()
	prev.Balance.SetUint64(1e18)
	next := prev.Copy()
	next.Balance.Set(txCost(txs[1]))
	advance(102, nil, &state.AccountUpdate{Address: payer, Origin: prev, Data: next}, func(s *state.StateDB) {
		s.SetBalance(payer, next.Balance, tracing.BalanceChangeUnspecified)
	}, [3]uint64{5, 0, 0})
	assertLive(t, pools[2], txs[1], true)
	assertLive(t, pools[2], txs[2], false)
	advance(103, nil, nil, nil, [3]uint64{4, 0, 0})
	advance(104, bal.NewConstructionBlockAccessList(), nil, nil, [3]uint64{4, 4, 4}) // P to A
	list := bal.NewConstructionBlockAccessList()
	list.StorageWrite(0, sender, key, common.Hash{1})
	list.StorageWrite(1, sender, key, common.Hash{})
	advance(105, list, nil, nil, [3]uint64{4, 0, 1}) // written then restored
	value := common.Hash{1}
	list = bal.NewConstructionBlockAccessList()
	list.StorageWrite(1, sender, key, value)
	account := prev.Copy()
	account.CodeHash = crypto.Keccak256(code)
	op := &state.AccountUpdate{Address: sender, Origin: account, Data: account,
		Storages:            map[common.Hash]common.Hash{crypto.Keccak256Hash(key[:]): value},
		StoragesOriginByKey: map[common.Hash]common.Hash{key: {}},
	}
	advance(106, list, op, func(s *state.StateDB) { s.SetState(sender, key, value) }, [3]uint64{3, 1, 1})
	assertLive(t, pools[2], txs[0], false)
	assertLive(t, pools[2], txs[3], false)
	// BAL misses the nonce change. Local and BAL decisions disagree, so
	// the combined view must fall back to full simulation.
	next = prev.Copy()
	next.Nonce++
	addr := poolAddress(t, 5)
	advance(107, bal.NewConstructionBlockAccessList(), &state.AccountUpdate{Address: addr, Origin: prev, Data: next}, func(s *state.StateDB) {
		s.SetNonce(addr, 1, tracing.NonceChangeUnspecified)
	}, [3]uint64{2, 1, 2})
	assertLive(t, pools[2], txs[4], false)
}
