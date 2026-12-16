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

package downloader

import (
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth/protocols/eth"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/ethdb/leveldb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// receiptBackend serves only receipt requests from a preloaded chain.
type receiptBackend struct {
	eth.Backend
	chain *core.BlockChain
}

func (b receiptBackend) Chain() *core.BlockChain { return b.chain }

// TestFrameReceiptSync exercises the negotiated wire format, downloader root
// check and a historical re-fetch after reopening the observer's database.
func TestFrameReceiptSync(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	defer db.Close()

	cfg := *params.ParliaTestChainConfig
	cfg.HaberTime, cfg.HaberFixTime, cfg.BohrTime, cfg.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.PragueTime, cfg.LorentzTime, cfg.MaxwellTime, cfg.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.OsakaTime, cfg.MendelTime, cfg.PasteurTime = new(uint64), new(uint64), new(uint64)
	p, a := uint64(1), uint64(20)
	cfg.JennerTime, cfg.PtolemyIITime, cfg.AmsterdamTime = &p, &p, &a
	cfg.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	to := common.Address{1}
	spec := &core.Genesis{Config: &cfg, GasLimit: 30000000, Alloc: types.GenesisAlloc{
		testAddress: {Balance: big.NewInt(1000000000000000000)},
		to:          {Code: common.FromHex("0x5f5fa0"), Balance: common.Big1}, // LOG0
	}}
	engine := ethash.NewFullFaker()
	source, err := core.NewBlockChain(db, spec, engine, nil)
	require.NoError(t, err)
	defer source.Stop()

	signer := types.LatestSigner(&cfg)
	proof := make([]byte, 129)
	copy(proof[12:32], testAddress[:])
	payload := &types.FrameTx{
		ChainID: uint256.MustFromBig(cfg.ChainID), Sender: testAddress, Nonce: 1,
		Fees: types.Fees{MaxFee: uint256.NewInt(1000000), MaxPriorityFeePerGas: uint256.NewInt(1)},
		Frames: []types.Frame{
			{Mode: types.ModeProof, Target: &params.Secp256k1VerifierAddress, GasLimits: types.Limits{Execution: 4000}, Value: new(uint256.Int), Data: proof},
			{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 100}, Value: new(uint256.Int)},
			{Mode: types.ModeSender, Target: &to, GasLimits: types.Limits{Execution: 10000}, Value: new(uint256.Int)},
			{Mode: types.ModeSender, Target: &to, GasLimits: types.Limits{Execution: 10000}, Value: new(uint256.Int)},
		},
	}
	h := signer.Hash(types.NewTx(payload))
	sig, err := crypto.Sign(h[:], testKey)
	require.NoError(t, err)
	proof[64] = sig[64]
	copy(proof[65:], sig[:64])
	_, blocks, _ := core.GenerateChainWithGenesis(spec, engine, 1, func(_ int, g *core.BlockGen) {
		g.AddTx(types.MustSignNewTx(testKey, signer, &types.DynamicFeeTx{ChainID: cfg.ChainID, To: &testAddress, Gas: 60000, GasTipCap: common.Big1, GasFeeCap: common.Big1}))
		g.AddTx(types.NewTx(payload))
		g.AddTx(types.MustSignNewTx(testKey, signer, &types.LegacyTx{Nonce: 2, To: &testAddress, Gas: 60000, GasPrice: common.Big1}))
	})
	_, err = source.InsertChain(blocks)
	require.NoError(t, err)
	block := blocks[0]
	hash, num := block.Hash(), block.NumberU64()
	receipts := source.GetReceiptsByHash(hash)
	require.Len(t, receipts, 3)
	require.Equal(t, types.ReceiptStatusSuccessful, receipts[1].Status)
	require.Len(t, receipts[1].Logs, 2)
	for _, version := range []uint{eth.ETH68, eth.ETH70, eth.ETH71} {
		t.Run(fmt.Sprintf("eth/%d", version), func(t *testing.T) {
			require.Contains(t, eth.ProtocolVersions, version)
			a, b := p2p.MsgPipe()
			defer a.Close()
			client := eth.NewPeer(version, p2p.NewPeer(enode.ID{1}, "observer", nil), a, nil, nil, &cfg)
			defer client.Close()
			server := eth.NewPeer(version, p2p.NewPeer(enode.ID{2}, "source", nil), b, nil, nil, &cfg)
			defer server.Close()
			status := eth.BlockRangeUpdatePacket{LatestBlock: num, LatestBlockHash: hash}
			errs := make(chan error, 2)
			for _, p := range []*eth.Peer{client, server} {
				go func() { errs <- p.Handshake(1, source, status, source.GetTd(hash, num), nil) }()
			}
			for range 2 {
				require.NoError(t, <-errs)
			}
			for _, p := range []*eth.Peer{client, server} {
				go func() { errs <- eth.Handle(receiptBackend{chain: source}, p) }()
			}
			peer := newPeerConnection(client.ID(), version, client, log.New())
			dir := t.TempDir()
			open := func() ethdb.Database {
				store, err := leveldb.New(dir, 16, 16, "", false)
				require.NoError(t, err)
				return rawdb.NewDatabase(store)
			}
			observer := open()
			defer func() { observer.Close() }()
			rawdb.WriteBlock(observer, block)
			for _, restart := range []bool{false, true} {
				if restart {
					require.NoError(t, observer.Close())
					observer = open()
					require.NotEmpty(t, rawdb.ReadReceiptsRLP(observer, hash, num))
					rawdb.DeleteReceipts(observer, hash, num)
				}
				q := &receiptQueue{queue: newQueue(2, 2)}
				q.queue.Prepare(num, SnapSync)
				require.Equal(t, 1, q.queue.Schedule([]*types.Header{block.Header()}, []common.Hash{hash}, num))
				// The same peer first serves a correctly encoded receipt with
				// the wrong payer. Reject it and leave the task available.
				for _, bad := range []bool{true, false} {
					if bad {
						changed := *receipts[1]
						changed.Payer = &to
						rawdb.WriteReceipts(db, hash, num, types.Receipts{receipts[0], &changed, receipts[2]})
					} else {
						rawdb.WriteReceipts(db, hash, num, receipts)
					}
					task, _, _ := q.reserve(peer, 1)
					require.NotNil(t, task)
					sink := make(chan *eth.Response, 1)
					_, err := q.request(peer, task, sink)
					require.NoError(t, err)
					select {
					case response := <-sink:
						n, err := q.deliver(peer, response)
						response.Done <- nil
						if bad {
							require.ErrorIs(t, err, errInvalidReceipt)
							require.Zero(t, n)
							require.Equal(t, 1, q.pending())
							require.Nil(t, rawdb.ReadReceiptsRLP(observer, hash, num))
							continue
						}
						require.NoError(t, err)
						require.Equal(t, 1, n)
					case err := <-errs:
						t.Fatal(err)
					case <-time.After(10 * time.Second):
						t.Fatal("receipt response timeout")
					}
				}
				slot, stale, err := q.queue.resultCache.GetDeliverySlot(num)
				require.NoError(t, err)
				require.False(t, stale)
				require.True(t, slot.Done(receiptType))
				rawdb.WriteRawReceipts(observer, hash, num, slot.Receipts)
				read := rawdb.ReadReceipts(observer, hash, num, block.Time(), &cfg)
				require.Len(t, read, len(receipts))
				require.Equal(t, block.ReceiptHash(), types.DeriveSha(read, trie.NewStackTrie(nil)))
				require.Equal(t, block.Bloom(), types.MergeBloom(read))
				require.Equal(t, &testAddress, read[1].Payer)
				require.Len(t, read[1].FrameReceipts, 4)
				for i, frame := range read[1].FrameReceipts {
					want := receipts[1].FrameReceipts[i]
					require.Equal(t, want.Status, frame.Status)
					require.Equal(t, want.GasUsed, frame.GasUsed)
					require.Equal(t, want.StateGasUsed, frame.StateGasUsed)
				}
				require.Len(t, read[1].Logs, 2)
				for i, lg := range read[1].Logs {
					require.Same(t, lg, read[1].FrameReceipts[i+2].Logs[0])
					require.Equal(t, uint(i), lg.Index)
					require.Equal(t, block.Transactions()[1].Hash(), lg.TxHash)
				}
			}
		})
	}
}
