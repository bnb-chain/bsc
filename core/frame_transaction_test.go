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
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestFrameTransactionSettlement(t *testing.T) {
	for _, a := range []bool{false, true} {
		recipient := common.Address{0x42}
		limits := types.Limits{Execution: 50000}
		if a {
			limits.State = 183600
		}
		evm, db, tx, _ := signedFrameSequence(t, a, []types.Frame{
			{Mode: types.ModeSender, Target: &recipient, Value: uint256.NewInt(123), GasLimits: limits},
		})
		signer := types.MakeSigner(evm.ChainConfig(), evm.Context.BlockNumber, evm.Context.Time)
		msg, err := TransactionToMessage(tx, signer, evm.Context.BaseFee)
		require.NoError(t, err)
		pool := NewGasPool(60000000)
		result, err := ApplyMessage(evm, msg, pool)
		require.NoError(t, err)
		require.Equal(t, msg.From, *result.FramePayer)
		require.Len(t, result.FrameReceipts, 3)
		require.Equal(t, uint64(123), db.GetBalance(recipient).Uint64())
		require.Equal(t, uint64(1), db.GetNonce(msg.From))
		require.Equal(t, uint64(20000000-123)-3*result.UsedGas, db.GetBalance(msg.From).Uint64())
		require.Equal(t, 3*result.UsedGas, db.GetBalance(consensus.SystemAddress).Uint64())
		require.Equal(t, result.UsedGas, pool.CumulativeUsed())
		require.Equal(t, msg.From, evm.Origin)
		require.Nil(t, evm.FrameContext)
		require.Equal(t, limits.State, result.FrameReceipts[2].StateGasUsed)
		if a {
			require.Equal(t, uint64(3000), result.FrameReceipts[2].GasUsed)
			require.Equal(t, pool.CumulativeExecution(), result.GasUsage.Block.Execution)
			require.Equal(t, pool.CumulativeState(), result.GasUsage.Block.State)
		} else {
			require.Equal(t, uint64(27600), result.FrameReceipts[2].GasUsed)
			require.Nil(t, result.GasUsage)
		}
		_, err = ApplyMessage(evm, msg, pool)
		require.ErrorIs(t, err, ErrNonceTooLow)
		require.Equal(t, result.UsedGas, pool.CumulativeUsed())
	}
}

func TestFrameTransactionRejection(t *testing.T) {
	for _, a := range []bool{false, true} {
		target := common.Address{0x23}
		evm, db, _, msg := signedFrameSequence(t, a, []types.Frame{
			{Mode: types.ModeSender, Target: &target, Value: uint256.NewInt(7), GasLimits: types.Limits{Execution: 60000, State: 0}},
			{Mode: types.ModeVerify, GasLimits: types.Limits{Execution: 5000}},
		})
		// Fund the recipient so the transfer succeeds without a state budget.
		db.AddBalance(target, uint256.NewInt(1), tracing.BalanceIncreaseGenesisBalance)
		before := NewGasPool(60000000)
		pool := *before
		result, err := ApplyMessage(evm, msg, &pool)
		require.ErrorIs(t, err, ErrFrameTxInvalidExecution)
		require.Nil(t, result)
		require.Equal(t, *before, pool)
		require.Zero(t, db.GetNonce(msg.From))
		require.Equal(t, uint64(20000000), db.GetBalance(msg.From).Uint64())
		require.Equal(t, uint64(1), db.GetBalance(target).Uint64())
		require.True(t, db.GetBalance(consensus.SystemAddress).IsZero())
		require.Nil(t, evm.FrameContext)
		require.Nil(t, db.GetLogs(msg.TxHash, 0, common.Hash{}, 0))
	}
}
