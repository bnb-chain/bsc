// Copyright 2018 The go-ethereum Authors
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

package miner // TOFIX

import (
	"bytes"
	"math/big"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/clique"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/paymentlane"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/legacypool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	buildertypes "github.com/ethereum/go-ethereum/core/types/builder"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth/downloader"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

const (
	// testCode is the testing contract binary code which will initialises some
	// variables in constructor
	testCode = "0x60806040527fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff0060005534801561003457600080fd5b5060fc806100436000396000f3fe6080604052348015600f57600080fd5b506004361060325760003560e01c80630c4dae8814603757806398a213cf146053575b600080fd5b603d607e565b6040518082815260200191505060405180910390f35b607c60048036036020811015606757600080fd5b81019080803590602001909291905050506084565b005b60005481565b806000819055507fe9e44f9f7da8c559de847a3232b57364adc0354f15a2cd8dc636d54396f9587a6000546040518082815260200191505060405180910390a15056fea265627a7a723058208ae31d9424f2d0bc2a3da1a5dd659db2d71ec322a17db8f87e19e209e3a1ff4a64736f6c634300050a0032"

	// testGas is the gas required for contract deployment.
	testGas = 144109
)

var (
	// Test chain configurations
	testTxPoolConfig  legacypool.Config
	ethashChainConfig *params.ChainConfig
	cliqueChainConfig *params.ChainConfig

	// Test accounts
	testBankKey, _  = crypto.GenerateKey()
	testBankAddress = crypto.PubkeyToAddress(testBankKey.PublicKey)
	testBankFunds   = big.NewInt(1000000000000000000)

	testUserKey, _  = crypto.GenerateKey()
	testUserAddress = crypto.PubkeyToAddress(testUserKey.PublicKey)

	// Test transactions
	pendingTxs []*types.Transaction
	newTxs     []*types.Transaction
	oneSecond  = time.Second
	testConfig = &minerconfig.Config{
		Recommit: &oneSecond,
		GasCeil:  params.GenesisGasLimit,
	}
)

func init() {
	testTxPoolConfig = legacypool.DefaultConfig
	testTxPoolConfig.Journal = ""
	ethashChainConfig = new(params.ChainConfig)
	*ethashChainConfig = *params.TestChainConfig
	cliqueChainConfig = new(params.ChainConfig)
	*cliqueChainConfig = *params.TestChainConfig
	cliqueChainConfig.Clique = &params.CliqueConfig{
		Period: 10,
		Epoch:  30000,
	}

	signer := types.LatestSigner(params.TestChainConfig)
	tx1 := types.MustSignNewTx(testBankKey, signer, &types.AccessListTx{
		ChainID:  params.TestChainConfig.ChainID,
		Nonce:    0,
		To:       &testUserAddress,
		Value:    big.NewInt(1000),
		Gas:      params.TxGas,
		GasPrice: big.NewInt(params.InitialBaseFee),
	})
	pendingTxs = append(pendingTxs, tx1)

	tx2 := types.MustSignNewTx(testBankKey, signer, &types.LegacyTx{
		Nonce:    1,
		To:       &testUserAddress,
		Value:    big.NewInt(1000),
		Gas:      params.TxGas,
		GasPrice: big.NewInt(params.InitialBaseFee),
	})
	newTxs = append(newTxs, tx2)
}

// testWorkerBackend implements worker.Backend interfaces and wraps all information needed during the testing.
type testWorkerBackend struct {
	db      ethdb.Database
	txPool  *txpool.TxPool
	chain   *core.BlockChain
	genesis *core.Genesis
}

func newTestWorkerBackend(t *testing.T, chainConfig *params.ChainConfig, engine consensus.Engine, db ethdb.Database, n int) *testWorkerBackend {
	var gspec = &core.Genesis{
		Config: chainConfig,
		Alloc:  types.GenesisAlloc{testBankAddress: {Balance: testBankFunds}},
	}
	switch e := engine.(type) {
	case *clique.Clique:
		gspec.ExtraData = make([]byte, 32+common.AddressLength+crypto.SignatureLength)
		copy(gspec.ExtraData[32:32+common.AddressLength], testBankAddress.Bytes())
		e.Authorize(testBankAddress, func(account accounts.Account, s string, data []byte) ([]byte, error) {
			return crypto.Sign(crypto.Keccak256(data), testBankKey)
		})
	case *ethash.Ethash:
	default:
		t.Fatalf("unexpected consensus engine type: %T", engine)
	}
	chain, err := core.NewBlockChain(db, gspec, engine, &core.BlockChainConfig{ArchiveMode: true})
	if err != nil {
		t.Fatalf("core.NewBlockChain failed: %v", err)
	}
	pool := legacypool.New(testTxPoolConfig, chain)
	txpool, _ := txpool.New(testTxPoolConfig.PriceLimit, chain, []txpool.SubPool{pool})

	return &testWorkerBackend{
		db:      db,
		chain:   chain,
		txPool:  txpool,
		genesis: gspec,
	}
}

func (b *testWorkerBackend) BlockChain() *core.BlockChain { return b.chain }
func (b *testWorkerBackend) TxPool() *txpool.TxPool       { return b.txPool }

// SubscribeSyncEvents subscribes to a throwaway feed that never fires; the
// worker tests do not exercise downloader-driven start/stop behavior.
func (b *testWorkerBackend) SubscribeSyncEvents(ch chan<- downloader.SyncEvent) event.Subscription {
	return new(event.Feed).Subscribe(ch)
}

func (b *testWorkerBackend) newRandomTx(creation bool) *types.Transaction {
	var tx *types.Transaction
	gasPrice := big.NewInt(10 * params.InitialBaseFee)
	if creation {
		tx, _ = types.SignTx(types.NewContractCreation(b.txPool.Nonce(testBankAddress), big.NewInt(0), testGas, gasPrice, common.FromHex(testCode)), types.HomesteadSigner{}, testBankKey)
	} else {
		tx, _ = types.SignTx(types.NewTransaction(b.txPool.Nonce(testBankAddress), testUserAddress, big.NewInt(1000), params.TxGas, gasPrice, nil), types.HomesteadSigner{}, testBankKey)
	}
	return tx
}

func newTestWorker(t *testing.T, chainConfig *params.ChainConfig, engine consensus.Engine, db ethdb.Database, blocks int) (*worker, *testWorkerBackend) {
	backend := newTestWorkerBackend(t, chainConfig, engine, db, blocks)
	backend.txPool.Add(pendingTxs, true)
	w := newWorker(testConfig, engine, backend, new(event.TypeMux), NewBidBlockPermissionManager(""))
	w.setEtherbase(testBankAddress)
	return w, backend
}

func TestGenerateAndImportBlock(t *testing.T) {
	t.Parallel()
	var (
		db     = rawdb.NewMemoryDatabase()
		config = *params.AllCliqueProtocolChanges
	)
	config.Clique = &params.CliqueConfig{Period: 1, Epoch: 30000}
	engine := clique.New(config.Clique, db)

	w, b := newTestWorker(t, &config, engine, db, 0)
	defer w.close()

	// This test chain imports the mined blocks.
	chain, _ := core.NewBlockChain(rawdb.NewMemoryDatabase(), b.genesis, engine, nil)
	defer chain.Stop()

	// Ignore empty commit here for less noise.
	w.skipSealHook = func(task *task) bool {
		return len(task.receipts) == 0
	}

	// Wait for mined blocks.
	sub := w.mux.Subscribe(core.NewMinedBlockEvent{})
	defer sub.Unsubscribe()

	// Start mining!
	w.start()

	for i := 0; i < 5; i++ {
		b.txPool.Add([]*types.Transaction{b.newRandomTx(true)}, true)
		b.txPool.Add([]*types.Transaction{b.newRandomTx(false)}, true)

		select {
		case ev := <-sub.Chan():
			block := ev.Data.(core.NewMinedBlockEvent).Block
			if _, err := chain.InsertChain([]*types.Block{block}); err != nil {
				t.Fatalf("failed to insert new mined block %d: %v", block.NumberU64(), err)
			}
		case <-time.After(3 * time.Second): // Worker needs 1s to include new changes.
			t.Fatalf("timeout")
		}
	}
}

func TestCommitBidBlockPreservesBuilderExecutionHeaderFields(t *testing.T) {
	config := *params.ParliaTestChainConfig
	config.AmsterdamTime = new(uint64)
	engine := parlia.New(&config, rawdb.NewMemoryDatabase(), nil, common.Hash{})
	defer engine.Close()
	w := &worker{
		chainConfig: &config,
		engine:      engine,
	}
	w.running.Store(true)

	tx := types.NewTransaction(0, common.Address{0x1}, big.NewInt(1), params.TxGas, big.NewInt(1), nil)
	receiptHash := common.Hash{0x11}
	root := common.Hash{0x22}
	var bloom types.Bloom
	bloom[0] = 0x33

	builderUncleHash := common.Hash{0xbb}
	decoded := &buildertypes.DecodedBidBlock{
		Header: &types.Header{
			Number:      big.NewInt(1),
			ParentHash:  common.Hash{0x44},
			UncleHash:   builderUncleHash,
			Root:        root,
			ReceiptHash: receiptHash,
			Bloom:       bloom,
			GasUsed:     21000,
			Extra:       []byte{0xaa, 0xbb},
		},
		Txs:           types.Transactions{tx},
		GasFee:        big.NewInt(1),
		SystemTxStart: 1, // no trailing unsigned system txs in this test
	}
	list := bal.NewConstructionBlockAccessList()
	list.NonceChange(common.Address{1}, 1, 1)
	decoded.BlockAccessList = list.ToEncodingObj()
	balHash := decoded.BlockAccessList.Hash()
	decoded.Header.BlockAccessListHash = &balHash
	w.extra = []byte{0x44, 0x55}
	wantExtra := common.CopyBytes(decoded.Header.Extra)

	task, err := w.prepareBidBlockTask(decoded, time.Now())
	if err != nil {
		t.Fatalf("prepareBidBlockTask failed: %v", err)
	}

	block := task.block
	if block.AccessList() == nil || block.AccessList().Hash() != balHash || block.Header().BlockAccessListHash == nil || *block.Header().BlockAccessListHash != balHash {
		t.Fatal("BidBlock task lost the builder's BAL or hash")
	}
	if block.ReceiptHash() != receiptHash {
		t.Fatalf("receipt hash mismatch: got %s want %s", block.ReceiptHash(), receiptHash)
	}
	if block.Root() != root {
		t.Fatalf("root mismatch: got %s want %s", block.Root(), root)
	}
	if block.Bloom() != bloom {
		t.Fatalf("bloom mismatch")
	}
	if block.GasUsed() != decoded.Header.GasUsed {
		t.Fatalf("gas used mismatch: got %d want %d", block.GasUsed(), decoded.Header.GasUsed)
	}
	wantTxHash := types.DeriveSha(types.Transactions{tx}, trie.NewStackTrie(nil))
	if block.TxHash() != wantTxHash {
		t.Fatalf("tx hash mismatch: got %s want %s", block.TxHash(), wantTxHash)
	}
	// Builder's UncleHash must be preserved verbatim (design principle: validator
	// only computes Extra / signatures / TxHash; everything else flows from builder).
	if block.UncleHash() != builderUncleHash {
		t.Fatalf("uncle hash mismatch: got %s want %s", block.UncleHash(), builderUncleHash)
	}
	if got := block.Extra(); !bytes.Equal(got, wantExtra) {
		t.Fatalf("extra mismatch: got %x want %x", got, wantExtra)
	}
}

func TestBidBlockAccessListValidation(t *testing.T) {
	list := bal.NewConstructionBlockAccessList()
	list.NonceChange(common.Address{1}, 1, 1)
	valid := list.ToEncodingObj()
	hash := valid.Hash()
	list.NonceChange(common.Address{1}, 3, 2)
	invalid := list.ToEncodingObj()
	invalidHash := invalid.Hash()
	for _, tc := range []struct {
		name      string
		amsterdam bool
		list      *bal.BlockAccessList
		hash      *common.Hash
		wantError bool
	}{
		{"legacy", false, nil, nil, false},
		{"premature", false, valid, &hash, true},
		{"valid", true, valid, &hash, false},
		{"missing-list", true, nil, &hash, true},
		{"missing-hash", true, valid, nil, true},
		{"wrong-hash", true, valid, &common.Hash{1}, true},
		{"invalid-index", true, invalid, &invalidHash, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := &types.Header{GasLimit: 30_000_000, BlockAccessListHash: tc.hash}
			if err := validateBidBlockAccessList(header, tc.list, 1, tc.amsterdam); (err != nil) != tc.wantError {
				t.Fatalf("unexpected BAL validation result: %v", err)
			}
		})
	}
}

