// Copyright 2015 The go-ethereum Authors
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
	"crypto/ecdsa"
	"maps"
	"math/big"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/consensus/misc/eip4844"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/paymentlane"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts/jenner"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/blobpool"
	"github.com/ethereum/go-ethereum/core/txpool/framepool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/crypto/kzg4844"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/ethereum/go-ethereum/eth/protocols/eth"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

var (
	// testKey is a private key to use for funding a tester account.
	testKey, _ = crypto.HexToECDSA("b71c71a67e1177ad4e901695e1b4b9ee17ae16c6668d313eac2f96dbcda3f291")

	// testAddr is the Ethereum address of the tester account.
	testAddr = crypto.PubkeyToAddress(testKey.PublicKey)
)

func TestBlockRangeBroadcastIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &handler{peers: &peerSet{peers: make(map[string]*ethPeer)}}
		addPeer := func(name string) *p2p.MsgPipeRW {
			local, remote := p2p.MsgPipe()
			peer := eth.NewPeer(eth.ETH70, p2p.NewPeer(enode.ID{}, name, nil), local, nil, nil, nil)
			h.peers.peers[name] = &ethPeer{Peer: peer}
			t.Cleanup(peer.Close)
			t.Cleanup(func() { remote.Close() })
			return remote
		}
		slow := addPeer("slow")
		fast := addPeer("fast")
		var state blockRangeState
		announce := func(height uint64) {
			t.Helper()
			update := eth.BlockRangeUpdatePacket{LatestBlock: height, LatestBlockHash: common.Hash{byte(height)}}
			state.next.Store(&update)
			if !state.shouldSend() {
				t.Fatalf("expected an announcement at %d", height)
			}
			done := make(chan struct{})
			go func() {
				h.broadcastBlockRange(&state)
				close(done)
			}()
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Fatal("broadcast waited for peer I/O")
			}
			if err := p2p.ExpectMsg(fast, eth.BlockRangeUpdateMsg, update); err != nil {
				t.Fatal(err)
			}
		}
		// Leave the first write pending while the chain advances and then rewinds.
		announce(32)
		announce(64)
		announce(96)
		announce(80)
		for _, height := range []uint64{32, 80} {
			want := eth.BlockRangeUpdatePacket{LatestBlock: height, LatestBlockHash: common.Hash{byte(height)}}
			if err := p2p.ExpectMsg(slow, eth.BlockRangeUpdateMsg, want); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// testTxPool is a mock transaction pool that blindly accepts all transactions.
// Its goal is to get around setting up a valid statedb for the balance and nonce
// checks.
type testTxPool struct {
	txPool   map[common.Hash]*types.Transaction // Hash map of collected transactions
	cellPool map[common.Hash][]kzg4844.Cell

	custody map[common.Hash]types.CustodyBitmap

	txFeed event.Feed   // Notification feed to allow waiting for inclusion
	lock   sync.RWMutex // Protects the transaction pool
}

// newTestTxPool creates a mock transaction pool.
func newTestTxPool() *testTxPool {
	return &testTxPool{
		txPool:   make(map[common.Hash]*types.Transaction),
		cellPool: make(map[common.Hash][]kzg4844.Cell),
		custody:  make(map[common.Hash]types.CustodyBitmap),
	}
}

// Has returns an indicator whether txpool has a transaction
// cached with the given hash.
func (p *testTxPool) Has(hash common.Hash) bool {
	p.lock.Lock()
	defer p.lock.Unlock()

	return p.txPool[hash] != nil
}

// Has returns an indicator whether txpool has a transaction
// cached with the given hash.
func (p *testTxPool) HasPayload(hash common.Hash) bool {
	p.lock.Lock()
	defer p.lock.Unlock()

	return p.cellPool[hash] != nil
}

// Get retrieves the transaction from local txpool with given
// tx hash.
func (p *testTxPool) Get(hash common.Hash) *types.Transaction {
	p.lock.Lock()
	defer p.lock.Unlock()
	return p.txPool[hash]
}

// Get retrieves the transaction from local txpool with given
// tx hash.
func (p *testTxPool) GetRLP(hash common.Hash, _ uint) []byte {
	p.lock.Lock()
	defer p.lock.Unlock()

	tx := p.txPool[hash]
	if tx != nil {
		blob, _ := rlp.EncodeToBytes(tx)
		return blob
	}
	return nil
}

// GetMetadata returns the transaction type and transaction size with the given
// hash.
func (p *testTxPool) GetMetadata(hash common.Hash) *txpool.TxMetadata {
	p.lock.Lock()
	defer p.lock.Unlock()

	tx := p.txPool[hash]
	if tx != nil {
		return &txpool.TxMetadata{
			Type: tx.Type(),
			Size: tx.Size(),
		}
	}
	return nil
}

// Add appends a batch of transactions to the pool, and notifies any
// listeners if the addition channel is non nil
func (p *testTxPool) Add(txs []*types.Transaction, sync bool) []error {
	p.lock.Lock()
	defer p.lock.Unlock()

	for _, tx := range txs {
		p.txPool[tx.Hash()] = tx
	}
	p.txFeed.Send(core.NewTxsEvent{Txs: txs})
	return make([]error, len(txs))
}

// Pending returns all the transactions known to the pool
func (p *testTxPool) Pending(filter txpool.PendingFilter) (map[common.Address][]*txpool.LazyTransaction, int) {
	p.lock.RLock()
	defer p.lock.RUnlock()

	var count int
	batches := make(map[common.Address][]*types.Transaction)
	for _, tx := range p.txPool {
		from, _ := types.Sender(types.HomesteadSigner{}, tx)
		batches[from] = append(batches[from], tx)
	}
	for _, batch := range batches {
		sort.Sort(types.TxByNonce(batch))
	}
	pending := make(map[common.Address][]*txpool.LazyTransaction)
	for addr, batch := range batches {
		for _, tx := range batch {
			pending[addr] = append(pending[addr], &txpool.LazyTransaction{
				Hash:      tx.Hash(),
				Tx:        tx,
				Time:      tx.Time(),
				GasFeeCap: uint256.MustFromBig(tx.GasFeeCap()),
				GasTipCap: uint256.MustFromBig(tx.GasTipCap()),
				Gas:       tx.Gas(),
				BlobGas:   tx.BlobGas(),
			})
			count++
		}
	}
	return pending, count
}

// SubscribeTransactions should return an event subscription of NewTxsEvent and
// send events to the given channel.
func (p *testTxPool) SubscribeTransactions(ch chan<- core.NewTxsEvent, reorgs bool) event.Subscription {
	return p.txFeed.Subscribe(ch)
}
func (p *testTxPool) GetBlobHashes(hash common.Hash) []common.Hash {
	p.lock.RLock()
	defer p.lock.RUnlock()

	tx, exists := p.txPool[hash]
	if !exists {
		return nil
	}
	return tx.BlobHashes()
}

func (p *testTxPool) GetBlobCells(vhashes []common.Hash, mask types.CustodyBitmap) ([][]*kzg4844.Cell, [][]*kzg4844.Proof, error) {
	p.lock.RLock()
	defer p.lock.RUnlock()

	requestedIndices := mask.Indices()
	cells := make([][]*kzg4844.Cell, len(vhashes))
	proofs := make([][]*kzg4844.Proof, len(vhashes))

	for i, vhash := range vhashes {
		// Find the tx containing this versioned hash
		var foundTx *types.Transaction
		var blobIdx int
		for _, tx := range p.txPool {
			for j, bh := range tx.BlobHashes() {
				if bh == vhash {
					foundTx = tx
					blobIdx = j
					break
				}
			}
			if foundTx != nil {
				break
			}
		}
		if foundTx == nil {
			continue
		}
		txCells, ok := p.cellPool[foundTx.Hash()]
		if !ok {
			continue
		}
		_ = blobIdx // cells in the mock are stored flat by cell index
		blobCells := make([]*kzg4844.Cell, len(requestedIndices))
		for j, idx := range requestedIndices {
			if int(idx) < len(txCells) {
				cell := txCells[idx]
				blobCells[j] = &cell
			}
		}
		cells[i] = blobCells
	}
	return cells, proofs, nil
}

func (p *testTxPool) GetCustody(hash common.Hash) *types.CustodyBitmap {
	p.lock.RLock()
	defer p.lock.RUnlock()
	mask, ok := p.custody[hash]
	if !ok {
		return nil
	}
	return &mask
}

// AddCells adds cells for a specific transaction hash (for testing)
func (p *testTxPool) AddCells(hash common.Hash, cells []kzg4844.Cell, mask types.CustodyBitmap) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.cellPool[hash] = cells
	p.custody[hash] = mask
}

