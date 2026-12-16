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
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/event"
	"github.com/stretchr/testify/require"
)

func TestLocalChangesAtHead(t *testing.T) {
	cfg, g, key := laneGenesis(t, laneTestGasLimit)
	p, a := uint64(25), uint64(35)
	cfg.PtolemyIITime, cfg.AmsterdamTime = &p, &a
	engine := struct{ consensus.Engine }{&mockParlia{Engine: ethash.NewFullFaker()}}
	signer := types.LatestSigner(cfg)
	_, blocks, _ := GenerateChainWithGenesis(g, engine, 4, func(i int, b *BlockGen) {
		b.AddTx(key.sign(t, signer, uint64(i), key.addr, common.Big0, 60_000, nil))
	})
	for _, tc := range []struct {
		name, scheme          string
		archive, trace, local bool
	}{
		{"hash", rawdb.HashScheme, false, false, false},
		{"path", rawdb.PathScheme, false, true, false},
		{"archive", rawdb.HashScheme, true, true, true},
		{"local", rawdb.PathScheme, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := rawdb.NewMemoryDatabase()
			defer db.Close()
			config := DefaultConfig().WithStateScheme(tc.scheme).WithArchive(tc.archive)
			seen := make(map[uint64]int)
			if tc.trace {
				config.VmConfig.Tracer = &tracing.Hooks{OnStateUpdate: func(update *tracing.StateUpdate) {
					seen[update.BlockNumber]++
				}}
			}
			bc, err := NewBlockChain(db, g, engine, config)
			require.NoError(t, err)
			defer bc.Stop()
			heads := make(chan ChainHeadEvent, 1)
			sub := bc.SubscribeChainHeadEvent(heads)
			defer sub.Unsubscribe()
			for i, b := range blocks {
				if tc.local {
					s, err := bc.State()
					require.NoError(t, err)
					res, err := NewStateProcessor(bc.hc).Process(context.Background(), b, s, nil, nil, vm.Config{}, nil)
					require.NoError(t, err)
					status, err := bc.WriteBlockAndSetHead(b, res.Receipts, res.Logs, s, new(event.TypeMux))
					require.NoError(t, err)
					require.Equal(t, CanonStatTy, status)
				} else {
					_, err := bc.InsertChain(types.Blocks{b})
					require.NoError(t, err)
				}
				var head *types.Header
				select {
				case e := <-heads:
					head = e.Header
				default:
					t.Fatal("missing head event")
				}
				require.Equal(t, b.Hash(), head.Hash())
				if tc.trace {
					require.Equal(t, 1, seen[b.NumberU64()])
				}
				changes := bc.LocalStateChanges(head.Hash(), head.ParentHash)
				if i < 2 {
					require.Nil(t, changes)
					continue
				}
				require.NotNil(t, changes)
				require.Equal(t, blocks[i-1].Root(), changes.OriginRoot())
				require.Nil(t, bc.LocalStateChanges(b.Hash(), common.Hash{}))
				fields := make(map[common.Address]state.AccountFields)
				changes.RangeAccounts(func(addr common.Address, f state.AccountFields) { fields[addr] = f })
				require.NotZero(t, fields[key.addr]&state.NonceChanged)
				*changes = state.LocalChanges{}
				require.Equal(t, blocks[i-1].Root(), bc.LocalStateChanges(b.Hash(), b.ParentHash()).OriginRoot())
			}
			require.NoError(t, bc.SetHead(2))
			require.Nil(t, bc.LocalStateChanges(blocks[3].Hash(), blocks[3].ParentHash()))
		})
	}
}

type failedChangeDB struct {
	state.Database
	commits int
}

func (db *failedChangeDB) Commit(*state.StateUpdate) error {
	db.commits++
	return errors.New("injected write failure")
}

func TestLocalChangesWriteFailure(t *testing.T) {
	cfg, g, _ := laneGenesis(t, laneTestGasLimit)
	cfg.JennerTime, cfg.PtolemyIITime = new(uint64), new(uint64)
	engine := struct{ consensus.Engine }{&mockParlia{Engine: ethash.NewFullFaker()}}
	_, blocks, _ := GenerateChainWithGenesis(g, engine, 1, nil)
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	bc, err := NewBlockChain(db, g, engine, nil)
	require.NoError(t, err)
	defer bc.Stop()
	s, err := bc.State()
	require.NoError(t, err)
	fail := &failedChangeDB{Database: s.Database()}
	s, err = state.New(bc.Genesis().Root(), fail)
	require.NoError(t, err)
	block := blocks[0]
	require.ErrorContains(t, bc.writeBlockWithState(block, nil, s), "injected write failure")
	require.Equal(t, 1, fail.commits)
	require.Nil(t, bc.LocalStateChanges(block.Hash(), block.ParentHash()))
}