func TestPickBestLocalWork(t *testing.T) {
	db := state.NewDatabaseForTesting()
	work := func(reward uint64) *environment {
		s, err := state.New(types.EmptyRootHash, db)
		require.NoError(t, err)
		s.SetBalance(consensus.SystemAddress, uint256.NewInt(reward), tracing.BalanceChangeUnspecified)
		return &environment{state: s}
	}
	early, normal := work(3), work(2)
	best, fallback, reward := pickBestLocalWork([]*environment{early, work(1), normal}, early)
	require.Same(t, early, best)
	require.Same(t, normal, fallback)
	require.Equal(t, uint64(3), reward.Uint64())

	tied := work(3)
	best, fallback, _ = pickBestLocalWork([]*environment{early, tied}, early)
	require.Same(t, tied, best)
	require.Nil(t, fallback)
	best, fallback, _ = pickBestLocalWork([]*environment{early}, early)
	require.Same(t, early, best)
	require.Nil(t, fallback)
}

func TestBALEarlyMineMatchesCommittedParent(t *testing.T) {
	t.Run("handover", func(t *testing.T) { testEarlyWork(t, true) })
	t.Run("same validator", func(t *testing.T) { testEarlyWork(t, false) })
}

func testEarlyWork(t *testing.T, handover bool) {
	genesis, key := laneMinerGenesis(t, false)
	sender := crypto.PubkeyToAddress(key.PublicKey)
	parentKey, proposer, signer := key, sender, sender
	if handover {
		other, err := crypto.GenerateKey()
		require.NoError(t, err)
		signer = crypto.PubkeyToAddress(other.PublicKey)
		if signer.Cmp(proposer) < 0 {
			parentKey, proposer, signer = other, signer, proposer
		}
	}
	config := genesis.Config
	config.PtolemyTime = config.JennerTime
	// Use a fixed future slot so both calls to Prepare choose the same time.
	genesis.Timestamp = 4102444800
	validators := []common.Address{proposer}
	if handover {
		validators = append(validators, signer)
	}
	extra := append(make([]byte, 32), byte(len(validators)))
	for _, addr := range validators {
		extra = append(extra, addr[:]...)
		extra = append(extra, make([]byte, len(types.BLSPublicKey{}))...)
	}
	genesis.ExtraData = append(append(extra, 2), make([]byte, crypto.SignatureLength)...)
	disk := rawdb.NewMemoryDatabase()
	defer disk.Close()
	p := parlia.New(config, disk, nil, genesis.ToBlock().Hash())
	defer p.Close()
	p.Authorize(proposer, nil, nil)
	chain, err := core.NewBlockChain(disk, genesis, p, core.DefaultConfig())
	require.NoError(t, err)
	defer chain.Stop()
	w := &worker{chain: chain, chainConfig: config, engine: p, config: &minerconfig.Config{GasCeil: genesis.GasLimit}, coinbase: signer}
	w.running.Store(true)
	first, err := w.prepareWork(&generateParams{coinbase: proposer}, false)
	require.NoError(t, err)
	defer first.discard()
	parent := first.header
	changes := bal.NewConstructionBlockAccessList()
	changes.NonceChange(sender, 1, 1)
	list := changes.ToEncodingObj()
	s, err := chain.State()
	require.NoError(t, err)
	require.NoError(t, s.ApplyBlockAccessList(list))
	parent.Root = s.IntermediateRoot(config.Rules(parent.Number, false, parent.Time))
	hash := list.Hash()
	parent.BlockAccessListHash = &hash
	sig, err := crypto.Sign(types.SealHash(parent, config.ChainID).Bytes(), parentKey)
	require.NoError(t, err)
	copy(parent.Extra[len(parent.Extra)-len(sig):], sig)
	block := types.NewBlockWithHeader(parent).WithAccessList(list)
	if handover {
		require.Nil(t, p.NewBALEarlyMineView(chain, parent, proposer))
		require.Nil(t, p.NewBALEarlyMineView(chain, parent, signer))
	}
	p.Authorize(signer, nil, nil)
	e := &earlyWork{
		BALEarlyMineContext: &core.BALEarlyMineContext{Parent: block},
		chain:               p.NewBALEarlyMineView(chain, parent, signer),
		finish:              make(chan struct{}),
		result:              make(chan earlyResult, 1),
	}
	require.NotNil(t, e.chain)
	early, err := w.makeEarlyEnv(e, signer)
	require.NoError(t, err)
	defer early.discard()
	require.Equal(t, block.Hash(), early.evm.Context.GetHash(1))
	require.Equal(t, parent.ParentHash, early.evm.Context.GetHash(0))
	require.NotNil(t, e.chain.Engine().Delay(e.chain, early.header, new(time.Duration)))
	require.Nil(t, chain.GetHeaderByHash(block.Hash()))
	_, err = p.NextInTurnValidator(chain, parent)
	require.Error(t, err, "candidate snapshot leaked into the canonical cache")
	input := early.input()
	tx := func(nonce uint64) *types.Transaction {
		return types.MustSignNewTx(key, early.signer, &types.LegacyTx{Nonce: nonce, Gas: 30000, GasPrice: big.NewInt(1_000_000_000), To: &common.Address{1}, Value: common.Big1})
	}
	firstTx, nextTx := tx(1), tx(2)
	pool, err := txpool.New(testTxPoolConfig.PriceLimit, chain, []txpool.SubPool{legacypool.New(testTxPoolConfig, chain)})
	require.NoError(t, err)
	defer pool.Close()
	w.eth = &testWorkerBackend{chain: chain, txPool: pool}
	w.tip = uint256.NewInt(1)
	w.config.DelayLeftOver = new(time.Duration)
	require.Equal(t, []error{nil, nil}, pool.Add(types.Transactions{tx(0), firstTx}, true))
	// Queue the next nonce after the first pool snapshot, then request handoff during the refill.
	early.evm.Config.Tracer = &tracing.Hooks{OnTxEnd: func(receipt *types.Receipt, err error) {
		require.NoError(t, err)
		if receipt.TxHash == firstTx.Hash() {
			require.NoError(t, pool.Add(types.Transactions{nextTx}, true)[0])
		} else {
			close(e.finish)
		}
	}}
	require.NoError(t, w.fillEarlyTransactions(e, early))
	require.Len(t, early.txs, 2)
	status, err := chain.WriteBlockAndSetHead(block, nil, nil, s, nil)
	require.NoError(t, err)
	require.Equal(t, core.CanonStatTy, status)
	require.NotNil(t, w.delay(early.header, new(time.Duration)))
	require.NoError(t, early.state.UseCommittedReader())
	normal, err := w.prepareWork(&generateParams{coinbase: signer}, false)
	require.NoError(t, err)
	defer normal.discard()
	e.result <- earlyResult{env: early, input: input}
	require.Same(t, early, w.takeEarlyWork(e, normal.input(), normal.header))
	for i, tx := range []*types.Transaction{firstTx, nextTx} {
		normal.state.SetTxContext(tx.Hash(), i, uint32(i+1))
		_, err := w.commitTransaction(normal, tx)
		require.NoError(t, err)
	}
	require.Equal(t, normal.header.GasUsed, early.header.GasUsed)
	require.Equal(t, normal.receipts, early.receipts)
	require.Equal(t, normal.bal.ToEncodingObj(), early.bal.ToEncodingObj())
	rules := early.evm.GetRules()
	require.Equal(t, normal.state.IntermediateRoot(rules), early.state.IntermediateRoot(rules))
	require.True(t, early.guard())
	require.NoError(t, early.state.Error())
	synctest.Test(t, func(t *testing.T) {
		var signed int
		var stopOnSign chan struct{}
		p.Authorize(signer, func(accounts.Account, string, []byte) ([]byte, error) {
			signed++
			if stopOnSign != nil {
				close(stopOnSign)
			}
			w.setGasTip(big.NewInt(1)) // A new tip only affects future work.
			return make([]byte, crypto.SignatureLength), nil
		}, nil)
		w.resultCh = make(chan *types.Block, 1)
		h := types.CopyHeader(early.header)
		seal := func(stop chan struct{}) {
			h.Time = uint64(time.Now().Unix()) + 1
			task := &task{block: types.NewBlockWithHeader(h), guard: early.guard}
			require.NoError(t, w.sealTask(task, stop))
			synctest.Wait()
		}
		seal(nil)
		time.Sleep(2 * time.Second)
		require.Len(t, w.resultCh, 1)
		<-w.resultCh

		stopOnSign = make(chan struct{})
		seal(stopOnSign)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Equal(t, 2, signed)
		require.Empty(t, w.resultCh)

		stopOnSign = nil
		seal(nil)
		w.stop()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Equal(t, 2, signed)
		require.Empty(t, w.resultCh)
	})
}

