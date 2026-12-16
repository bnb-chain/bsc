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

package graphql

import (
	"context"
	"fmt"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/internal/ethapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/graph-gophers/graphql-go"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

type frameBackend struct {
	ethapi.Backend
	config      *params.ChainConfig
	head, mined *types.Header
	tx          *types.Transaction
}

func (b *frameBackend) ChainConfig() *params.ChainConfig                  { return b.config }
func (b *frameBackend) CurrentHeader() *types.Header                      { return b.head }
func (b *frameBackend) GetPoolTransaction(common.Hash) *types.Transaction { return b.tx }
func (b *frameBackend) HeaderByNumberOrHash(context.Context, rpc.BlockNumberOrHash) (*types.Header, error) {
	return b.mined, nil
}
func (b *frameBackend) GetCanonicalTransaction(common.Hash) (bool, *types.Transaction, common.Hash, uint64, uint64) {
	if b.mined == nil {
		return false, nil, common.Hash{}, 0, 0
	}
	return true, b.tx, b.mined.Hash(), b.mined.Number.Uint64(), 0
}

func TestFrameGasFields(t *testing.T) {
	config := *params.ParliaTestChainConfig
	config.PtolemyIITime, config.AmsterdamTime = new(uint64), new(uint64)
	*config.AmsterdamTime = 2

	tx := types.NewTx(&types.FrameTx{
		ChainID: uint256.MustFromBig(config.ChainID), Sender: common.Address{1},
		Frames: []types.Frame{{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 1000}}},
		Fees:   types.Fees{MaxFee: uint256.NewInt(250000), MaxPriorityFeePerGas: uint256.NewInt(15)},
	})
	p := &types.Header{Number: big.NewInt(1), Time: 1, BaseFee: big.NewInt(0)}
	a := &types.Header{Number: big.NewInt(2), Time: 2, BaseFee: big.NewInt(0)}
	// The signed budget covers 11 wei per gas under P and 18 under A.
	// Only the mined price is constrained by the tip cap of 15.
	for _, tc := range []struct {
		head, mined *types.Header
		gas, price  uint64
		effective   string
	}{
		{p, nil, 22475, 11, "null"},
		{a, nil, 13475, 18, "null"},
		{a, p, 22475, 11, `"0xb"`},
		{a, a, 13475, 15, `"0xf"`},
	} {
		b := &frameBackend{config: &config, head: tc.head, mined: tc.mined, tx: tx}
		s, err := graphql.ParseSchema(schema, &Resolver{backend: b})
		require.NoError(t, err)
		result := s.Exec(context.Background(), fmt.Sprintf(`{transaction(hash: "%s"){gas gasPrice effectiveGasPrice effectiveTip maxPriorityFeePerGas}}`, tx.Hash()), "", nil)
		require.Empty(t, result.Errors)
		want := fmt.Sprintf(`{"transaction":{"gas":"0x%x","gasPrice":"0x%x","effectiveGasPrice":%s,"effectiveTip":%s,"maxPriorityFeePerGas":"0xf"}}`, tc.gas, tc.price, tc.effective, tc.effective)
		require.JSONEq(t, want, string(result.Data))
	}
}
