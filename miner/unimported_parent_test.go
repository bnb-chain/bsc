package miner

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/legacypool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	buildertypes "github.com/ethereum/go-ethereum/core/types/builder"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestUnimportedParentStateIsIsolatedAcrossBuilds(t *testing.T) {
	w, _, ancestor, parentHeader, _ := laneMinerChain(t, false)
	account := common.Address{0xaa}
	blockBAL := bal.NewConstructionBlockAccessList()
	blockBAL.BalanceChange(1, account, uint256.NewInt(7))
	list := blockBAL.ToEncodingObj()
	hash := list.Hash()
	parentHeader.BlockAccessListHash = &hash
	parent := types.NewBlockWithHeader(parentHeader).WithAccessList(list)

	ctx, err := w.unimportedParent(t.Context(), core.BlockImportStartedEvent{Block: parent, Ancestor: ancestor})
	require.NoError(t, err)
	require.Nil(t, w.chain.GetBlock(parent.Hash(), parent.NumberU64()))
	require.Same(t, parent, ctx.chain.GetBlock(parent.Hash(), parent.NumberU64()))

	child := &types.Header{
		ParentHash: parent.Hash(),
		Number:     new(big.Int).Add(parent.Number(), common.Big1),
		Time:       parent.Time() + 1,
		GasLimit:   parent.GasLimit(),
		Difficulty: common.Big1,
		BaseFee:    common.Big0,
	}
	first, err := w.makeEnv(ctx, child, common.Address{}, nil, true)
	require.NoError(t, err)
	defer first.discard()
	require.Nil(t, first.witness)
	require.False(t, ctx.hasParentTrie())
	require.True(t, w.importedParent(ancestor).hasParentTrie())
	require.Equal(t, uint64(7), first.state.GetBalance(account).Uint64())
	first.state.SetBalance(account, uint256.NewInt(9), tracing.BalanceChangeUnspecified)
	require.Equal(t, ancestor.Hash(), first.evm.Context.GetHash(ancestor.Number.Uint64()))

	second, err := w.makeEnv(ctx, child, common.Address{}, nil, false)
	require.NoError(t, err)
	defer second.discard()
	require.Equal(t, uint64(7), second.state.GetBalance(account).Uint64())
	second.state.SetBalance(account, uint256.NewInt(11), tracing.BalanceChangeUnspecified)
	fresh, err := ctx.openState()
	require.NoError(t, err)
	require.Equal(t, uint64(7), fresh.GetBalance(account).Uint64())
}

func TestUnimportedParentBuildFinish(t *testing.T) {
	header := &types.Header{}
	b := unimportedParentBuild{work: &parentContext{header: header}, parent: header, headSeen: true}
	require.Nil(t, b.finish(true))
	require.Nil(t, b.work)
	require.Same(t, header, b.parent)
	require.True(t, b.headSeen)
}

