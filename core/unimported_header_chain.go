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

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
)

type candidateChainReader interface {
	consensus.ChainReader
	Engine() consensus.Engine
}

// UnimportedHeaderChain resolves one unimported parent for a candidate build.
// CurrentHeader and other chain metadata continue to describe the backing chain.
type UnimportedHeaderChain struct {
	candidateChainReader
	parent *types.Block
}

var (
	_ ChainContext          = (*UnimportedHeaderChain)(nil)
	_ consensus.ChainReader = (*UnimportedHeaderChain)(nil)
)

// NewUnimportedHeaderChain overlays a single parent that extends the canonical
// head. The parent and its body must be treated as read-only.
func NewUnimportedHeaderChain(chain *BlockChain, parent *types.Block) *UnimportedHeaderChain {
	return &UnimportedHeaderChain{candidateChainReader: chain, parent: parent}
}

func (c *UnimportedHeaderChain) GetHeader(hash common.Hash, number uint64) *types.Header {
	if hash == c.parent.Hash() && number == c.parent.NumberU64() {
		return c.parent.Header()
	}
	return c.candidateChainReader.GetHeader(hash, number)
}

func (c *UnimportedHeaderChain) GetHeaderByHash(hash common.Hash) *types.Header {
	if hash == c.parent.Hash() {
		return c.parent.Header()
	}
	return c.candidateChainReader.GetHeaderByHash(hash)
}

func (c *UnimportedHeaderChain) GetHeaderByNumber(number uint64) *types.Header {
	if number == c.parent.NumberU64() {
		return c.parent.Header()
	}
	return c.candidateChainReader.GetHeaderByNumber(number)
}

func (c *UnimportedHeaderChain) GetBlock(hash common.Hash, number uint64) *types.Block {
	if hash == c.parent.Hash() && number == c.parent.NumberU64() {
		return c.parent
	}
	return c.candidateChainReader.GetBlock(hash, number)
}

// BALParallelBuildView adds the BAL-derived parent post-state to the header
// view used for building a child. The backing state stays untouched.
type BALParallelBuildView struct {
	*UnimportedHeaderChain
	ctx       context.Context
	postState *state.StateDB
}

var _ consensus.ParentStateReader = (*BALParallelBuildView)(nil)

// WithParentState binds the candidate state after checking proposer eligibility.
func (c *UnimportedHeaderChain) WithParentState(ctx context.Context, postState *state.StateDB) *BALParallelBuildView {
	return &BALParallelBuildView{UnimportedHeaderChain: c, ctx: ctx, postState: postState}
}

func (v *BALParallelBuildView) ParentQueryContext() context.Context { return v.ctx }

// CandidateParentState returns an isolated state for one system contract query.
func (v *BALParallelBuildView) CandidateParentState(hash common.Hash) (*state.StateDB, bool) {
	if v.parent.Hash() != hash || v.postState == nil {
		return nil, false
	}
	return v.postState.Copy(), true
}
