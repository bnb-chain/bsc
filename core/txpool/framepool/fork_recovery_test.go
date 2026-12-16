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
	"context"
	"fmt"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// TestFramePoolForkRecovery runs a fixed sequence of synthetic heads. Chain
// roots identify snapshots in the harness. Real EVM execution on each branch
// determines receipts, fees, nonces and the independently compared trie roots.
func TestFramePoolForkRecovery(t *testing.T) {
	var payer common.Address
	chain := setupFrameChain(t, func(db *state.StateDB) {
		payer, _ = deployPaymaster(t, db, poolAddress(t, 20))
		db.SetCode(params.FrameTxExpiryVerifier, nil, tracing.CodeChangeUnspecified)
	})
	p, a := uint64(101), uint64(104)
	cfg := chain.Config()
	cfg.PtolemyIITime, cfg.AmsterdamTime = &p, &a
	genesis := chain.CurrentBlock()
	local := make(map[common.Hash]*state.LocalChanges)
	views := []*resetChain{{chain, nil, true}, {chain, local, true}, {chain, local, false}}
	pools := make([]*FramePool, len(views))
	others := make([]txpool.Reserver, len(views))
	for i, view := range views {
		tracker := txpool.NewReservationTracker()
		others[i] = tracker.NewHandle(1)
		pool := New(Config{GlobalSlots: 10, PriceBump: 10}, view, nil)
		pools[i] = pool
		require.NoError(t, pool.Init(1, genesis, tracker.NewHandle(0)))
		t.Cleanup(func() { pool.Close() })
	}

	original := sponsoredPayment(t, 1, 20, payer, 10000000, 2, nil)
	replacement := sponsoredPayment(t, 1, 20, payer, 12000000, 3, nil)
	other := sponsoredPayment(t, 2, 20, payer, 10000000, 2, nil)
	stateful := sponsoredPayment(t, 3, 20, payer, 10000000, 2, func(tx *types.FrameTx) {
		tx.Frames[3].GasLimits.State = 100
	})
	add := func(tx *types.Transaction, want error) {
		t.Helper()
		for _, pool := range pools {
			addPoolTx(t, pool, tx, want)
		}
	}
	check := func(head *types.Header, want ...*types.Transaction) {
		t.Helper()
		db := chain.states[head.Root]
		var reserved uint256.Int
		live := make(map[common.Address]bool)
		for _, tx := range want {
			reserved.Add(&reserved, tx.FrameMaxFee())
			live[*tx.FrameSender()] = true
		}
		rules := cfg.Rules(head.Number, true, head.Time)
		root := db.Copy().IntermediateRoot(rules)
		for i, pool := range pools {
			require.Equal(t, head.Hash(), pool.head.Load().Hash())
			require.False(t, pool.unreconciled)
			require.Equal(t, root, pool.state.Copy().IntermediateRoot(rules))
			assertFramePoolConsistent(t, pool)
			require.Equal(t, pools[0].byAccount, pool.byAccount)
			require.Equal(t, pools[0].bySlot, pool.bySlot)
			require.Len(t, pool.all, len(want))
			assertLive(t, pool, original, false)
			if len(want) == 0 {
				require.Empty(t, pool.payers)
			} else {
				require.Equal(t, reserved, pool.payers[payer].reserved)
			}
			for _, tx := range want {
				entry := pool.all[tx.Hash()]
				require.NotNil(t, entry)
				quote, err := tx.FrameGasQuote(rules, nil)
				require.NoError(t, err)
				require.Equal(t, quote.MaxGas, entry.maxGas)
				require.Equal(t, pools[0].all[tx.Hash()].simResult, entry.simResult)
				require.Equal(t, pools[0].all[tx.Hash()].effectiveTip, entry.effectiveTip)
			}
			for id := 1; id <= 3; id++ {
				sender := poolAddress(t, id)
				require.Equal(t, live[sender], others[i].Has(sender))
				n := db.GetNonce(sender)
				if live[sender] {
					n++
				}
				require.Equal(t, n, pool.Nonce(sender))
			}
		}
	}
	reset := func(head *types.Header, want ...*types.Transaction) {
		t.Helper()
		for _, pool := range pools {
			pool.Reset(pool.head.Load(), head)
		}
		check(head, want...)
	}
	add(original, core.ErrTxTypeNotSupported)
	first := chain.extend(genesis, p, nil, nil, func(db *state.StateDB) {
		db.SetCode(params.FrameTxExpiryVerifier, params.FrameTxExpiryVerifierCode, tracing.CodeChangeSystemContractUpgrade)
		db.Finalise(cfg.Rules(big.NewInt(2), true, p))
	})
	reset(first)
	add(original, nil)
	add(replacement, nil)
	add(other, nil)
	add(stateful, types.ErrFrameTxInvalidFormat)
	check(first, replacement, other)
	pGas := pools[0].all[replacement.Hash()].maxGas

	// Execute one sponsored transaction on an independent branch, then
	// construct local state hints from the actual post-state for comparison.
	include := func(parent *types.Header, timestamp uint64) (*types.Header, common.Hash, uint64) {
		t.Helper()
		header := types.CopyHeader(parent)
		header.Number.Add(header.Number, common.Big1)
		header.Time, header.ParentHash = timestamp, parent.Hash()
		amsterdam := cfg.IsAmsterdam(header.Number, timestamp)
		var list *bal.ConstructionBlockAccessList
		if amsterdam {
			list = bal.NewConstructionBlockAccessList()
		}
		before := chain.states[parent.Root]
		sender := *replacement.FrameSender()
		var gas uint64
		head := chain.extend(parent, timestamp, types.Transactions{replacement}, list, func(db *state.StateDB) {
			evm := runtime.NewEnv(&runtime.Config{State: db, ChainConfig: cfg, BlockNumber: header.Number, Time: timestamp,
				Difficulty: header.Difficulty, Random: &header.MixDigest, GasLimit: header.GasLimit, BaseFee: header.BaseFee, BlobBaseFee: common.Big0, GasPrice: common.Big0})
			defer evm.Release()
			db.SetTxContext(replacement.Hash(), 0, 1)
			receipt, accesses, err := core.ApplyTransaction(context.Background(), evm, core.NewGasPool(header.GasLimit), db, header, replacement)
			require.NoError(t, err)
			require.Equal(t, types.ReceiptStatusSuccessful, receipt.Status)
			require.Equal(t, payer, *receipt.Payer)
			if amsterdam {
				list.Merge(accesses)
			}
			gas = receipt.GasUsed
			require.NotZero(t, gas)
			require.Equal(t, uint64(1), db.GetNonce(sender))
			require.Equal(t, before.GetBalance(sender), db.GetBalance(sender))
			require.Equal(t, gas*13, before.GetBalance(payer).Uint64()-db.GetBalance(payer).Uint64())
			require.Equal(t, gas*3, db.GetBalance(consensus.SystemAddress).Uint64())
		})
		after := chain.states[head.Root]
		updates := make(map[common.Hash]*state.AccountUpdate)
		for _, addr := range []common.Address{sender, payer, consensus.SystemAddress} {
			account := func(db *state.StateDB) *types.StateAccount {
				if !db.Exist(addr) {
					return nil
				}
				hash := db.GetCodeHash(addr)
				return &types.StateAccount{Balance: db.GetBalance(addr).Clone(), Nonce: db.GetNonce(addr), CodeHash: hash[:]}
			}
			updates[crypto.Keccak256Hash(addr[:])] = &state.AccountUpdate{Address: addr, Origin: account(before), Data: account(after)}
		}
		local[head.Hash()] = state.NewStateUpdate(state.StorageKeyPlain, parent.Root, head.Root, head.Number.Uint64(), nil, updates, nil).LocalChanges()
		require.NotNil(t, local[head.Hash()])
		return head, after.Copy().IntermediateRoot(cfg.Rules(head.Number, true, timestamp)), gas
	}
	for _, pool := range pools {
		pool.simulations.Store(0)
	}
	minedP, pRoot, chargedP := include(first, 102)
	reset(minedP, other)
	for i, want := range []uint64{2, 1, 1} {
		assertSimulations(t, pools[i], want)
	}
	// The original pending variant must not return when the replacement
	// is displaced. The head returns to a pre-approval state.
	sibling := chain.extend(first, 103, nil, nil, nil)
	reset(sibling, replacement, other)
	require.Zero(t, chain.states[sibling.Root].GetNonce(*replacement.FrameSender()))
	activated := chain.extend(sibling, a, nil, bal.NewConstructionBlockAccessList(), nil)
	reset(activated, replacement, other)
	require.NotEqual(t, pGas, pools[0].all[replacement.Hash()].maxGas)
	add(stateful, nil)
	for _, pool := range pools {
		pool.simulations.Store(0)
	}
	minedA, aRoot, chargedA := include(activated, 105)
	reset(minedA, other, stateful)
	for i, want := range []uint64{3, 1, 1} {
		assertSimulations(t, pools[i], want)
	}
	// Dropping Amsterdam changes the quote and invalidates state budgets.
	reset(sibling, replacement, other)
	require.Equal(t, pGas, pools[0].all[replacement.Hash()].maxGas)
	reset(activated, replacement, other)
	replayA, root, gas := include(activated, 106)
	reset(replayA, other)
	require.Equal(t, aRoot, root)
	require.Equal(t, chargedA, gas)
	// Roll back past P, including the block containing the replacement.
	// Public admission is closed even for displaced, validly signed frames.
	reset(genesis)
	add(replacement, core.ErrTxTypeNotSupported)
	reset(first)
	add(replacement, nil)
	replayP, root, gas := include(first, 103)
	reset(replayP)
	require.Equal(t, pRoot, root)
	require.Equal(t, chargedP, gas)
	// Repeated notification of the same tip cannot re-charge or re-inject.
	reset(replayP)
	require.Equal(t, uint64(1), pools[0].state.GetNonce(*replacement.FrameSender()))
}

