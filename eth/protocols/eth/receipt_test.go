// Copyright 2024 The go-ethereum Authors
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

package eth

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/stretchr/testify/require"
)

// miniDeriveFields derives the necessary receipt fields to make types.DeriveSha work.
func miniDeriveFields(r *types.Receipt, txType byte) {
	r.Type = txType
	r.Bloom = types.CreateBloom(r)
}

var receiptsTestPayer = common.Address{42}
var receiptsTestLogs1 = []*types.Log{{Address: common.Address{1}, Topics: []common.Hash{{1}}}}
var receiptsTestLogs2 = []*types.Log{
	{Address: common.Address{2}, Topics: []common.Hash{{21}, {22}}, Data: []byte{2, 2, 32, 32}},
	{Address: common.Address{3}, Topics: []common.Hash{{31}, {32}}, Data: []byte{3, 3, 32, 32}},
}

var receiptsTests = []struct {
	input []types.ReceiptForStorage
	txs   []*types.Transaction
	root  common.Hash
}{
	{
		input: []types.ReceiptForStorage{{CumulativeGasUsed: 555, Status: 1, Logs: nil}},
		txs:   []*types.Transaction{types.NewTx(&types.LegacyTx{})},
	},
	{
		input: []types.ReceiptForStorage{{CumulativeGasUsed: 555, Status: 1, Logs: nil}},
		txs:   []*types.Transaction{types.NewTx(&types.DynamicFeeTx{})},
	},
	{
		input: []types.ReceiptForStorage{{CumulativeGasUsed: 555, Status: 1, Logs: nil}},
		txs:   []*types.Transaction{types.NewTx(&types.AccessListTx{})},
	},
	{
		input: []types.ReceiptForStorage{{CumulativeGasUsed: 555, Status: 1, Logs: receiptsTestLogs1}},
		txs:   []*types.Transaction{types.NewTx(&types.LegacyTx{})},
	},
	{
		input: []types.ReceiptForStorage{{CumulativeGasUsed: 555, Status: 1, Logs: receiptsTestLogs2}},
		txs:   []*types.Transaction{types.NewTx(&types.AccessListTx{})},
	},
	{
		input: []types.ReceiptForStorage{
			{CumulativeGasUsed: 111, PostState: common.HexToHash("0x1111").Bytes(), Logs: receiptsTestLogs1},
			{CumulativeGasUsed: 222, Status: 0, Logs: receiptsTestLogs2},
			{CumulativeGasUsed: 333, Status: 1, Logs: nil},
		},
		txs: []*types.Transaction{
			types.NewTx(&types.LegacyTx{}),
			types.NewTx(&types.AccessListTx{}),
			types.NewTx(&types.DynamicFeeTx{}),
		},
	},
	{
		input: []types.ReceiptForStorage{
			{CumulativeGasUsed: 21000, Status: 1, Logs: receiptsTestLogs1},
			{
				CumulativeGasUsed: 90000,
				Payer:             &receiptsTestPayer,
				FrameReceipts: []types.FrameReceipt{
					{Status: types.ReceiptStatusSuccessful, GasUsed: 30000, StateGasUsed: 100, Logs: receiptsTestLogs1},
					{Status: types.ReceiptStatusSuccessful, GasUsed: 19000, Logs: receiptsTestLogs2},
					{Status: types.ReceiptStatusFailed, GasUsed: 20000},
					{Status: 2},
				},
			},
			{CumulativeGasUsed: 111000, Status: 0, Logs: receiptsTestLogs2},
		},
		txs: []*types.Transaction{
			types.NewTx(&types.DynamicFeeTx{}),
			types.NewTx(&types.FrameTx{}),
			types.NewTx(&types.LegacyTx{}),
		},
	},
	{
		input: []types.ReceiptForStorage{
			{CumulativeGasUsed: 50000, Payer: &receiptsTestPayer, FrameReceipts: []types.FrameReceipt{}},
		},
		txs: []*types.Transaction{types.NewTx(&types.FrameTx{})},
	},
}