func (p *testTxPool) AddPooledTx(pooledTx *blobpool.BlobTxForPool) error {
	p.lock.Lock()
	defer p.lock.Unlock()
	hash := pooledTx.Tx.Hash()
	p.cellPool[hash] = pooledTx.CellSidecar.Cells
	p.txPool[hash] = pooledTx.Tx
	return nil
}

// FilterType should check whether the pool supports the given type of transactions.
func (p *testTxPool) FilterType(kind byte) bool {
	switch kind {
	case types.LegacyTxType, types.AccessListTxType, types.DynamicFeeTxType, types.BlobTxType, types.SetCodeTxType:
		return true
	}
	return false
}

func (p *testTxPool) ValidateTxBasics(_ *types.Transaction) error {
	return nil
}

// testHandler is a live implementation of the Ethereum protocol handler, just
// preinitialized with some sane testing defaults and the transaction pool mocked
// out.
type testHandler struct {
	db       ethdb.Database
	chain    *core.BlockChain
	txpool   *testTxPool
	blobpool *testTxPool
	votepool *testVotePool
	handler  *handler
}

// newTestHandler creates a new handler for testing purposes with no blocks.
func newTestHandler(mode ethconfig.SyncMode) *testHandler {
	return newTestHandlerWithBlocks(0, mode)
}