func TestSkipConsumedNonces(t *testing.T) {
	a, b := common.Address{1}, common.Address{2}
	changes := bal.NewConstructionBlockAccessList()
	changes.NonceChange(a, 1, 1)
	changes.NonceChange(a, 2, 2)
	changes.NonceChange(b, 3, 1)
	tx := func(nonce uint64) *txpool.LazyTransaction {
		return &txpool.LazyTransaction{Tx: types.NewTx(&types.LegacyTx{Nonce: nonce})}
	}
	plain := map[common.Address][]*txpool.LazyTransaction{a: {tx(1), tx(2)}, b: {tx(0)}}
	skipConsumedNonces(plain, *changes.ToEncodingObj())
	require.NotContains(t, plain, b)
	require.Len(t, plain[a], 1)
	require.Equal(t, uint64(2), plain[a][0].Tx.Nonce())
}

func TestEarlyBALPaymentLane(t *testing.T) {
	list := bal.NewConstructionBlockAccessList()
	list.StorageRead(paymentlane.ContractAddress, common.Hash{})
	require.True(t, canApplyEarlyBAL(list.ToEncodingObj()))
	list.StorageWrite(1, paymentlane.ContractAddress, common.Hash{}, common.Hash{1})
	require.False(t, canApplyEarlyBAL(list.ToEncodingObj()))
}