// receiptsLogsSize returns the expected ReceiptList.LogsSize of receipts.
func receiptsLogsSize(receipts []types.ReceiptForStorage) uint64 {
	contentSize := func(logs []*types.Log) uint64 {
		if logs == nil {
			logs = []*types.Log{}
		}
		enc, _ := rlp.EncodeToBytes(logs)
		content, _, _ := rlp.SplitList(enc)
		return uint64(len(content))
	}
	var size uint64
	for _, r := range receipts {
		if r.Type != types.FrameTxType {
			size += contentSize(r.Logs)
			continue
		}
		for _, fr := range r.FrameReceipts {
			size += contentSize(fr.Logs)
		}
	}
	return size
}

func init() {
	for i := range receiptsTests {
		// derive basic fields
		for j := range receiptsTests[i].input {
			r := (*types.Receipt)(&receiptsTests[i].input[j])
			txType := receiptsTests[i].txs[j].Type()
			miniDeriveFields(r, txType)
		}
		// compute expected root
		receipts := make(types.Receipts, len(receiptsTests[i].input))
		for j, sr := range receiptsTests[i].input {
			r := types.Receipt(sr)
			receipts[j] = &r
		}
		receiptsTests[i].root = types.DeriveSha(receipts, trie.NewStackTrie(nil))
	}
}

func TestReceiptList(t *testing.T) {
	for i, test := range receiptsTests {
		// encode receipts from types.ReceiptForStorage object.
		canonDB, _ := rlp.EncodeToBytes(test.input)

		// encode block body from types object.
		blockBody := types.Body{Transactions: test.txs}
		canonBody, _ := rlp.EncodeToBytes(blockBody)

		// convert from storage encoding to network encoding
		network, incomplete, err := blockReceiptsToNetwork(canonDB, canonBody, receiptQueryParams{})
		if err != nil {
			t.Fatalf("test[%d]: blockReceiptsToNetwork error: %v", i, err)
		}
		if incomplete {
			t.Fatalf("test[%d]: blockReceiptsToNetwork returned incomplete == true", i)
		}

		// parse as Receipts response list from network encoding
		var rl ReceiptList
		if err := rlp.DecodeBytes(network, &rl); err != nil {
			t.Fatalf("test[%d]: can't decode network receipts: %v", i, err)
		}
		rlStorageEnc, err := rl.EncodeForStorage()
		if err != nil {
			t.Fatalf("test[%d]: error from EncodeForStorage: %v", i, err)
		}
		if !bytes.Equal(rlStorageEnc, canonDB) {
			t.Fatalf("test[%d]: re-encoded receipts not equal\nhave: %x\nwant: %x", i, rlStorageEnc, canonDB)
		}
		rlNetworkEnc, _ := rlp.EncodeToBytes(&rl)
		if !bytes.Equal(rlNetworkEnc, network) {
			t.Fatalf("test[%d]: re-encoded network receipt list not equal\nhave: %x\nwant: %x", i, rlNetworkEnc, network)
		}

		if size, err := rl.LogsSize(); err != nil || size != receiptsLogsSize(test.input) {
			t.Fatalf("test[%d]: wrong log size %d: %v", i, size, err)
		}
		// compute root hash from ReceiptList and compare.
		responseHash := types.DeriveSha(rl.Derivable(), trie.NewStackTrie(nil))
		if responseHash != test.root {
			t.Fatalf("test[%d]: wrong root hash from ReceiptList\nhave: %v\nwant: %v", i, responseHash, test.root)
		}
	}
}

func TestReceiptList68(t *testing.T) {
	for i, test := range receiptsTests {
		// encode receipts from types.ReceiptForStorage object.
		canonDB, _ := rlp.EncodeToBytes(test.input)

		// encode block body from types object.
		blockBody := types.Body{Transactions: test.txs}
		canonBody, _ := rlp.EncodeToBytes(blockBody)

		// convert from storage encoding to network encoding
		network, err := blockReceiptsToNetwork68(canonDB, canonBody)
		if err != nil {
			t.Fatalf("test[%d]: blockReceiptsToNetwork68 error: %v", i, err)
		}

		// parse as Receipts response list from network encoding
		var rl ReceiptList68
		require.Error(t, rlp.DecodeBytes(network[:len(network)-1], &rl))
		if err := rlp.DecodeBytes(network, &rl); err != nil {
			t.Fatalf("test[%d]: can't decode network receipts: %v", i, err)
		}
		rlStorageEnc, err := rl.EncodeForStorage()
		if err != nil {
			t.Fatalf("test[%d]: error from EncodeForStorage: %v", i, err)
		}
		if !bytes.Equal(rlStorageEnc, canonDB) {
			t.Fatalf("test[%d]: re-encoded receipts not equal\nhave: %x\nwant: %x", i, rlStorageEnc, canonDB)
		}
		rlNetworkEnc, _ := rlp.EncodeToBytes(&rl)
		if !bytes.Equal(rlNetworkEnc, network) {
			t.Fatalf("test[%d]: re-encoded network receipt list not equal\nhave: %x\nwant: %x", i, rlNetworkEnc, network)
		}

		// compute root hash from ReceiptList68 and compare.
		responseHash := types.DeriveSha(rl.Derivable(), trie.NewStackTrie(nil))
		if responseHash != test.root {
			t.Fatalf("test[%d]: wrong root hash from ReceiptList68\nhave: %v\nwant: %v", i, responseHash, test.root)
		}
	}
}