// newTestHandlerWithBlocks creates a new handler for testing purposes, with a
// given number of initial blocks.
func newTestHandlerWithBlocks(blocks int, mode ethconfig.SyncMode) *testHandler {
	// Create a database pre-initialize with a genesis block
	db := rawdb.NewMemoryDatabase()
	gspec := &core.Genesis{
		Config: params.TestChainConfig,
		Alloc:  types.GenesisAlloc{testAddr: {Balance: big.NewInt(1000000)}},
	}
	chain, _ := core.NewBlockChain(db, gspec, ethash.NewFaker(), nil)

	_, bs, _ := core.GenerateChainWithGenesis(gspec, ethash.NewFaker(), blocks, nil)
	if _, err := chain.InsertChain(bs); err != nil {
		panic(err)
	}
	txpool := newTestTxPool()
	votepool := newTestVotePool()

	handler, _ := newHandler(&handlerConfig{
		Database:   db,
		Chain:      chain,
		TxPool:     txpool,
		BlobPool:   txpool,
		VotePool:   votepool,
		Network:    1,
		Sync:       mode,
		BloomCache: 1,
	})
	if mode == ethconfig.SnapSync && blocks == 0 {
		handler.snapSync.Store(true)
	}
	handler.Start(1000, 3)

	return &testHandler{
		db:       db,
		chain:    chain,
		txpool:   txpool,
		blobpool: txpool,
		votepool: votepool,
		handler:  handler,
	}
}

type mockParlia struct {
	consensus.Engine
}

func (c *mockParlia) Author(header *types.Header) (common.Address, error) {
	return header.Coinbase, nil
}

func (c *mockParlia) VerifyUncles(chain consensus.ChainReader, block *types.Block) error {
	return nil
}

