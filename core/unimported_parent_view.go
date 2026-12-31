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

// UnimportedParentView resolves one unimported parent for a candidate build.
// CurrentHeader and other chain metadata continue to describe the backing chain.
type UnimportedParentView struct {
	unimportedChainReader
	importingBlock *types.Block
}

var (
	_ ChainContext          = (*UnimportedParentView)(nil)
	_ consensus.ChainReader = (*UnimportedParentView)(nil)
)

// NewUnimportedParentView overlays a single parent that extends the canonical
// head. The parent and its body must be treated as read-only.
func NewUnimportedParentView(chain *BlockChain, importingBlock *types.Block) *UnimportedParentView {
	return &UnimportedParentView{unimportedChainReader: chain, importingBlock: importingBlock}
}

func (c *UnimportedParentView) GetHeader(hash common.Hash, number uint64) *types.Header {
	if hash == c.importingBlock.Hash() && number == c.importingBlock.NumberU64() {
		return c.importingBlock.Header()
	}
	return c.unimportedChainReader.GetHeader(hash, number)
}

func (c *UnimportedParentView) GetHeaderByHash(hash common.Hash) *types.Header {
	if hash == c.importingBlock.Hash() {
		return c.importingBlock.Header()
	}
	return c.unimportedChainReader.GetHeaderByHash(hash)
}

func (c *UnimportedParentView) GetHeaderByNumber(number uint64) *types.Header {
	if number == c.importingBlock.NumberU64() {
		return c.importingBlock.Header()
	}
	return c.unimportedChainReader.GetHeaderByNumber(number)
}

func (c *UnimportedParentView) GetBlock(hash common.Hash, number uint64) *types.Block {
	if hash == c.importingBlock.Hash() && number == c.importingBlock.NumberU64() {
		return c.importingBlock
	}
	return c.unimportedChainReader.GetBlock(hash, number)
}

// UnimportedParentStateView adds the BAL-derived parent post-state to the
// unimported parent view. The backing state stays untouched.
type UnimportedParentStateView struct {
	*UnimportedParentView
	ctx       context.Context
	postState *state.StateDB
}

var _ consensus.ParentStateReader = (*UnimportedParentStateView)(nil)

// WithParentState binds the candidate state after checking proposer eligibility.
func (c *UnimportedParentView) WithParentState(ctx context.Context, postState *state.StateDB) *UnimportedParentStateView {
	return &UnimportedParentStateView{UnimportedParentView: c, ctx: ctx, postState: postState}
}

func (v *UnimportedParentStateView) ParentQueryContext() context.Context { return v.ctx }

// CandidateParentState returns an isolated state for one system contract query.
func (v *UnimportedParentStateView) CandidateParentState(hash common.Hash) (*state.StateDB, bool) {
	if v.importingBlock.Hash() != hash || v.postState == nil {
		return nil, false
	}
	return v.postState.Copy(), true
}
