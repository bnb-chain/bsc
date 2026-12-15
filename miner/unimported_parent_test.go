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
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/legacypool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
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

	ctx, err := w.unimportedParent(core.BlockImportStartedEvent{Block: parent, Ancestor: ancestor})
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
	first, err := w.makeEnv(ctx, child, common.Address{}, nil, false)
	require.NoError(t, err)
	defer first.discard()
	require.Equal(t, uint64(7), first.state.GetBalance(account).Uint64())
	first.state.SetBalance(account, uint256.NewInt(9), tracing.BalanceChangeUnspecified)
	require.Equal(t, ancestor.Hash(), first.evm.Context.GetHash(ancestor.Number.Uint64()))

	second, err := w.makeEnv(ctx, child, common.Address{}, nil, false)
	require.NoError(t, err)
	defer second.discard()
	require.Equal(t, uint64(7), second.state.GetBalance(account).Uint64())
	require.Equal(t, uint64(7), ctx.candidateState.GetBalance(account).Uint64())
}

func TestSealCandidateAfterParentImport(t *testing.T) {
	importFailure := errors.New("parent verification failed")
	for _, tc := range []struct {
		name        string
		parentFirst bool
		wrongRoot   bool
		builderWins bool
		importErr   error
		interrupt   bool
		exit        bool
		wantErr     error
	}{
		{name: "parent finishes first", parentFirst: true},
		{name: "candidate finishes first"},
		{name: "candidate parent root mismatch", parentFirst: true, wrongRoot: true},
		{name: "builder wins", parentFirst: true, builderWins: true},
		{name: "parent import fails", importErr: importFailure, wantErr: importFailure},
		{name: "work is interrupted", interrupt: true, wantErr: errBlockInterruptedByNewHead},
		{name: "worker exits", exit: true, wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, config, ancestor, parentHeader, _ := laneMinerChain(t, false)
			t.Cleanup(w.wg.Wait)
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

			ctx, err := w.unimportedParent(core.BlockImportStartedEvent{Block: parent, Ancestor: ancestor, Result: result})
			require.NoError(t, err)
			if tc.wrongRoot {
				ctx.candidateState.SetBalance(account, uint256.NewInt(8), tracing.BalanceChangeUnspecified)
			}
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
				imported, err := w.awaitCandidateParent(ctx, interrupt)
				if err != nil {
					done <- err
					return
				}
				done <- w.completeCandidate(imported, ctx.candidateState, work)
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
			rebuilt := work.state
			if tc.builderWins {
				// No receiver consumes the check when the local task loses.
				w.wg.Wait()
				require.Len(t, work.parentCheck, 1)
				require.Empty(t, w.taskCh)
				return
			}
			if tc.wrongRoot {
				require.ErrorContains(t, w.submitCandidate(work, interrupt), "candidate parent state root")
				require.Empty(t, w.taskCh)
				return
			}
			require.NoError(t, w.submitCandidate(work, interrupt))
			require.Len(t, w.taskCh, 1)
			queued := <-w.taskCh
			require.Same(t, work, queued)
			require.Same(t, rebuilt, queued.state)
			require.Equal(t, wantRoot, queued.block.Root())
			require.Equal(t, childList, queued.block.AccessList())
			require.Equal(t, uint64(11), queued.state.GetBalance(account).Uint64())
			// The same completed task must not reach the sealing queue again.
			require.NoError(t, w.submitCandidate(work, interrupt))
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
	t.Run("Ptolemy", func(t *testing.T) { testCommitWorkOnUnimportedParent(t, false) })
	t.Run("PtolemyAndAmsterdam", func(t *testing.T) { testCommitWorkOnUnimportedParent(t, true) })
}

func testCommitWorkOnUnimportedParent(t *testing.T, amsterdam bool) {
	t.Helper()
	config := *params.ParliaTestChainConfig
	config.Parlia = &params.ParliaConfig{}
	config.HaberTime, config.HaberFixTime, config.BohrTime, config.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.PragueTime, config.LorentzTime, config.MaxwellTime, config.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.OsakaTime, config.MendelTime, config.PasteurTime, config.PtolemyTime = new(uint64), new(uint64), new(uint64), new(uint64)
	if amsterdam {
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
			// BLOCKHASH(1) uses ParentHash directly. BLOCKHASH(0) must
			// look up the signed, still unimported header at height 1.
			contract: {Nonce: 1, Code: []byte{
				byte(vm.PUSH1), 1, byte(vm.BLOCKHASH), byte(vm.PUSH1), 0, byte(vm.SSTORE),
				byte(vm.PUSH1), 0, byte(vm.BLOCKHASH), byte(vm.PUSH1), 1, byte(vm.SSTORE),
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
		if ev.Block.NumberU64() == 1 {
			<-resume
		}
	}}
	chain, engine := newChain(t, cfg)
	signer := types.LatestSigner(&config)
	var systemTxs int
	engine.Authorize(testBankAddress, func(_ accounts.Account, _ string, data []byte) ([]byte, error) {
		return crypto.Sign(crypto.Keccak256(data), testBankKey)
	}, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
		systemTxs++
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
		_, err = w.commit(env, nil, time.Now())
		require.NoError(t, err)
		require.Len(t, w.taskCh, 1)
		parent = seal(t, <-w.taskCh)
	})
	require.NotNil(t, parent)
	require.NotEmpty(t, parent.Transactions())
	require.NotNil(t, parent.Header().BlockAccessListHash)
	require.Equal(t, amsterdam, parent.Header().SlotNumber != nil)

	testBALParallelBuildScheduling(t, parent, newChain)

	tx := types.MustSignNewTx(testUserKey, signer, &types.LegacyTx{To: &contract, Gas: 1_000_000, GasPrice: big.NewInt(params.InitialBaseFee)})
	require.NoError(t, pool.Add([]*types.Transaction{tx}, true)[0])

	events := make(chan core.BlockImportStartedEvent, 1)
	sub := chain.SubscribeBlockImportStartedEvent(events)
	defer sub.Unsubscribe()
	inserted := make(chan error, 1)
	go func() {
		_, err := chain.InsertChain(types.Blocks{parent})
		inserted <- err
		close(inserted)
	}()
	release := sync.OnceFunc(func() { close(resume) })
	defer func() {
		release()
		<-inserted
	}()
	var event core.BlockImportStartedEvent
	select {
	case event = <-events:
		require.Equal(t, parent.Hash(), event.Block.Hash())
	case err := <-inserted:
		t.Fatalf("parent import finished without an event: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("missing parent import event")
	}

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
		ctx, err := w.unimportedParent(event)
		require.NoError(t, err)
		result := make(chan error)
		ctx.importResult = result
		before := systemTxs
		go w.commitWork(&newWorkReq{parent: ctx})
		synctest.Wait()
		require.Equal(t, before+1, systemTxs, "deposit must be signed before parent import")
		require.Nil(t, chain.GetBlock(parent.Hash(), parent.NumberU64()))
		require.Empty(t, w.taskCh, "candidate released before parent import")

		release()
		require.NoError(t, <-inserted)
		err, open := <-event.Result
		require.NoError(t, err)
		require.False(t, open)
		close(result)
		synctest.Wait()
		require.Len(t, w.taskCh, 1)
		early := <-w.taskCh
		require.Equal(t, parent.Hash(), early.state.GetState(contract, common.Hash{}))
		require.Equal(t, parent.ParentHash(), early.state.GetState(contract, common.Hash{31: 1}))

		// Build again before advancing the clock for sealing. Parlia chooses
		// the same millisecond timestamp without overriding either header.
		w.commitWork(&newWorkReq{parent: w.importedParent(chain.CurrentBlock())})
		require.Len(t, w.taskCh, 1)
		normal := <-w.taskCh
		require.Len(t, early.block.Transactions(), 2)
		require.Equal(t, tx.Hash(), early.block.Transactions()[0].Hash())
		require.Equal(t, uint64(len(parent.Transactions())), early.block.Transactions()[1].Nonce())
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

	// Replay both signed blocks on a fresh node without the miner's state,
	// signature cache or snapshots. BALs travel separately from block RLP.
	peer, _ := newChain(t, core.DefaultConfig())
	for _, block := range []*types.Block{parent, child} {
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

func testBALParallelBuildScheduling(t *testing.T, parent *types.Block, newChain func(*testing.T, *core.BlockChainConfig) (*core.BlockChain, *parlia.Parlia)) {
	t.Helper()
	// Exercise the scheduler with the same signed parent. Control the order
	// in which mainLoop reports its result and Core announces the new head.
	for _, tc := range []struct {
		name                          string
		enabled, headFirst, submitted bool
	}{
		{"disabled", false, false, false},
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
			w := &worker{
				config:             &minerconfig.Config{BALParallelBuild: tc.enabled},
				chain:              chain,
				chainConfig:        chain.Config(),
				engine:             engine,
				coinbase:           testBankAddress,
				newWorkCh:          make(chan *newWorkReq, 2),
				chainHeadCh:        make(chan core.ChainHeadEvent),
				resubmitIntervalCh: make(chan time.Duration),
				exitCh:             make(chan struct{}),
			}
			w.running.Store(true)
			w.wg.Add(1)
			go w.newWorkLoop(time.Hour)
			defer w.close()
			// Barrier: the scheduler has subscribed and entered its select loop.
			w.setRecommitInterval(time.Hour)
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
				req.submitted <- tc.submitted
				require.Eventually(t, func() bool { return len(req.submitted) == 0 }, time.Second, time.Millisecond)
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