func (c *mockParlia) VerifyRequests(header *types.Header, Requests [][]byte) error {
	return nil
}

func (c *mockParlia) VerifyHeader(chain consensus.ChainHeaderReader, header *types.Header) error {
	return nil
}

func (c *mockParlia) VerifyHeaders(chain consensus.ChainHeaderReader, headers []*types.Header) (chan<- struct{}, <-chan error) {
	abort := make(chan<- struct{})
	results := make(chan error, len(headers))
	for i := 0; i < len(headers); i++ {
		results <- nil
	}
	return abort, results
}

func (c *mockParlia) Finalize(chain consensus.ChainHeaderReader, header *types.Header, state vm.StateDB, _ *types.Body,
	_ *[]*types.Receipt, _ *[]*types.Transaction, _ *uint64, tracer *tracing.Hooks) (err error) {
	return
}

func (c *mockParlia) FinalizeAndAssemble(chain consensus.ChainHeaderReader, header *types.Header, state *state.StateDB, body *types.Body, receipts []*types.Receipt, tracer *tracing.Hooks, _ ...*bal.ConstructionBlockAccessList) (*types.Block, []*types.Receipt, error) {
	// Finalize block
	c.Finalize(chain, header, state, body, nil, nil, nil, tracer)

	// Assign the final state root to header.
	header.Root = state.IntermediateRoot(chain.Config().Rules(header.Number, header.Difficulty.Sign() == 0, header.Time))

	// Header seems complete, assemble into a block and return
	return types.NewBlock(header, body, receipts, trie.NewStackTrie(nil)), receipts, nil
}

func (c *mockParlia) CalcDifficulty(chain consensus.ChainHeaderReader, time uint64, parent *types.Header) *big.Int {
	return big.NewInt(1)
}

func newTestParliaHandlerAfterCancun(t *testing.T, config *params.ChainConfig, mode ethconfig.SyncMode, preCancunBlks, postCancunBlks uint64) *testHandler {
	// Have N headers in the freezer
	frdir := t.TempDir()
	db, err := rawdb.NewDatabaseWithFreezer(rawdb.NewMemoryDatabase(), frdir, "", false)
	if err != nil {
		t.Fatalf("failed to create database with ancient backend")
	}
	gspec := &core.Genesis{
		Config: config,
		Alloc:  types.GenesisAlloc{testAddr: {Balance: new(big.Int).SetUint64(10 * params.Ether)}},
	}
	engine := &mockParlia{}
	cfg := core.DefaultConfig()
	cfg.StateScheme = rawdb.PathScheme
	chain, _ := core.NewBlockChain(db, gspec, engine, cfg)
	signer := types.LatestSigner(config)

	_, bs, _ := core.GenerateChainWithGenesis(gspec, engine, int(preCancunBlks+postCancunBlks), func(i int, gen *core.BlockGen) {
		if !config.IsCancun(gen.Number(), gen.Timestamp()) {
			tx, _ := makeMockTx(config, signer, testKey, gen.TxNonce(testAddr), gen.BaseFee().Uint64(), 0, false)
			gen.AddTxWithChain(chain, tx)
			return
		}
		tx, sidecar := makeMockTx(config, signer, testKey, gen.TxNonce(testAddr), gen.BaseFee().Uint64(), eip4844.CalcBlobFee(config, gen.HeadBlock()).Uint64(), true)
		gen.AddTxWithChain(chain, tx)
		gen.AddBlobSidecar(&types.BlobSidecar{
			BlobTxSidecar: *sidecar,
			TxIndex:       0,
			TxHash:        tx.Hash(),
		})
	})
	if _, err := chain.InsertChain(bs); err != nil {
		panic(err)
	}
	txpool := newTestTxPool()
	votepool := newTestVotePool()

	handler, _ := newHandler(&handlerConfig{
		Database:   db,
		Chain:      chain,
		TxPool:     txpool,
		BlobPool:   txpool,
		VotePool:   votepool,
		Network:    1,
		Sync:       mode,
		BloomCache: 1,
	})
	if mode == ethconfig.SnapSync && preCancunBlks+postCancunBlks == 0 {
		handler.snapSync.Store(true)
	}
	handler.Start(1000, 3)

	return &testHandler{
		db:       db,
		chain:    chain,
		txpool:   txpool,
		blobpool: txpool,
		votepool: votepool,
		handler:  handler,
	}
}