func TestSealCandidateAfterParentImport(t *testing.T) {
	importFailure := errors.New("parent verification failed")
	for _, tc := range []struct {
		name          string
		parentFirst   bool
		lateInterrupt bool
		importErr     error
		interrupt     bool
		exit          bool
		wantErr       error
	}{
		{name: "parent finishes first", parentFirst: true},
		{name: "candidate finishes first"},
		{name: "new head before submission", parentFirst: true, lateInterrupt: true},
		{name: "parent import fails", importErr: importFailure, wantErr: importFailure},
		{name: "work is interrupted", interrupt: true, wantErr: errBlockInterruptedByNewHead},
		{name: "worker exits", exit: true, wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, config, ancestor, parentHeader, _ := laneMinerChain(t, false)
			w.taskCh = make(chan *task, 2)
			w.exitCh = make(chan struct{})
			interrupt := make(chan int32, 1)
			result := make(chan error, 1)
			account := common.Address{0xaa}

			parentBAL := bal.NewConstructionBlockAccessList()
			parentBAL.BalanceChange(1, account, uint256.NewInt(7))
			parentList := parentBAL.ToEncodingObj()
			parentBALHash := parentList.Hash()
			parentHeader.BlockAccessListHash = &parentBALHash
			parentHeader.Difficulty = common.Big1
			parentState, err := w.chain.StateAtForkBoundary(ancestor, parentHeader)
			require.NoError(t, err)
			parentState.SetBalance(account, uint256.NewInt(7), tracing.BalanceChangeUnspecified)
			parentHeader.Root = parentState.IntermediateRoot(config.Rules(parentHeader.Number, false, parentHeader.Time))
			parent := types.NewBlockWithHeader(parentHeader).WithAccessList(parentList)

			ctx, err := w.unimportedParent(t.Context(), core.BlockImportStartedEvent{Block: parent, Ancestor: ancestor})
			require.NoError(t, err)
			ctx.importResult = result
			finishImport := func() {
				if tc.importErr != nil {
					result <- tc.importErr
				} else {
					status, err := w.chain.WriteBlockAndSetHead(parent, nil, nil, parentState, nil)
					require.NoError(t, err)
					require.Equal(t, core.CanonStatTy, status)
				}
				close(result)
			}
			if tc.parentFirst {
				finishImport()
			}

			childBAL := bal.NewConstructionBlockAccessList()
			childBAL.BalanceChange(1, account, uint256.NewInt(11))
			childList := childBAL.ToEncodingObj()
			childBALHash := childList.Hash()
			childHeader := &types.Header{
				ParentHash:          parent.Hash(),
				Number:              new(big.Int).Add(parent.Number(), common.Big1),
				Time:                parent.Time() + 1,
				Difficulty:          common.Big1,
				BlockAccessListHash: &childBALHash,
			}
			work := &task{block: types.NewBlockWithHeader(childHeader).WithAccessList(childList), miningStartAt: time.Now()}
			done := make(chan error, 1)
			go func() {
				imported, err := w.awaitImportAndCheck(ctx, interrupt)
				if err != nil {
					done <- err
					return
				}
				done <- w.completeCandidate(imported, ctx, work)
			}()
			if !tc.parentFirst {
				select {
				case err := <-done:
					t.Fatalf("candidate finished before parent import result: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
				require.Empty(t, w.taskCh)
				switch {
				case tc.interrupt:
					interrupt <- commitInterruptNewHead
					close(interrupt)
				case tc.exit:
					close(w.exitCh)
				default:
					finishImport()
				}
			}
			select {
			case err := <-done:
				require.ErrorIs(t, err, tc.wantErr)
			case <-time.After(5 * time.Second):
				t.Fatal("candidate did not finish")
			}
			require.Empty(t, w.taskCh)
			if tc.wantErr != nil {
				require.Nil(t, work.state)
				require.False(t, ctx.candidateReady)
				return
			}

			// Before bid comparison the local task must already own the final
			// root and writable state, without having reached the sealing queue.
			expected, err := w.chain.StateAtForkBoundary(parentHeader, childHeader)
			require.NoError(t, err)
			expected.SetBalance(account, uint256.NewInt(11), tracing.BalanceChangeUnspecified)
			wantRoot := expected.IntermediateRoot(config.Rules(childHeader.Number, false, childHeader.Time))
			require.Equal(t, wantRoot, work.block.Root())
			require.NotNil(t, work.state)
			require.True(t, ctx.candidateReady)
			rebuilt := work.state
			env := &environment{parent: ctx, header: childHeader}
			if tc.lateInterrupt {
				interrupt <- commitInterruptNewHead
				require.ErrorIs(t, w.submitCandidate(env, work, interrupt), errBlockInterruptedByNewHead)
				require.Empty(t, w.taskCh)
				return
			}
			require.NoError(t, w.submitCandidate(env, work, interrupt))
			require.False(t, ctx.candidateReady)
			require.Len(t, w.taskCh, 1)
			queued := <-w.taskCh
			require.Same(t, work, queued)
			require.Same(t, rebuilt, queued.state)
			require.Equal(t, wantRoot, queued.block.Root())
			require.Equal(t, childList, queued.block.AccessList())
			require.Equal(t, uint64(11), queued.state.GetBalance(account).Uint64())
			// The same completed task must not reach the sealing queue again.
			require.NoError(t, w.submitCandidate(env, work, interrupt))
			require.Empty(t, w.taskCh)

			status, err := w.chain.WriteBlockAndSetHead(queued.block, queued.receipts, nil, queued.state, nil)
			require.NoError(t, err)
			require.Equal(t, core.CanonStatTy, status)
			stored, err := w.chain.StateAt(wantRoot, childHeader.Number, childHeader.Time)
			require.NoError(t, err)
			require.Equal(t, uint64(11), stored.GetBalance(account).Uint64())
		})
	}
}

// TestCommitWorkOnUnimportedParent compares two builds of the same Parlia
// slot. Only the first build starts before its signed parent is imported.
func TestCommitWorkOnUnimportedParent(t *testing.T) {
	t.Run("Ptolemy", unimportedParentBuildTest{}.run)
	t.Run("PtolemyAndAmsterdam", unimportedParentBuildTest{amsterdam: true}.run)
	t.Run("sealed BidBlock", unimportedParentBuildTest{bidBlock: true}.run)
	t.Run("sealed BidBlock with incorrect BAL", unimportedParentBuildTest{bidBlock: true, invalidBAL: true}.run)
	t.Run("BidBlock after local assembly failure", unimportedParentBuildTest{failAssembly: true}.run)
}

type unimportedParentBuildTest struct {
	amsterdam    bool
	bidBlock     bool
	invalidBAL   bool
	failAssembly bool
}

func (tc unimportedParentBuildTest) run(t *testing.T) {
	t.Helper()
	parentNumber := uint64(1)
	if tc.bidBlock {
		parentNumber++ // Block 1 initializes the system contracts before bidding starts.
	}
	config := *params.ParliaTestChainConfig
	config.Parlia = &params.ParliaConfig{}
	config.HaberTime, config.HaberFixTime, config.BohrTime, config.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.PragueTime, config.LorentzTime, config.MaxwellTime, config.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.OsakaTime, config.MendelTime, config.PasteurTime, config.PtolemyTime = new(uint64), new(uint64), new(uint64), new(uint64)
	if tc.amsterdam {
		config.AmsterdamTime = new(uint64)
	}
	config.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}

	// Bohr genesis with a single validator and a turn length of one.
	extra := make([]byte, 32+1+common.AddressLength+types.BLSPublicKeyLength+1+crypto.SignatureLength)
	extra[32] = 1
	copy(extra[33:], testBankAddress[:])
	extra[len(extra)-crypto.SignatureLength-1] = 1
	contract := common.HexToAddress("0xcafe")
	genesis := &core.Genesis{
		Config:    &config,
		GasLimit:  55_000_000,
		ExtraData: extra,
		Timestamp: 946684800, // Start of the synctest clock (2000-01-01 UTC).
		Alloc: types.GenesisAlloc{
			testUserAddress:              {Balance: testBankFunds},
			params.HistoryStorageAddress: {Code: params.HistoryStorageCode, Nonce: 1},
			// BLOCKHASH(N-1) must look up the signed, still unimported header N.
			contract: {Nonce: 1, Code: []byte{
				byte(vm.PUSH1), byte(parentNumber), byte(vm.BLOCKHASH), byte(vm.PUSH1), 0, byte(vm.SSTORE),
				byte(vm.PUSH1), byte(parentNumber - 1), byte(vm.BLOCKHASH), byte(vm.PUSH1), 1, byte(vm.SSTORE),
			}},
		},
	}
	newChain := func(t *testing.T, cfg *core.BlockChainConfig) (*core.BlockChain, *parlia.Parlia) {
		t.Helper()
		db := rawdb.NewMemoryDatabase()
		t.Cleanup(func() { db.Close() })
		engine := parlia.New(&config, db, nil, genesis.ToBlock().Hash())
		t.Cleanup(func() { engine.Close() })
		chain, err := core.NewBlockChain(db, genesis, engine, cfg)
		require.NoError(t, err)
		t.Cleanup(chain.Stop)
		return chain, engine
	}

	// Pause Core after it publishes the import event, before executing N.
	resume := make(chan struct{})
	cfg := core.DefaultConfig()
	cfg.VmConfig.Tracer = &tracing.Hooks{OnBlockStart: func(ev tracing.BlockEvent) {
		if ev.Block.NumberU64() == parentNumber {
			<-resume
		}
	}}
	chain, engine := newChain(t, cfg)
	signer := types.LatestSigner(&config)
	var systemTxs int
	var failNextSign bool
	engine.Authorize(testBankAddress, func(_ accounts.Account, _ string, data []byte) ([]byte, error) {
		return crypto.Sign(crypto.Keccak256(data), testBankKey)
	}, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
		systemTxs++
		if failNextSign {
			failNextSign = false
			return nil, errors.New("local deposit signing failed")
		}
		return types.SignTx(tx, signer, testBankKey)
	})

	pool, err := txpool.New(testTxPoolConfig.PriceLimit, chain, []txpool.SubPool{legacypool.New(testTxPoolConfig, chain)})
	require.NoError(t, err)
	defer pool.Close()

	// Drive commitWork directly so a head event cannot schedule a second build.
	w := &worker{
		chain:       chain,
		chainConfig: &config,
		engine:      engine,
		coinbase:    testBankAddress,
		config:      &minerconfig.Config{GasCeil: genesis.GasLimit, DelayLeftOver: new(time.Duration)},
		eth:         &testWorkerBackend{chain: chain, txPool: pool},
		tip:         uint256.NewInt(1),
		prefetcher:  core.NewStatePrefetcher(&config, chain.HeadChain()),
		taskCh:      make(chan *task, 2),
	}
	w.running.Store(true)
	seal := func(t *testing.T, work *task) *types.Block {
		t.Helper()
		results := make(chan *types.Block, 1)
		require.NoError(t, engine.Seal(chain, work.block, results, nil))
		select {
		case block := <-results:
			require.NoError(t, engine.VerifyHeader(chain, block.Header()))
			return block
		case <-time.After(5 * time.Second):
			t.Fatal("Parlia did not seal the block")
			return nil
		}
	}

	// Block 1 initializes the system contracts and advances the validator nonce.
	var parent *types.Block
	synctest.Test(t, func(t *testing.T) {
		env, err := w.prepareWork(&generateParams{parent: w.importedParent(chain.CurrentBlock()), coinbase: testBankAddress}, false)
		require.NoError(t, err)
		defer env.discard()
		require.NoError(t, w.commit(env, nil, time.Now()))
		require.Len(t, w.taskCh, 1)
		ordinary := <-w.taskCh
		require.Same(t, env.state, ordinary.state)
		parent = seal(t, ordinary)
	})
	require.NotNil(t, parent)
	require.NotEmpty(t, parent.Transactions())
	require.NotNil(t, parent.Header().BlockAccessListHash)
	require.Equal(t, tc.amsterdam, parent.Header().SlotNumber != nil)

	var bidTask *task
	var ancestors types.Blocks
	if tc.bidBlock {
		ancestors = append(ancestors, parent)
		_, err := chain.InsertChain(ancestors)
		require.NoError(t, err)
		synctest.Test(t, func(t *testing.T) {
			bidTask = tc.winningBidBlockTask(t, w, signer)
			parent = seal(t, bidTask)
		})
		// Keep the task as taskLoop would. Unlike a local build, it has no state.
		w.pendingTasks = map[common.Hash]*task{engine.SealHash(parent.Header()): bidTask}
		w.mux = new(event.TypeMux)
		w.permMgr = NewBidBlockPermissionManager("")
		// Keep both nonces pending until the BidBlock consumes the first one.
		require.NoError(t, pool.Add([]*types.Transaction{parent.Transactions()[0]}, true)[0])
	} else {
		testUnimportedParentBuildScheduling(t, parent, newChain)
	}
	tx := types.MustSignNewTx(testUserKey, signer, &types.LegacyTx{Nonce: parentNumber - 1, To: &contract, Gas: 1_000_000, GasPrice: big.NewInt(params.InitialBaseFee)})
	require.NoError(t, pool.Add([]*types.Transaction{tx}, true)[0])

	// Keep the scheduler on the real clock and the packing rounds on synctest's clock.
	scheduler := startTestScheduler(chain, engine, true, w.pendingTasks)
	defer scheduler.close()
	inserted := make(chan error, 1)
	go func() {
		defer close(inserted)
		if bidTask != nil {
			w.handleBidBlockResult(parent, bidTask)
			return
		}
		_, err := chain.InsertChain(types.Blocks{parent})
		inserted <- err
	}()
	release := sync.OnceFunc(func() { close(resume) })
	defer func() {
		release()
		<-inserted
	}()
	var ctx *parentContext
	select {
	case req := <-scheduler.newWorkCh:
		ctx = req.parent
		require.True(t, ctx.isUnimported())
		require.Equal(t, parent.Hash(), ctx.header.Hash())
	case err := <-inserted:
		t.Fatalf("parent import finished without an event: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("missing parent import event")
	}

	queryCtx := ctx.chain.(consensus.ParentStateReader).ParentQueryContext()
	var child *types.Block
	synctest.Test(t, func(t *testing.T) {
		w.exitCh = make(chan struct{})
		defer w.close()
		defer func() {
			if w.current != nil {
				w.current.discard()
			}
		}()
		// Relay Core's result through a local channel so synctest.Wait can
		// observe commitWork blocked on import without relying on sleeps.
		importResult := ctx.importResult
		result := make(chan error, 1)
		ctx.importResult = result
		before := systemTxs
		failNextSign = tc.failAssembly
		ctx.submitted = make(chan bool, 1)
		// A speculative build must not publish its lane quota before queueing.
		defer paymentLaneQuotaGauge.Update(paymentLaneQuotaGauge.Snapshot().Value())
		paymentLaneQuotaGauge.Update(-1)
		go w.commitWork(&newWorkReq{parent: ctx})
		synctest.Wait()
		require.Equal(t, before+1, systemTxs, "deposit signing must start before parent import")
		require.Nil(t, chain.GetBlock(parent.Hash(), parent.NumberU64()))
		require.Empty(t, w.taskCh, "candidate released before parent import")
		require.Equal(t, int64(-1), paymentLaneQuotaGauge.Snapshot().Value())

		release()
		require.NoError(t, <-inserted)
		err, open := <-importResult
		if tc.invalidBAL {
			require.ErrorIs(t, queryCtx.Err(), context.Canceled)
			require.ErrorContains(t, err, "access list hash mismatch, local:")
			result <- err
			close(result)
			require.False(t, <-ctx.submitted)
			require.Empty(t, w.taskCh)
			require.Equal(t, int64(-1), paymentLaneQuotaGauge.Snapshot().Value())
			require.Equal(t, parent.ParentHash(), chain.CurrentBlock().Hash())
			require.False(t, w.permMgr.IsAllowed(bidTask.bidBlockInfo.builder))
			return
		}
		require.NoError(t, err)
		require.False(t, open)
		require.NoError(t, queryCtx.Err())
		require.Equal(t, parent.Hash(), chain.CurrentBlock().Hash())
		if tc.failAssembly {
			// The same transaction pays exactly as much as the failed local block.
			tc.addBidBlock(t, w, tx)
		}
		close(result)
		require.True(t, <-ctx.submitted) // Allow the virtual clock to advance through the bid window.
		require.Len(t, w.taskCh, 1)
		early := <-w.taskCh
		if tc.failAssembly {
			require.NotNil(t, early.bidBlockInfo)
			require.Equal(t, int64(-1), paymentLaneQuotaGauge.Snapshot().Value())
			child = seal(t, early)
			return
		}
		require.Nil(t, w.current)
		earlyQuota := paymentLaneQuotaGauge.Snapshot().Value()
		require.Equal(t, parent.Hash(), early.state.GetState(contract, common.Hash{}))
		require.Equal(t, parent.ParentHash(), early.state.GetState(contract, common.Hash{31: 1}))

		// Build again before advancing the clock for sealing. Parlia chooses
		// the same millisecond timestamp without overriding either header.
		paymentLaneQuotaGauge.Update(-1)
		w.commitWork(&newWorkReq{})
		require.Len(t, w.taskCh, 1)
		require.Equal(t, int64(w.current.laneBudget().PaymentLaneQuota), paymentLaneQuotaGauge.Snapshot().Value())
		require.Equal(t, earlyQuota, paymentLaneQuotaGauge.Snapshot().Value())
		normal := <-w.taskCh
		require.Len(t, early.block.Transactions(), 2)
		require.Equal(t, tx.Hash(), early.block.Transactions()[0].Hash())
		require.Equal(t, parent.Transactions()[len(parent.Transactions())-1].Nonce()+1, early.block.Transactions()[1].Nonce())
		require.Equal(t, normal.block.Header(), early.block.Header())
		require.Len(t, normal.block.Transactions(), len(early.block.Transactions()))
		for i, tx := range normal.block.Transactions() {
			require.Equal(t, tx.Hash(), early.block.Transactions()[i].Hash(), "transaction %d", i)
		}
		require.Len(t, early.receipts, 2)
		require.Equal(t, normal.receipts, early.receipts)
		require.NotNil(t, early.block.AccessList())
		require.Equal(t, normal.block.AccessList(), early.block.AccessList())

		child = seal(t, early)
		reference := seal(t, normal)
		require.Equal(t, reference.Header(), child.Header())
		want, err := rlp.EncodeToBytes(reference)
		require.NoError(t, err)
		got, err := rlp.EncodeToBytes(child)
		require.NoError(t, err)
		require.Equal(t, want, got)
	})

	if tc.invalidBAL {
		return
	}
	// Replay the signed blocks on a fresh node without the miner's state,
	// signature cache or snapshots. BALs travel separately from block RLP.
	peer, _ := newChain(t, core.DefaultConfig())
	for _, block := range append(ancestors, parent, child) {
		encoded, err := rlp.EncodeToBytes(block)
		require.NoError(t, err)
		var received types.Block
		require.NoError(t, rlp.DecodeBytes(encoded, &received))
		_, err = peer.InsertChain(types.Blocks{received.WithAccessList(block.AccessList())})
		require.NoError(t, err, "import block %d", block.NumberU64())
		require.Equal(t, block.Hash(), peer.CurrentBlock().Hash())
	}
	stored, err := peer.State()
	require.NoError(t, err)
	require.Equal(t, parent.Hash(), stored.GetState(contract, common.Hash{}))
	require.Equal(t, parent.ParentHash(), stored.GetState(contract, common.Hash{31: 1}))
}