// TestReceiptListInvalidTrailing checks that an undecodable receipt changes the
// derived root, so it can't sneak into the database via EncodeForStorage.
func TestReceiptListInvalidTrailing(t *testing.T) {
	test := receiptsTests[len(receiptsTests)-1]
	canonDB, _ := rlp.EncodeToBytes(test.input)
	canonBody, _ := rlp.EncodeToBytes(types.Body{Transactions: test.txs})
	network, _, err := blockReceiptsToNetwork(canonDB, canonBody, receiptQueryParams{})
	if err != nil {
		t.Fatal(err)
	}
	var rl ReceiptList
	if err := rlp.DecodeBytes(network, &rl); err != nil {
		t.Fatal(err)
	}
	// Append a receipt with txType > 0x7f, which fails to decode.
	bad, _ := rlp.EncodeToBytes([]any{uint64(128), uint64(1)})
	rl.items.AppendRaw(bad)

	if hash := types.DeriveSha(rl.Derivable(), trie.NewStackTrie(nil)); hash == test.root {
		t.Fatal("invalid trailing receipt did not change the derived root")
	}
}

func TestFrameReceiptDecodeMalformed(t *testing.T) {
	validFrame := []any{types.ReceiptStatusSuccessful, []uint64{30000, 100}, receiptsTestLogs1}
	tooMany := make([]any, params.FrameTxMaxFrames+1)
	for i := range tooMany {
		tooMany[i] = validFrame
	}
	tests := []struct {
		name   string
		payer  []byte
		frames []any
	}{
		{"too many frames", receiptsTestPayer[:], tooMany},
		{"short payer", receiptsTestPayer[:19], []any{validFrame}},
		{"unknown status", receiptsTestPayer[:], []any{[]any{uint64(3), []uint64{30000, 100}, receiptsTestLogs1}}},
		{"status is a list", receiptsTestPayer[:], []any{validFrame, []any{[]uint64{1}, []uint64{30000, 100}, receiptsTestLogs1}}},
		{"gas is a scalar", receiptsTestPayer[:], []any{validFrame, []any{uint64(1), uint64(30000), receiptsTestLogs1}}},
		{"gas has one item", receiptsTestPayer[:], []any{validFrame, []any{uint64(1), []uint64{30000}, receiptsTestLogs1}}},
		{"gas has 3 items", receiptsTestPayer[:], []any{validFrame, []any{uint64(1), []uint64{30000, 100, 7}, receiptsTestLogs1}}},
		{"logs is a string", receiptsTestPayer[:], []any{validFrame, []any{uint64(1), []uint64{30000, 100}, []byte{1}}}},
		{"missing logs", receiptsTestPayer[:], []any{validFrame, []any{uint64(1), []uint64{30000, 100}}}},
		{"junk after logs", receiptsTestPayer[:], []any{validFrame, []any{uint64(1), []uint64{30000, 100}, receiptsTestLogs1, uint64(9)}}},
		{"frame is a string", receiptsTestPayer[:], []any{validFrame, []byte{1}}},
	}
	for _, test := range tests {
		encoded, _ := rlp.EncodeToBytes([]any{uint64(types.FrameTxType), uint64(90000), test.payer, test.frames})
		var r Receipt
		if err := r.decode(encoded); err == nil {
			t.Errorf("%s: decode accepted malformed frame receipt", test.name)
		}
		payload, _ := rlp.EncodeToBytes([]any{uint64(90000), test.payer, test.frames})
		typed, _ := rlp.EncodeToBytes(append([]byte{types.FrameTxType}, payload...))
		if err := r.decode68(typed); err == nil {
			t.Errorf("%s: eth/68 accepted malformed frame receipt", test.name)
		}
		list, _ := rlp.EncodeToBytes([]rlp.RawValue{encoded})
		var rl ReceiptList
		if err := rlp.DecodeBytes(list, &rl); err != nil {
			t.Fatalf("%s: can't decode receipt list: %v", test.name, err)
		}
		if _, err := rl.EncodeForStorage(); err == nil {
			t.Errorf("%s: accepted malformed frame receipt for storage", test.name)
		}
		if _, err := rl.LogsSize(); err == nil {
			t.Errorf("%s: LogsSize accepted malformed frame receipt", test.name)
		}
	}
}

