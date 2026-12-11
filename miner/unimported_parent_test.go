package miner

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestUnimportedParentStateIsIsolatedAcrossBuilds(t *testing.T) {
	w, _, ancestor, parentHeader, _ := laneMinerChain(t, false)
	account := common.Address{0xaa}
	blockBAL := bal.NewConstructionBlockAccessList()
	blockBAL.BalanceChange(1, account, uint256.NewInt(7))
	list := blockBAL.ToEncodingObj()
	hash := list.Hash()
	parentHeader.BlockAccessListHash = &hash
	parent := types.NewBlockWithHeader(parentHeader).WithAccessList(list)

	ctx, err := w.unimportedParent(ancestor, parent)
	require.NoError(t, err)
	require.Nil(t, w.chain.GetBlock(parent.Hash(), parent.NumberU64()))
	require.Same(t, parent, ctx.chain.GetBlock(parent.Hash(), parent.NumberU64()))

	child := &types.Header{
		ParentHash: parent.Hash(),
		Number:     new(big.Int).Add(parent.Number(), common.Big1),
		Time:       parent.Time() + 1,
		GasLimit:   parent.GasLimit(),
		Difficulty: common.Big1,
		BaseFee:    common.Big0,
	}
	first, err := w.makeEnv(ctx, child, common.Address{}, nil, false)
	require.NoError(t, err)
	defer first.discard()
	require.Equal(t, uint64(7), first.state.GetBalance(account).Uint64())
	first.state.SetBalance(account, uint256.NewInt(9), tracing.BalanceChangeUnspecified)
	require.Equal(t, ancestor.Hash(), first.evm.Context.GetHash(ancestor.Number.Uint64()))

	second, err := w.makeEnv(ctx, child, common.Address{}, nil, false)
	require.NoError(t, err)
	defer second.discard()
	require.Equal(t, uint64(7), second.state.GetBalance(account).Uint64())
	require.Equal(t, uint64(7), ctx.candidateState.GetBalance(account).Uint64())
}