func (tc unimportedParentBuildTest) addBidBlock(t *testing.T, w *worker, tx *types.Transaction) *types.Block {
	t.Helper()
	engine := w.engine.(*parlia.Parlia)
	parent := w.importedParent(w.chain.CurrentBlock())
	env, err := w.prepareWork(&generateParams{parent: parent, coinbase: testBankAddress}, false)
	require.NoError(t, err)
	defer env.discard()
	env.state.SetTxContext(tx.Hash(), 0, 1)
	_, err = w.commitTransaction(env, tx)
	require.NoError(t, err)
	if tc.invalidBAL {
		// Commit to a well-formed change that re-execution will not reproduce.
		env.bal.BalanceChange(1, common.Address{0xaa}, uint256.NewInt(1))
	}
	body := &types.Body{Transactions: env.txs, Withdrawals: types.Withdrawals{}}
	block, _, err := engine.FinalizeAndAssembleBidBlock(w.chain, env.header, env.state, body, env.receipts, nil, env.bal)
	require.NoError(t, err)

	w.config.Mev = minerconfig.DefaultMevConfig
	w.config.GasPrice = big.NewInt(1)
	bid := &buildertypes.DecodedBidBlock{
		Builder: testUserAddress, Header: block.Header(), Txs: block.Transactions(), BlockAccessList: block.AccessList(),
	}
	setBidMevInfo(bid.Header, bid.Builder, true)
	sim := &bidSimulator{
		chain: w.chain, chainConfig: w.chainConfig, engine: engine, bidWorker: w,
		bestBidBlock: make(map[common.Hash]*buildertypes.DecodedBidBlock),
	}
	require.NoError(t, sim.preSealVerifyBidBlock(bid))
	require.NoError(t, sim.AddBidBlock(bid.ParentHash(), bid))
	w.bidFetcher = sim
	return block
}