func TestEmptyWorkEthash(t *testing.T) {
	t.Parallel()
	testEmptyWork(t, ethashChainConfig, ethash.NewFaker())
}
func TestEmptyWorkClique(t *testing.T) {
	t.Parallel()
	testEmptyWork(t, cliqueChainConfig, clique.New(cliqueChainConfig.Clique, rawdb.NewMemoryDatabase()))
}

func testEmptyWork(t *testing.T, chainConfig *params.ChainConfig, engine consensus.Engine) {
	defer engine.Close()

	w, _ := newTestWorker(t, chainConfig, engine, rawdb.NewMemoryDatabase(), 0)
	defer w.close()

	taskCh := make(chan struct{}, 2)
	checkEqual := func(t *testing.T, task *task) {
		// The work should contain 1 tx
		receiptLen, balance := 1, uint256.NewInt(1000)
		if len(task.receipts) != receiptLen {
			t.Fatalf("receipt number mismatch: have %d, want %d", len(task.receipts), receiptLen)
		}
		if task.state.GetBalance(testUserAddress).Cmp(balance) != 0 {
			t.Fatalf("account balance mismatch: have %d, want %d", task.state.GetBalance(testUserAddress), balance)
		}
	}
	w.newTaskHook = func(task *task) {
		if task.block.NumberU64() == 1 {
			checkEqual(t, task)
			taskCh <- struct{}{}
		}
	}
	w.skipSealHook = func(task *task) bool { return true }
	w.fullTaskHook = func() {
		time.Sleep(100 * time.Millisecond)
	}
	w.start() // Start mining!
	select {
	case <-taskCh:
	case <-time.NewTimer(3 * time.Second).C:
		t.Error("new task timeout")
	}
}