// close tears down the handler and all its internal constructs.
func (b *testHandler) close() {
	b.handler.Stop()
	b.chain.Stop()
}

// testVotePool is a mock vote pool that simply collects and stores votes.
// Its purpose is to simulate vote collection behavior without implementing
// complex validation and consensus rules.
type testVotePool struct {
	pool map[common.Hash]*types.VoteEnvelope // Hash map of collected votes

	voteFeed event.Feed   // Notification feed to allow waiting for inclusion
	lock     sync.RWMutex // Protects the vote pool
}

// newTestVotePool creates a mock vote pool.
func newTestVotePool() *testVotePool {
	return &testVotePool{
		pool: make(map[common.Hash]*types.VoteEnvelope),
	}
}

func (t *testVotePool) PutVote(vote *types.VoteEnvelope) {
	t.lock.Lock()
	defer t.lock.Unlock()

	t.pool[vote.Hash()] = vote
	t.voteFeed.Send(core.NewVoteEvent{Vote: vote})
}

func (t *testVotePool) FetchVotesByBlockHash(targetBlockHash common.Hash, sourceBlockNum uint64) []*types.VoteEnvelope {
	panic("implement me")
}

func (t *testVotePool) GetVotes() []*types.VoteEnvelope {
	t.lock.RLock()
	defer t.lock.RUnlock()

	votes := make([]*types.VoteEnvelope, 0, len(t.pool))
	for _, vote := range t.pool {
		votes = append(votes, vote)
	}
	return votes
}

func (t *testVotePool) SubscribeNewVoteEvent(ch chan<- core.NewVoteEvent) event.Subscription {
	return t.voteFeed.Subscribe(ch)
}

var (
	emptyBlob          = kzg4844.Blob{}
	emptyBlobCommit, _ = kzg4844.BlobToCommitment(&emptyBlob)
	emptyBlobProof, _  = kzg4844.ComputeBlobProof(&emptyBlob, emptyBlobCommit)
)

func makeMockTx(config *params.ChainConfig, signer types.Signer, key *ecdsa.PrivateKey, nonce uint64, baseFee uint64, blobBaseFee uint64, isBlobTx bool) (*types.Transaction, *types.BlobTxSidecar) {
	if !isBlobTx {
		raw := &types.DynamicFeeTx{
			ChainID:   config.ChainID,
			Nonce:     nonce,
			GasTipCap: big.NewInt(10),
			GasFeeCap: new(big.Int).SetUint64(baseFee + 10),
			Gas:       params.TxGas,
			To:        &common.Address{0x00},
			Value:     big.NewInt(0),
		}
		tx, _ := types.SignTx(types.NewTx(raw), signer, key)
		return tx, nil
	}
	sidecar := &types.BlobTxSidecar{
		Blobs:       []kzg4844.Blob{emptyBlob, emptyBlob},
		Commitments: []kzg4844.Commitment{emptyBlobCommit, emptyBlobCommit},
		Proofs:      []kzg4844.Proof{emptyBlobProof, emptyBlobProof},
	}
	raw := &types.BlobTx{
		ChainID:    uint256.MustFromBig(config.ChainID),
		Nonce:      nonce,
		GasTipCap:  uint256.NewInt(10),
		GasFeeCap:  uint256.NewInt(baseFee + 10),
		Gas:        params.TxGas,
		To:         common.Address{0x00},
		Value:      uint256.NewInt(0),
		BlobFeeCap: uint256.NewInt(blobBaseFee),
		BlobHashes: sidecar.BlobHashes(),
	}
	tx, _ := types.SignTx(types.NewTx(raw), signer, key)
	return tx, sidecar
}

