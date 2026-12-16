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

package rawdb_test

import (
	"math/big"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/ethdb/leveldb"
	"github.com/ethereum/go-ethereum/internal/era/execdb"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// TestFrameReceiptHistory exercises the same mixed block through the indexed
// lookup, raw single-receipt, log-only, and slim archive read paths.
func TestFrameReceiptHistory(t *testing.T) {
	cfg := *params.MergedTestChainConfig
	cfg.Parlia, cfg.Ethash = new(params.ParliaConfig), nil
	amsterdam := uint64(20)
	cfg.PtolemyIITime, cfg.AmsterdamTime = new(uint64), &amsterdam
	to, payer := common.Address{1}, common.Address{2}
	tx := types.NewTx(&types.FrameTx{
		ChainID: uint256.NewInt(1), Sender: common.Address{3},
		Fees: types.Fees{MaxFee: uint256.NewInt(250000), MaxPriorityFeePerGas: uint256.NewInt(25)},
		Frames: []types.Frame{
			{Mode: types.ModeVerify, Flags: types.ApproveExecution, GasLimits: types.Limits{Execution: 5000}, Value: new(uint256.Int)},
			{Mode: types.ModeVerify, Flags: types.ApprovePayment, Target: &payer, GasLimits: types.Limits{Execution: 5000}, Value: new(uint256.Int)},
			{Mode: types.ModeSender, Target: &to, GasLimits: types.Limits{Execution: 5000}, Value: new(uint256.Int)},
			{Mode: types.ModeSender, Target: &to, GasLimits: types.Limits{Execution: 5000}, Value: new(uint256.Int)},
		},
	})
	txs := types.Transactions{
		types.NewTx(&types.LegacyTx{To: &to, Nonce: 1}),
		types.NewTx(&types.SetCodeTx{To: to, Nonce: 2}),
		tx,
		types.NewTx(&types.LegacyTx{To: &to, Nonce: 3}),
	}
	logs := []*types.Log{{Address: to, Topics: []common.Hash{{1}}}, {Address: to, Topics: []common.Hash{{2}}}}
	receipts := types.Receipts{
		{Status: 1, CumulativeGasUsed: 21000, Logs: []*types.Log{{Address: to}}},
		{Type: types.SetCodeTxType, Status: 1, CumulativeGasUsed: 71000},
		{Type: types.FrameTxType, Status: 1, CumulativeGasUsed: 103000, Payer: &payer, Logs: logs, FrameReceipts: []types.FrameReceipt{
			{Status: 1, GasUsed: 100}, {Status: 1, GasUsed: 200},
			{Status: 1, GasUsed: 300, Logs: logs[:1]}, {Status: 1, GasUsed: 400, Logs: logs[1:]},
		}},
		{Status: 1, CumulativeGasUsed: 124000, Logs: []*types.Log{{Address: to}}},
	}
	for _, r := range receipts {
		r.Bloom = types.CreateBloom(r)
	}
	header := &types.Header{Number: big.NewInt(10), Time: 10, Difficulty: new(big.Int), BaseFee: big.NewInt(1)}
	block := types.NewBlock(header, &types.Body{Transactions: txs}, receipts, trie.NewStackTrie(nil))
	hash, num := block.Hash(), block.NumberU64()
	dir := t.TempDir()
	open := func() ethdb.Database {
		store, err := leveldb.New(dir, 16, 16, "", false)
		require.NoError(t, err)
		return rawdb.NewDatabase(store)
	}
	db := open()
	rawdb.WriteBlock(db, block)
	rawdb.WriteCanonicalHash(db, hash, num)
	rawdb.WriteReceipts(db, hash, num, receipts)
	rawdb.WriteTxLookupEntriesByBlock(db, block)
	require.NoError(t, db.Close())
	db = open()
	defer db.Close()

	// Even a stale index entry must not make the signing hash or the
	// envelope's digest resolve to the transaction.
	encoded, err := tx.MarshalBinary()
	require.NoError(t, err)
	signer := types.MakeSigner(&cfg, header.Number, header.Time)
	for _, wrong := range []common.Hash{signer.Hash(tx), crypto.Keccak256Hash(encoded)} {
		require.NotEqual(t, tx.Hash(), wrong)
		rawdb.WriteTxLookupEntries(db, num, []common.Hash{wrong})
		got, _, _, _ := rawdb.ReadCanonicalTransaction(db, wrong)
		require.Nil(t, got)
		rawdb.DeleteTxLookupEntry(db, wrong)
	}

	for _, reindex := range []bool{false, true} {
		if reindex {
			rawdb.UnindexTransactions(db, num, num+1, nil, false)
			require.Nil(t, rawdb.ReadTxLookupEntry(db, tx.Hash()))
			rawdb.IndexTransactions(db, num, num+1, nil, false)
		}
		got, blockHash, number, index := rawdb.ReadCanonicalTransaction(db, tx.Hash())
		require.NotNil(t, got)
		require.Equal(t, hash, blockHash)
		require.Equal(t, num, number)
		require.Equal(t, uint64(2), index)
		require.Equal(t, tx.Hash(), got.Hash())
		r, _, _, idx := rawdb.ReadCanonicalReceipt(db, tx.Hash(), &cfg)
		require.NotNil(t, r)
		require.Equal(t, index, idx)
		require.Equal(t, &payer, r.Payer)
		require.Equal(t, uint64(32000), r.GasUsed)
		require.Equal(t, big.NewInt(5), r.EffectiveGasPrice) // floor(250000 / 42900) under P
		require.Zero(t, r.ContractAddress)
		require.Len(t, r.Logs, 2)
		for i, log := range r.Logs {
			require.Same(t, log, r.FrameReceipts[i+2].Logs[0])
			require.Equal(t, uint(i+1), log.Index)
			require.Equal(t, uint(2), log.TxIndex)
			require.Equal(t, tx.Hash(), log.TxHash)
		}
	}
	tail, ctx, err := rawdb.ReadCanonicalRawReceipt(db, hash, num, 3)
	require.NoError(t, err)
	require.Equal(t, receipts[3].CumulativeGasUsed, tail.CumulativeGasUsed)
	require.Equal(t, rawdb.RawReceiptContext{GasUsed: 21000, LogIndex: 3}, ctx)
	perTx := rawdb.ReadLogs(db, hash, num)
	require.Len(t, perTx, 4)
	require.Len(t, perTx[2], 2)
	require.Equal(t, logs[1].Topics, perTx[2][1].Topics)
	read := rawdb.ReadReceipts(db, hash, num, header.Time, &cfg)
	require.Equal(t, block.ReceiptHash(), types.DeriveSha(read, trie.NewStackTrie(nil)))
	require.Equal(t, block.Bloom(), types.MergeBloom(read))

	file, err := os.CreateTemp(t.TempDir(), "frame.ere")
	require.NoError(t, err)
	builder := execdb.NewBuilder(file)
	require.NoError(t, builder.Add(block, read, nil))
	_, err = builder.Finalize()
	require.NoError(t, err)
	require.NoError(t, file.Close())
	archive, err := execdb.Open(file.Name())
	require.NoError(t, err)
	defer archive.Close()
	iter, err := execdb.NewIterator(archive)
	require.NoError(t, err)
	require.True(t, iter.Next())
	restored, slim, err := iter.BlockAndReceipts()
	require.NoError(t, err)
	require.Equal(t, hash, restored.Hash())
	require.Equal(t, block.TxHash(), types.DeriveSha(restored.Transactions(), trie.NewStackTrie(nil)))
	require.Equal(t, tx.Hash(), restored.Transactions()[2].Hash())
	require.Equal(t, &payer, slim[2].Payer)
	require.Equal(t, block.ReceiptHash(), types.DeriveSha(slim, trie.NewStackTrie(nil)))
	require.Equal(t, block.Bloom(), types.MergeBloom(slim))
}
