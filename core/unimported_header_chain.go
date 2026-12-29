package core

import (
	"context"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
)

type unimportedChainReader interface {
	consensus.ChainReader
	Engine() consensus.Engine
}

// UnimportedHeaderChain resolves one unimported parent for a candidate build.
// CurrentHeader and other chain metadata continue to describe the backing chain.
type UnimportedHeaderChain struct {
	unimportedChainReader
	importingBlock *types.Block
}

var (
	_ ChainContext          = (*UnimportedHeaderChain)(nil)
	_ consensus.ChainReader = (*UnimportedHeaderChain)(nil)
)

// NewUnimportedHeaderChain overlays a single parent that extends the canonical
// head. The parent and its body must be treated as read-only.
func NewUnimportedHeaderChain(chain *BlockChain, importingBlock *types.Block) *UnimportedHeaderChain {
	return &UnimportedHeaderChain{unimportedChainReader: chain, importingBlock: importingBlock}
}

func (c *UnimportedHeaderChain) GetHeader(hash common.Hash, number uint64) *types.Header {
	if hash == c.importingBlock.Hash() && number == c.importingBlock.NumberU64() {
		return c.importingBlock.Header()
	}
	return c.unimportedChainReader.GetHeader(hash, number)
}

func (c *UnimportedHeaderChain) GetHeaderByHash(hash common.Hash) *types.Header {
	if hash == c.importingBlock.Hash() {
		return c.importingBlock.Header()
	}
	return c.unimportedChainReader.GetHeaderByHash(hash)
}

func (c *UnimportedHeaderChain) GetHeaderByNumber(number uint64) *types.Header {
	if number == c.importingBlock.NumberU64() {
		return c.importingBlock.Header()
	}
	return c.unimportedChainReader.GetHeaderByNumber(number)
}

func (c *UnimportedHeaderChain) GetBlock(hash common.Hash, number uint64) *types.Block {
	if hash == c.importingBlock.Hash() && number == c.importingBlock.NumberU64() {
		return c.importingBlock
	}
	return c.unimportedChainReader.GetBlock(hash, number)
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
	if v.importingBlock.Hash() != hash || v.postState == nil {
		return nil, false
	}
	return v.postState.Copy(), true
}