func TestBroadcastChoice(t *testing.T) {
	self := enode.HexID("1111111111111111111111111111111111111111111111111111111111111111")
	choice49 := newBroadcastChoice(self, [16]byte{1})
	choice50 := newBroadcastChoice(self, [16]byte{1})

	// Create test peers and random tx sender addresses.
	rand := rand.New(rand.NewSource(33))
	txsenders := make([]common.Address, 400)
	for i := range txsenders {
		rand.Read(txsenders[i][:])
	}
	peers := createTestPeers(rand, 50)
	defer closePeers(peers)

	// Evaluate choice49 first.
	expectedCount := 7 // sqrt(49)
	var chosen49 = make([]map[*ethPeer]struct{}, len(txsenders))
	for i, txSender := range txsenders {
		set := choice49.choosePeers(peers[:49], txSender)
		chosen49[i] = maps.Clone(set)

		// Sanity check choices. Here we check that the function selects different peers
		// for different transaction senders.
		if len(set) != expectedCount {
			t.Fatalf("choice49 produced wrong count %d, want %d", len(set), expectedCount)
		}
		if i > 0 && maps.Equal(set, chosen49[i-1]) {
			t.Errorf("choice49 for tx %d is equal to tx %d", i, i-1)
		}
	}

	// Evaluate choice50 for the same peers and transactions. It should always yield more
	// peers than choice49, and the chosen set should be a superset of choice49's.
	for i, txSender := range txsenders {
		set := choice50.choosePeers(peers[:50], txSender)
		if len(set) < len(chosen49[i]) {
			t.Errorf("for tx %d, choice50 has less peers than choice49", i)
		}
		for p := range chosen49[i] {
			if _, ok := set[p]; !ok {
				t.Errorf("for tx %d, choice50 did not choose peer %v, but choice49 did", i, p.ID())
			}
		}
	}
}

func BenchmarkBroadcastChoice(b *testing.B) {
	b.Run("50", func(b *testing.B) {
		benchmarkBroadcastChoice(b, 50)
	})
	b.Run("200", func(b *testing.B) {
		benchmarkBroadcastChoice(b, 200)
	})
	b.Run("500", func(b *testing.B) {
		benchmarkBroadcastChoice(b, 500)
	})
}

// This measures the overhead of sending one transaction to N peers.
func benchmarkBroadcastChoice(b *testing.B, npeers int) {
	rand := rand.New(rand.NewSource(33))
	peers := createTestPeers(rand, npeers)
	defer closePeers(peers)

	txsenders := make([]common.Address, b.N)
	for i := range txsenders {
		rand.Read(txsenders[i][:])
	}

	self := enode.HexID("1111111111111111111111111111111111111111111111111111111111111111")
	choice := newBroadcastChoice(self, [16]byte{1})

	b.ResetTimer()
	for i := range b.N {
		set := choice.choosePeers(peers, txsenders[i])
		if len(set) == 0 {
			b.Fatal("empty result")
		}
	}
}

func createTestPeers(rand *rand.Rand, n int) []*ethPeer {
	peers := make([]*ethPeer, n)
	for i := range peers {
		var id enode.ID
		rand.Read(id[:])
		p2pPeer := p2p.NewPeer(id, "test", nil)
		ep := eth.NewPeer(eth.ETH68, p2pPeer, nil, nil, nil, nil)
		peers[i] = &ethPeer{Peer: ep}
	}
	return peers
}

func closePeers(peers []*ethPeer) {
	for _, p := range peers {
		p.Close()
	}
}

// Record the admission result as seen by the fetcher. A missing hash alone
// cannot distinguish a policy rejection from a decode failure or a dropped reply.
type frameDeliveryPool struct {
	*txpool.TxPool
	results []error
}

func (p *frameDeliveryPool) Add(txs []*types.Transaction, sync bool) []error {
	p.results = p.TxPool.Add(txs, sync)
	return p.results
}

