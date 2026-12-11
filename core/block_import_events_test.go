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
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"
)

func TestBlockImportStartedEvent(t *testing.T) {
	for _, name := range []string{"canonical", "execution failure", "without attachment", "invalid attachment"} {
		t.Run(name, func(t *testing.T) {
			chain, blocks, _, _ := balReplayTestChain(t, rawdb.PathScheme)
			block := blocks[0]
			header := block.Header()
			switch name {
			case "execution failure":
				header.Root = common.Hash{0xff}
				block = block.WithSeal(header)
			case "without attachment":
				block = block.WithAccessListUnsafe(nil)
			case "invalid attachment":
				header.BlockAccessListHash = &common.Hash{0xff}
				block = block.WithSeal(header)
			}
			events := make(chan BlockImportStartedEvent, 1)
			sub := chain.SubscribeBlockImportStartedEvent(events)
			defer sub.Unsubscribe()
			// An unread subscriber must not hold up InsertChain.
			idle := chain.SubscribeBlockImportStartedEvent(make(chan BlockImportStartedEvent))
			defer idle.Unsubscribe()

			var started *BlockImportStartedEvent
			chain.logger = &tracing.Hooks{OnBlockStart: func(tracing.BlockEvent) {
				select {
				case ev := <-events:
					started = &ev
				default:
				}
			}}
			_, err := chain.InsertChain(types.Blocks{block})
			if name == "invalid attachment" || name == "without attachment" {
				if name == "invalid attachment" {
					require.ErrorContains(t, err, "access list hash mismatch")
				} else {
					require.NoError(t, err)
				}
				require.Nil(t, started)
				require.Empty(t, events)
				return
			}
			require.NotNil(t, started, "event must be available by the start of execution")
			require.Equal(t, block.Hash(), started.Block.Hash())
			require.Equal(t, block.ParentHash(), started.Ancestor.Hash())
			require.Equal(t, block.AccessList().Hash(), started.Block.AccessList().Hash())
			var result error
			var ok bool
			select {
			case result, ok = <-started.Result:
			default:
				t.Fatal("block import did not report its outcome")
			}
			if name == "execution failure" {
				require.Error(t, err)
				require.True(t, ok)
				require.Equal(t, err, result)
				select {
				case _, open := <-started.Result:
					require.False(t, open)
				default:
					t.Fatal("result channel remains open after a failure")
				}
				return
			}
			require.NoError(t, err)
			require.False(t, ok)
			require.NoError(t, result)
			require.Equal(t, block.Hash(), chain.CurrentBlock().Hash())
		})
	}
}