func TestGetSealingWorkEthash(t *testing.T) {
	t.Parallel()
	testGetSealingWork(t, ethashChainConfig, ethash.NewFaker())
}

func TestGetSealingWorkClique(t *testing.T) {
	t.Parallel()
	testGetSealingWork(t, cliqueChainConfig, clique.New(cliqueChainConfig.Clique, rawdb.NewMemoryDatabase()))
}

func TestGetSealingWorkPostMerge(t *testing.T) {
	t.Parallel()
	local := new(params.ChainConfig)
	*local = *ethashChainConfig
	local.TerminalTotalDifficulty = big.NewInt(0)
	testGetSealingWork(t, local, ethash.NewFaker())
}

func testGetSealingWork(t *testing.T, chainConfig *params.ChainConfig, engine consensus.Engine) {
	defer engine.Close()

	w, b := newTestWorker(t, chainConfig, engine, rawdb.NewMemoryDatabase(), 0)
	defer w.close()

	w.setExtra([]byte{0x01, 0x02})

	w.skipSealHook = func(task *task) bool {
		return true
	}
	w.fullTaskHook = func() {
		time.Sleep(100 * time.Millisecond)
	}
	timestamp := uint64(time.Now().Unix())
	assertBlock := func(block *types.Block, number uint64, coinbase common.Address, random common.Hash) {
		if block.Time() != timestamp {
			// Sometime the timestamp will be mutated if the timestamp
			// is even smaller than parent block's. It's OK.
			t.Logf("Invalid timestamp, want %d, get %d", timestamp, block.Time())
		}
		_, isClique := engine.(*clique.Clique)
		if !isClique {
			if len(block.Extra()) != 2 {
				t.Error("Unexpected extra field")
			}
			if block.Coinbase() != coinbase {
				t.Errorf("Unexpected coinbase got %x want %x", block.Coinbase(), coinbase)
			}
		} else {
			if block.Coinbase() != (common.Address{}) {
				t.Error("Unexpected coinbase")
			}
		}
		if !isClique {
			if block.MixDigest() != random {
				t.Error("Unexpected mix digest")
			}
		}
		if block.Nonce() != 0 {
			t.Error("Unexpected block nonce")
		}
		if block.NumberU64() != number {
			t.Errorf("Mismatched block number, want %d got %d", number, block.NumberU64())
		}
	}
	var cases = []struct {
		parent       common.Hash
		coinbase     common.Address
		random       common.Hash
		expectNumber uint64
		expectErr    bool
	}{
		{
			b.chain.Genesis().Hash(),
			common.HexToAddress("0xdeadbeef"),
			common.HexToHash("0xcafebabe"),
			uint64(1),
			false,
		},
		{
			b.chain.CurrentBlock().Hash(),
			common.HexToAddress("0xdeadbeef"),
			common.HexToHash("0xcafebabe"),
			b.chain.CurrentBlock().Number.Uint64() + 1,
			false,
		},
		{
			b.chain.CurrentBlock().Hash(),
			common.Address{},
			common.HexToHash("0xcafebabe"),
			b.chain.CurrentBlock().Number.Uint64() + 1,
			false,
		},
		{
			b.chain.CurrentBlock().Hash(),
			common.Address{},
			common.Hash{},
			b.chain.CurrentBlock().Number.Uint64() + 1,
			false,
		},
		{
			common.HexToHash("0xdeadbeef"),
			common.HexToAddress("0xdeadbeef"),
			common.HexToHash("0xcafebabe"),
			0,
			true,
		},
	}

	// This API should work even when the automatic sealing is not enabled
	for _, c := range cases {
		r := w.getSealingBlock(&generateParams{
			parentHash:  c.parent,
			timestamp:   timestamp,
			coinbase:    c.coinbase,
			random:      c.random,
			withdrawals: nil,
			beaconRoot:  nil,
			noTxs:       false,
			forceTime:   true,
		})
		if c.expectErr {
			if r.err == nil {
				t.Error("Expect error but get nil")
			}
		} else {
			if r.err != nil {
				t.Errorf("Unexpected error %v", r.err)
			}
			assertBlock(r.block, c.expectNumber, c.coinbase, c.random)
		}
	}

	// This API should work even when the automatic sealing is enabled
	w.start()
	for _, c := range cases {
		r := w.getSealingBlock(&generateParams{
			parentHash:  c.parent,
			timestamp:   timestamp,
			coinbase:    c.coinbase,
			random:      c.random,
			withdrawals: nil,
			beaconRoot:  nil,
			noTxs:       false,
			forceTime:   true,
		})
		if c.expectErr {
			if r.err == nil {
				t.Error("Expect error but get nil")
			}
		} else {
			if r.err != nil {
				t.Errorf("Unexpected error %v", r.err)
			}
			assertBlock(r.block, c.expectNumber, c.coinbase, c.random)
		}
	}
}
