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
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

type balReplayTestEngine struct{ consensus.Engine }

// BSC finalization is not supposed to mint Ethash block rewards.
func (balReplayTestEngine) Finalize(consensus.ChainHeaderReader, *types.Header, vm.StateDB, *types.Body, *[]*types.Receipt, *[]*types.Transaction, *uint64, *tracing.Hooks) error {
	return nil
}

// This fixture writes to the same account in consecutive blocks so a child
// delta based on the grandparent would have the wrong original value.
func balReplayTestChain(t *testing.T, scheme string) (*BlockChain, []*types.Block, []types.Receipts, common.Address) {
	t.Helper()
	config, genesis, key := laneGenesis(t, laneTestGasLimit)
	config.JennerTime = nil
	config.AmsterdamTime = new(uint64)
	engine := balReplayTestEngine{ethash.NewFullFaker()}
	recipient := common.Address{0xaa}
	signer := types.LatestSigner(config)
	_, blocks, receipts := GenerateChainWithGenesis(genesis, engine, 3, func(i int, b *BlockGen) {
		b.AddTx(key.sign(t, signer, uint64(i), recipient, big.NewInt(1), 500_000, nil))
	})
	for _, blockReceipts := range receipts {
		require.Equal(t, types.ReceiptStatusSuccessful, blockReceipts[0].Status)
	}
	chain, err := NewBlockChain(rawdb.NewMemoryDatabase(), genesis, engine, DefaultConfig().WithStateScheme(scheme))
	require.NoError(t, err)
	t.Cleanup(chain.Stop)
	return chain, blocks, receipts, recipient
}

func TestStateFromBALDefersRoot(t *testing.T) {
	chain, blocks, _, recipient := balReplayTestChain(t, rawdb.PathScheme)
	ancestor, parent := chain.CurrentBlock(), blocks[0].Header()
	require.Nil(t, chain.GetHeaderByHash(parent.Hash()))

	candidate, err := chain.StateFromBAL(ancestor, parent, blocks[0].AccessList())
	require.NoError(t, err)
	require.Equal(t, uint64(1), candidate.GetBalance(recipient).Uint64())

	child := candidate.Copy()
	child.SetBalance(recipient, uint256.NewInt(3), tracing.BalanceChangeUnspecified)
	require.Equal(t, uint64(1), candidate.GetBalance(recipient).Uint64())

	base, err := chain.State()
	require.NoError(t, err)
	require.True(t, base.GetBalance(recipient).IsZero())

	_, err = chain.StateFromBAL(ancestor, parent, nil)
	require.ErrorContains(t, err, "missing block access list")
	parent.Root = common.Hash{0xff}
	unverified, err := chain.StateFromBAL(ancestor, parent, blocks[0].AccessList())
	require.NoError(t, err, "the advertised root does not gate construction")
	rules := chain.Config().Rules(parent.Number, false, parent.Time)
	require.Equal(t, blocks[0].Root(), candidate.IntermediateRoot(rules))
	require.NotEqual(t, parent.Root, unverified.IntermediateRoot(rules))
	require.NoError(t, candidate.Error())
	require.NoError(t, unverified.Error())
}