func TestFrameTransactionDelivery(t *testing.T) {
	t.Run("PtolemyII", func(t *testing.T) { testFrameTransactionDelivery(t, false) })
	t.Run("Amsterdam", func(t *testing.T) { testFrameTransactionDelivery(t, true) })
}

func testFrameTransactionDelivery(t *testing.T, amsterdam bool) {
	cfg := *params.ParliaTestChainConfig
	cfg.HaberTime, cfg.HaberFixTime, cfg.BohrTime = new(uint64), new(uint64), new(uint64)
	cfg.PascalTime, cfg.PragueTime, cfg.LorentzTime = new(uint64), new(uint64), new(uint64)
	cfg.MaxwellTime, cfg.FermiTime, cfg.OsakaTime = new(uint64), new(uint64), new(uint64)
	cfg.MendelTime, cfg.PasteurTime, cfg.JennerTime, cfg.PtolemyTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.PtolemyIITime = new(uint64)
	if amsterdam {
		a := uint64(1)
		cfg.AmsterdamTime = &a
	}
	cfg.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	genesis := &core.Genesis{Config: &cfg, Alloc: types.GenesisAlloc{testAddr: {Balance: big.NewInt(1e18)}}, GasLimit: 30_000_000, Difficulty: big.NewInt(1)}
	genesis.Alloc[paymentlane.ContractAddress] = types.Account{Code: common.FromHex(strings.TrimSpace(jenner.RialtoPaymentLaneContract)), Balance: new(big.Int)}
	engine := struct{ consensus.Engine }{&mockParlia{Engine: ethash.NewFullFaker()}}
	chain, err := core.NewBlockChain(db, genesis, engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Stop()
	// The next block can carry ordinary blobs and neither fork is activating.
	_, blocks, _ := core.GenerateChainWithGenesis(genesis, engine, params.BlobEligibleBlockInterval-1, nil)
	_, err = chain.InsertChain(blocks)
	require.NoError(t, err)
	head := chain.CurrentBlock()
	require.True(t, eip4844.IsBlobEligibleBlock(&cfg, head.Number.Uint64()+1, head.Time))
	require.Equal(t, amsterdam, cfg.IsAmsterdam(head.Number, head.Time))
	frames := framepool.New(framepool.DefaultConfig, chain, nil)
	pool, err := txpool.New(1, chain, []txpool.SubPool{frames})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	blobs := newTestTxPool()
	observed := &frameDeliveryPool{TxPool: pool}
	h, err := newHandler(&handlerConfig{Database: db, Chain: chain, TxPool: observed, BlobPool: blobs, Network: 2, Sync: ethconfig.FullSync, BloomCache: 1})
	if err != nil {
		t.Fatal(err)
	}
	h.Start(2, 2)
	defer h.Stop()
	rw, remote := p2p.MsgPipe()
	defer remote.Close()
	peer := eth.NewPeer(eth.ETH71, p2p.NewPeer(enode.ID{1}, "test", nil), rw, pool, blobs, &cfg)
	defer peer.Close()
	handle := func(packet eth.Packet) {
		t.Helper()
		if err := (*ethHandler)(h).Handle(peer, packet); err != nil {
			t.Fatal(err)
		}
	}
	// The same public admission path must see both full broadcasts and
	// responses to announcements. Hash-only messages cannot check Nano.
	makeTx := func(blocked, blob bool) *types.Transaction {
		addr := params.Secp256k1VerifierAddress
		data := make([]byte, 129)
		copy(data[12:32], testAddr[:])
		body := &types.FrameTx{ChainID: uint256.MustFromBig(cfg.ChainID), Sender: testAddr,
			Frames: []types.Frame{
				{Mode: types.ModeProof, Target: &addr, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 4000}, Data: data},
				{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 2000}},
			},
			Fees: types.Fees{MaxFee: uint256.NewInt(1e15), MaxPriorityFeePerGas: uint256.NewInt(2e9)},
		}
		if blocked {
			body.Frames = append(body.Frames, types.Frame{Mode: types.ModeSender, Target: &types.NanoBlackList[0], Value: new(uint256.Int), GasLimits: types.Limits{Execution: 5000}})
		}
		if blob {
			body.BlobVersionedHashes = []common.Hash{{1}}
		}
		hash := types.LatestSigner(&cfg).Hash(types.NewTx(body))
		sig, err := crypto.Sign(hash[:], testKey)
		if err != nil {
			t.Fatal(err)
		}
		data[64] = sig[64]
		copy(data[65:], sig[:64])
		return types.NewTx(body)
	}
	blocked, blob, valid := makeTx(true, false), makeTx(false, true), makeTx(false, false)
	require.NoError(t, blob.FrameTxValidateStatic())
	events := make(chan core.NewTxsEvent, 4)
	sub := pool.SubscribeTransactions(events, false)
	defer sub.Unsubscribe()
	require.ErrorIs(t, pool.Add([]*types.Transaction{blob}, true)[0], types.ErrFrameTxBlobsNotSupported)
	require.False(t, pool.Has(blob.Hash()))
	start := accountBlacklistPeerCounter.Snapshot().Count()
	require.NoError(t, h.peers.registerPeer(peer, nil, nil))
	defer h.peers.unregisterPeer(peer.ID())
	announce := &eth.NewPooledTransactionHashesPacket71{}
	var list rlp.RawList[*types.Transaction]
	for _, tx := range []*types.Transaction{blocked, blob, valid} {
		require.NoError(t, list.Append(tx))
		announce.Types = append(announce.Types, tx.Type())
		announce.Sizes = append(announce.Sizes, uint32(tx.Size()))
		announce.Hashes = append(announce.Hashes, tx.Hash())
	}
	handle(announce)
	handle(announce)
	if accountBlacklistPeerCounter.Snapshot().Count() != start {
		t.Fatal("announcement treated as a full transaction")
	}
	// Wait for an actual GetPooledTransactions request on the peer pipe.
	timer := time.AfterFunc(5*time.Second, func() { remote.Close() })
	defer timer.Stop()
	msg, err := remote.ReadMsg()
	require.NoError(t, err)
	require.EqualValues(t, eth.GetPooledTransactionsMsg, msg.Code)
	var request eth.GetPooledTransactionsPacket
	require.NoError(t, msg.Decode(&request))
	require.ElementsMatch(t, announce.Hashes, request.GetPooledTransactionsRequest)

	handle(&eth.PooledTransactionsPacket{RequestId: request.RequestId, List: list})
	require.Len(t, observed.results, 3)
	require.ErrorIs(t, observed.results[1], types.ErrFrameTxBlobsNotSupported)
	require.NoError(t, observed.results[2])
	handle(&eth.TransactionsPacket{RawList: list})
	require.Len(t, observed.results, 3)
	require.ErrorIs(t, observed.results[1], types.ErrFrameTxBlobsNotSupported)
	require.Nil(t, pool.GetRLP(blob.Hash(), eth.ETH71))
	select {
	case ev := <-events:
		require.Len(t, ev.Txs, 1)
		require.Equal(t, valid.Hash(), ev.Txs[0].Hash())
	case <-time.After(3 * time.Second):
		t.Fatal("valid transaction was not announced")
	}
	if n := accountBlacklistPeerCounter.Snapshot().Count() - start; n != 2 {
		t.Fatalf("blacklist count %d", n)
	}
	if pool.Has(blocked.Hash()) || pool.Has(blob.Hash()) || !pool.Has(valid.Hash()) {
		t.Fatalf("unexpected admission blocked=%v blob=%v valid=%v", pool.Has(blocked.Hash()), pool.Has(blob.Hash()), pool.Has(valid.Hash()))
	}
	if pending, queued := pool.Stats(); pending != 1 || queued != 0 {
		t.Fatalf("pending %d queued %d", pending, queued)
	}
}
