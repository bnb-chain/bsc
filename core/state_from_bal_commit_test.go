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
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"
)

func TestStateFromBALCommit(t *testing.T) {
	for _, scheme := range []string{rawdb.HashScheme, rawdb.PathScheme} {
		t.Run(scheme, func(t *testing.T) {
			chain, blocks, receipts, recipient := balReplayTestChain(t, scheme)
			parent, child := blocks[0], blocks[1]

			_, err := chain.InsertChain(types.Blocks{parent})
			require.NoError(t, err)

			header := child.Header()
			header.Root = common.Hash{}
			statedb, err := chain.StateFromBAL(parent.Header(), header, child.AccessList())
			require.NoError(t, err)
			header.Root = statedb.IntermediateRoot(chain.Config().Rules(header.Number, false, header.Time))
			require.NoError(t, statedb.Error())
			require.Equal(t, child.Root(), header.Root)
			candidate := child.WithSeal(header)
			require.Equal(t, child.Hash(), candidate.Hash())
			var logs []*types.Log
			for _, receipt := range receipts[1] {
				logs = append(logs, receipt.Logs...)
			}
			status, err := chain.WriteBlockAndSetHead(candidate, receipts[1], logs, statedb, nil)
			require.NoError(t, err)
			require.Equal(t, CanonStatTy, status)

			reopened, err := chain.State()
			require.NoError(t, err)
			require.Equal(t, uint64(2), reopened.GetBalance(recipient).Uint64())
			_, err = chain.InsertChain(blocks[2:])
			require.NoError(t, err)
		})
	}
}