// winningBidBlockTask lets the validator select a private transfer over an empty local block.
func (tc unimportedParentBuildTest) winningBidBlockTask(t *testing.T, w *worker, signer types.Signer) *task {
	t.Helper()
	tx := types.MustSignNewTx(testUserKey, signer, &types.LegacyTx{
		To: &testBankAddress, Value: big.NewInt(1), Gas: 250_000, GasPrice: big.NewInt(params.InitialBaseFee),
	})
	block := tc.addBidBlock(t, w, tx)
	defer func() { w.bidFetcher = nil }() // Only the parent slot has bids.
	require.True(t, w.commitWork(&newWorkReq{parent: w.importedParent(w.chain.CurrentBlock())}))
	require.Len(t, w.taskCh, 1)
	win := <-w.taskCh
	require.NotNil(t, win.bidBlockInfo)
	require.Nil(t, win.state)
	require.NotEqual(t, block.TxHash(), win.block.TxHash())
	require.Equal(t, block.Root(), win.block.Root())
	require.Equal(t, block.AccessList(), win.block.AccessList())
	require.Equal(t, block.Header().BlockAccessListHash, win.block.Header().BlockAccessListHash)
	return win
}

func startTestScheduler(chain *core.BlockChain, engine *parlia.Parlia, enabled bool, pending map[common.Hash]*task) *worker {
	w := &worker{
		config:             &minerconfig.Config{BALParallelBuild: enabled},
		chain:              chain,
		chainConfig:        chain.Config(),
		engine:             engine,
		coinbase:           testBankAddress,
		pendingTasks:       pending,
		startCh:            make(chan struct{}),
		newWorkCh:          make(chan *newWorkReq, 2),
		chainHeadCh:        make(chan core.ChainHeadEvent),
		resubmitIntervalCh: make(chan time.Duration),
		exitCh:             make(chan struct{}),
	}
	w.running.Store(true)
	w.wg.Add(1)
	go w.newWorkLoop(time.Hour)
	// Barrier: the scheduler has subscribed and entered its select loop.
	w.setRecommitInterval(time.Hour)
	return w
}