// BenchmarkFramePoolRevalidation is optional. It measures reset on unrelated
// heads at two load levels. No timing or throughput threshold affects CI.
func BenchmarkFramePoolRevalidation(b *testing.B) {
	for _, profile := range []struct {
		name                         string
		amsterdam, local, accessList bool
	}{
		{"P/full", false, false, false},
		{"P/local", false, true, false},
		{"A/full", true, false, false},
		{"A/local", true, true, false},
		{"A/BAL", true, false, true},
	} {
		for _, count := range []int{4, 24} {
			b.Run(fmt.Sprintf("%s/%d-of-32", profile.name, count), func(b *testing.B) {
				chain := setupFrameChain(b, nil)
				if !profile.amsterdam {
					chain.config.AmsterdamTime = nil
				}
				hints := make(map[common.Hash]*state.LocalChanges)
				pool := New(Config{GlobalSlots: 32}, &resetChain{chain, hints, !profile.accessList}, nil)
				require.NoError(b, pool.Init(1, chain.head, txpool.NewReservationTracker().NewHandle(0)))
				b.Cleanup(func() { pool.Close() })
				for id := 1; id <= count; id++ {
					tx := signedPoolTx(b, id, 0, 0, 100, 2, nil, nil)
					require.NoError(b, pool.Add([]*types.Transaction{tx}, true)[0])
				}
				parent := chain.CurrentBlock()
				pool.Reset(nil, parent)
				pool.simulations.Store(0)
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					var list *bal.ConstructionBlockAccessList
					if profile.accessList {
						list = bal.NewConstructionBlockAccessList()
					}
					// No block state changes. Reuse the immutable snapshot
					// and keep the in-memory test chain bounded.
					next := types.CopyHeader(parent)
					next.Number.Add(parent.Number, common.Big1)
					next.Time++
					next.ParentHash = parent.Hash()
					block := types.NewBlockWithHeader(next)
					if list != nil {
						encoded := list.ToEncodingObj()
						hash := encoded.Hash()
						next.BlockAccessListHash = &hash
						block = types.NewBlockWithHeader(next).WithAccessList(encoded)
					}
					chain.blocks[next.Hash()] = block
					chain.head = next
					if profile.local {
						hints[next.Hash()] = state.NewStateUpdate(state.StorageKeyPlain, parent.Root, next.Root, next.Number.Uint64(), nil, nil, nil).LocalChanges()
					}
					b.StartTimer()
					pool.Reset(parent, next)
					b.StopTimer()
					delete(chain.blocks, parent.Hash())
					delete(hints, parent.Hash())
					parent = next
					b.StartTimer()
				}
				require.Len(b, pool.all, count)
				b.ReportMetric(float64(pool.simulations.Load())/float64(b.N), "simulations/op")
			})
		}
	}
}
