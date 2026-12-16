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

package gasprice

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

type frameBackend struct {
	OracleBackend
	config *params.ChainConfig
	block  *types.Block
}

func (b *frameBackend) ChainConfig() *params.ChainConfig { return b.config }
func (b *frameBackend) BlockByNumber(context.Context, rpc.BlockNumber) (*types.Block, error) {
	return b.block, nil
}

func TestFrameRewards(t *testing.T) {
	config := *params.ParliaTestChainConfig
	config.PtolemyIITime, config.AmsterdamTime = new(uint64), new(uint64)
	*config.AmsterdamTime = 2

	tx := types.NewTx(&types.FrameTx{
		ChainID: uint256.MustFromBig(config.ChainID), Sender: common.Address{1},
		Frames: []types.Frame{{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 1000}}},
		Fees:   types.Fees{MaxFee: uint256.NewInt(250000), MaxPriorityFeePerGas: uint256.NewInt(15)},
	})
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	other := types.MustSignNewTx(key, types.LatestSigner(&config), &types.LegacyTx{GasPrice: big.NewInt(13), Gas: 21000})
	// The same signed budget straddles the ordinary price of 13 across the fork.
	for _, tc := range []struct {
		time, used uint64
		low, high  int64
	}{{1, 22000, 11, 13}, {2, 13000, 13, 15}} {
		header := &types.Header{Number: big.NewInt(1), Time: tc.time, BaseFee: big.NewInt(0), GasLimit: 1000000, GasUsed: 21000 + tc.used}
		block := types.NewBlockWithHeader(header).WithBody(types.Body{Transactions: []*types.Transaction{other, tx}})
		oracle := &Oracle{backend: &frameBackend{config: &config, block: block}}
		bf := &blockFees{blockNumber: 1, header: header, block: block, receipts: types.Receipts{{GasUsed: 21000}, {GasUsed: tc.used}}}
		oracle.processBlock(bf, []float64{0, 100})
		require.NoError(t, bf.err)
		require.Equal(t, []*big.Int{big.NewInt(tc.low), big.NewInt(tc.high)}, bf.results.reward)
		result := make(chan results, 1)
		oracle.getBlockValues(context.Background(), 1, 1, nil, result, nil)
		res := <-result
		require.NoError(t, res.err)
		require.Equal(t, []*big.Int{big.NewInt(tc.low)}, res.values)
	}
}