func testUnimportedParentBuildScheduling(t *testing.T, parent *types.Block, newChain func(*testing.T, *core.BlockChainConfig) (*core.BlockChain, *parlia.Parlia)) {
	t.Helper()
	// Exercise the scheduler with the same signed parent. Control the order
	// in which commitWork reports its result and Core announces the new head.
	for _, tc := range []struct {
		name                          string
		enabled, headFirst, submitted bool
	}{
		{"disabled", false, false, false},
		{"restart", true, false, false},
		{"head before submission", true, true, true},
		{"submission before head", true, false, true},
		{"head before failure", true, true, false},
		{"failure before head", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paused, resume := make(chan struct{}), make(chan struct{})
			cfg := core.DefaultConfig()
			cfg.VmConfig.Tracer = &tracing.Hooks{OnBlockStart: func(tracing.BlockEvent) {
				close(paused)
				<-resume
			}}
			chain, engine := newChain(t, cfg)
			engine.Authorize(testBankAddress, nil, nil)
			w := startTestScheduler(chain, engine, tc.enabled, nil)
			defer w.close()
			imported := make(chan error, 1)
			go func() {
				_, err := chain.InsertChain(types.Blocks{parent})
				imported <- err
				close(imported)
			}()
			release := sync.OnceFunc(func() { close(resume) })
			defer func() {
				release()
				<-imported
			}()
			select {
			case <-paused:
			case err := <-imported:
				t.Fatalf("parent import did not pause: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("import did not start")
			}
			var req *newWorkReq
			if tc.enabled {
				select {
				case req = <-w.newWorkCh:
				case <-time.After(5 * time.Second):
					t.Fatal("no parallel build on the unimported parent")
				}
				require.True(t, req.parent.isUnimported())
				require.Equal(t, parent.Hash(), req.parent.header.Hash())
			}
			if tc.name == "restart" {
				w.start()
				w.setRecommitInterval(time.Hour)
				require.ErrorIs(t, req.parent.chain.(consensus.ParentStateReader).ParentQueryContext().Err(), context.Canceled)
				require.Equal(t, commitInterruptNewHead, <-req.interruptCh)
				return
			}
			release()
			require.NoError(t, <-imported)
			head := core.ChainHeadEvent{Header: chain.CurrentBlock()}
			if tc.headFirst {
				w.chainHeadCh <- head
				w.setRecommitInterval(time.Hour)
				require.Empty(t, req.interruptCh)
				require.Empty(t, w.newWorkCh)
			}
			if req != nil {
				req.parent.submitted <- tc.submitted
				require.Eventually(t, func() bool { return len(req.parent.submitted) == 0 }, time.Second, time.Millisecond)
			}
			if !tc.headFirst {
				w.chainHeadCh <- head
			}
			w.setRecommitInterval(time.Hour)
			if tc.submitted {
				require.Empty(t, req.interruptCh)
			} else {
				require.Len(t, w.newWorkCh, 1)
				require.Nil(t, (<-w.newWorkCh).parent, "expected normal work on the imported head")
			}
			require.Empty(t, w.newWorkCh)
		})
	}
}