// TestFrameReceiptPagination splits immediately after a multi-frame receipt.
// The next request must count transactions, not individual frame results.
func TestFrameReceiptPagination(t *testing.T) {
	backend := newTestBackend(1)
	defer backend.close()
	test := receiptsTests[len(receiptsTests)-2]
	stored, err := rlp.EncodeToBytes(test.input)
	require.NoError(t, err)
	body, err := rlp.EncodeToBytes(types.Body{Transactions: test.txs})
	require.NoError(t, err)
	encoded, _, err := blockReceiptsToNetwork(stored, body, receiptQueryParams{})
	require.NoError(t, err)
	var all []rlp.RawValue
	require.NoError(t, rlp.DecodeBytes(encoded, &all))
	limit := uint64(len(all[0]) + len(all[1]))
	first, more, err := blockReceiptsToNetwork(stored, body, receiptQueryParams{sizeLimit: limit})
	require.NoError(t, err)
	require.True(t, more)
	var page ReceiptList
	require.NoError(t, rlp.DecodeBytes(first, &page))
	require.Equal(t, 2, page.items.Len())
	require.Error(t, rlp.DecodeBytes(first[:len(first)-1], new(ReceiptList)))
	require.NotEqual(t, test.root, types.DeriveSha(page.Derivable(), trie.NewStackTrie(nil)))
	for _, version := range []uint{ETH70, ETH71} {
		t.Run(fmt.Sprintf("eth/%d", version), func(t *testing.T) {
			peer, fail := newTestPeer("observer", version, backend)
			defer peer.close()
			sink := make(chan *Response, 1)
			hashes := []common.Hash{{0xaa}}
			req := requestReceipts(t, peer, hashes, sink)
			send := func(raw []byte, incomplete bool) {
				var list rlp.RawList[*ReceiptList]
				require.NoError(t, list.AppendRaw(raw))
				require.NoError(t, p2p.Send(peer.app, ReceiptsMsg, &ReceiptsPacket70{RequestId: req.id, LastBlockIncomplete: incomplete, List: list}))
			}
			send(first, true)
			msg, err := peer.app.ReadMsg()
			require.NoError(t, err)
			require.Equal(t, uint64(GetReceiptsMsg), msg.Code)
			var next GetReceiptsPacket70
			require.NoError(t, msg.Decode(&next))
			require.Equal(t, req.id, next.RequestId)
			require.Equal(t, uint64(2), next.FirstBlockReceiptIndex)
			require.Equal(t, GetReceiptsRequest(hashes), next.GetReceiptsRequest)
			last, more, err := blockReceiptsToNetwork(stored, body, receiptQueryParams{firstIndex: next.FirstBlockReceiptIndex, sizeLimit: limit})
			require.NoError(t, err)
			require.False(t, more)
			send(last, false)
			select {
			case result := <-sink:
				result.Done <- nil
				require.Equal(t, []common.Hash{test.root}, result.Meta)
				require.Equal(t, ReceiptsRLPResponse{stored}, *result.Res.(*ReceiptsRLPResponse))
				require.Zero(t, receiptBufferSize(peer.Peer))
			case err := <-fail:
				t.Fatal(err)
			case <-time.After(10 * time.Second):
				t.Fatal("receipt continuation timeout")
			}
		})
	}
}
