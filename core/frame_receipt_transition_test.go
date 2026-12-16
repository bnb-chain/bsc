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
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/stretchr/testify/require"
)

func TestFrameTransitionReceipt(t *testing.T) {
	for _, a := range []bool{false, true} {
		logAddr, revert := common.Address{0x41}, common.Address{0x42}
		evm, db, tx, msg := signedFrameSequence(t, a, []types.Frame{
			{Mode: types.ModeDefault, Target: &logAddr, GasLimits: types.Limits{Execution: 10000}},
			{Mode: types.ModeSender, Target: &revert, GasLimits: types.Limits{Execution: 10000}},
		})
		db.SetCode(logAddr, []byte{byte(vm.PUSH0), byte(vm.PUSH0), byte(vm.LOG0)}, tracing.CodeChangeUnspecified)
		db.SetCode(revert, []byte{byte(vm.PUSH0), byte(vm.PUSH0), byte(vm.REVERT)}, tracing.CodeChangeUnspecified)
		blockHash := common.Hash{1}
		pool := NewGasPool(60000000)
		receipt, _, err := ApplyTransactionWithEVM(context.Background(), msg, pool, db, evm.Context.BlockNumber, blockHash, evm.Context.Time, tx, evm)
		require.NoError(t, err)
		require.Equal(t, tx.Hash(), receipt.TxHash)
		require.Equal(t, types.FrameTxType, int(receipt.Type))
		require.Equal(t, msg.From, *receipt.Payer)
		require.Equal(t, types.ReceiptStatusFailed, receipt.Status)
		require.Equal(t, pool.CumulativeUsed(), receipt.CumulativeGasUsed)
		require.Zero(t, receipt.ContractAddress)
		require.Len(t, receipt.FrameReceipts, 4)
		require.Len(t, receipt.Logs, 1)
		require.Equal(t, receipt.Logs, receipt.FrameReceipts[2].Logs)
		require.Equal(t, blockHash, receipt.Logs[0].BlockHash)
		require.Equal(t, logAddr, receipt.Logs[0].Address)
		require.Equal(t, types.CreateBloom(receipt), receipt.Bloom)
		require.NotZero(t, receipt.Bloom)
		require.Equal(t, uint64(3), receipt.EffectiveGasPrice.Uint64())
		data, err := receipt.MarshalBinary()
		require.NoError(t, err)
		var round types.Receipt
		require.NoError(t, round.UnmarshalBinary(data))
		require.Equal(t, receipt.Status, round.Status)
		require.Equal(t, receipt.Payer, round.Payer)
		require.Equal(t, receipt.Bloom, round.Bloom)
		require.Len(t, round.FrameReceipts[2].Logs, 1)
	}
}
