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

	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/stretchr/testify/require"
)

func TestUnimportedHeaderChainLookups(t *testing.T) {
	chain, blocks, _, _ := balReplayTestChain(t, rawdb.PathScheme)
	base, parent, child := chain.CurrentHeader(), blocks[0], blocks[1].Header()
	competingHeader := parent.Header()
	competingHeader.Time++
	competing := parent.WithSeal(competingHeader)
	view := NewUnimportedHeaderChain(chain, parent)
	other := NewUnimportedHeaderChain(chain, competing)

	require.Equal(t, base.Hash(), view.CurrentHeader().Hash())
	require.Nil(t, chain.GetHeaderByHash(parent.Hash()))
	require.Nil(t, chain.GetBlock(parent.Hash(), parent.NumberU64()))
	require.Same(t, parent, view.GetBlock(parent.Hash(), parent.NumberU64()))
	require.Equal(t, base.Hash(), view.GetBlock(base.Hash(), base.Number.Uint64()).Hash())
	require.Nil(t, view.GetBlock(competing.Hash(), competing.NumberU64()))
	require.Nil(t, view.GetBlock(parent.Hash(), base.Number.Uint64()))
	require.Equal(t, parent.Hash(), view.GetHeaderByNumber(parent.NumberU64()).Hash())
	require.Equal(t, parent.Hash(), view.GetHeaderByHash(parent.Hash()).Hash())
	require.Nil(t, view.GetHeader(parent.Hash(), base.Number.Uint64()))
	require.Nil(t, view.GetHeader(competing.Hash(), competing.NumberU64()))
	require.Equal(t, competing.Hash(), other.GetHeaderByNumber(parent.NumberU64()).Hash())

	// Looking up N-1 needs the unimported header, whereas N can be returned
	// directly from the child's ParentHash even without the overlay.
	require.Equal(t, base.Hash(), GetHashFn(child, view)(base.Number.Uint64()))
}
