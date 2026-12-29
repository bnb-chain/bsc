package parlia

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestParliaSystemTransactionBAL(t *testing.T) {
	t.Run("PtolemyAndAmsterdam", func(t *testing.T) { testParliaSystemTransactionBAL(t, true) })
	t.Run("Ptolemy", func(t *testing.T) { testParliaSystemTransactionBAL(t, false) })
}

func testParliaSystemTransactionBAL(t *testing.T, amsterdam bool) {
	t.Helper()
	// TODO(BEP-732): Cover cancellation after a parent import failure or reorg at
	// the miner scheduling and sealing boundary.
	config := *params.ParliaTestChainConfig
	config.Parlia = &params.ParliaConfig{}
	config.HaberTime, config.HaberFixTime, config.BohrTime, config.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.PragueTime, config.LorentzTime, config.MaxwellTime, config.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.OsakaTime, config.MendelTime, config.PasteurTime = new(uint64), new(uint64), new(uint64)
	forkTime := uint64(4)
	config.JennerTime, config.PtolemyTime = &forkTime, &forkTime
	if amsterdam {
		config.AmsterdamTime = &forkTime
	}
	config.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	validatorContract := common.HexToAddress(systemcontracts.ValidatorContract)
	userKey, err := crypto.ToECDSA(common.LeftPadBytes([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	user := crypto.PubkeyToAddress(userKey.PublicKey)
	recipient := common.HexToAddress("0xcafe")
	tracerOnly := common.Address{0xca, 0xfa}
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	tdb := triedb.NewDatabase(db, nil)
	defer tdb.Close()
	gspec := &core.Genesis{Config: &config, GasLimit: 30_000_000, Alloc: types.GenesisAlloc{
		user:                         {Balance: big.NewInt(100_002)},
		tracerOnly:                   {Balance: big.NewInt(123)},
		recipient:                    {Code: []byte{byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0), byte(vm.STOP)}, Balance: big.NewInt(1)},
		consensus.SystemAddress:      {Balance: big.NewInt(100)},
		validatorContract:            {Code: []byte{byte(vm.PUSH1), 1, byte(vm.PUSH1), 0, byte(vm.SSTORE), byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0), byte(vm.STOP)}, Nonce: 1},
		params.HistoryStorageAddress: {Code: params.HistoryStorageCode, Nonce: 1},
	}}
	genesis := gspec.MustCommit(db, tdb)
	engine := New(&config, db, nil, genesis.Hash())
	defer engine.Close()
	engine.recentSnaps.Add(genesis.Hash(), newSnapshot(config.Parlia, engine.signatures, 0, genesis.Hash(), []common.Address{testAddr}, nil, nil))
	chain, err := core.NewBlockChain(db, gspec, engine, core.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Stop()

	// Start after block one's contract-initialization transactions. The parent
	// uses the committed prestate, and its snapshot supplies the validator set.
	parent := genesis.Header()
	parent.Number = big.NewInt(1)
	parent.Coinbase, parent.Difficulty = testAddr, diffInTurn
	rawdb.WriteHeader(db, parent)
	engine.recentSnaps.Add(parent.Hash(), newSnapshot(config.Parlia, engine.signatures, 1, parent.Hash(), []common.Address{testAddr}, nil, nil))
	header := &types.Header{ParentHash: parent.Hash(), Number: big.NewInt(2), Time: 5, Difficulty: diffInTurn, Coinbase: testAddr, GasLimit: 30_000_000, BaseFee: common.Big0}
	header.ExcessBlobGas, header.BlobGasUsed = new(uint64), new(uint64)
	data, err := engine.validatorSetABI.Pack("deposit", testAddr)
	if err != nil {
		t.Fatal(err)
	}
	msg := engine.getSystemMessage(testAddr, validatorContract, data, big.NewInt(100))
	tx := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{To: &validatorContract, Gas: msg.GasLimit, GasPrice: common.Big0, Value: big.NewInt(100), Data: data})
	userTx := types.MustSignNewTx(userKey, engine.signer, &types.LegacyTx{To: &recipient, Gas: 30_000, GasPrice: common.Big0, Value: common.Big1})
	body := types.Body{Transactions: []*types.Transaction{userTx, tx}}
	block := types.NewBlockWithHeader(header).WithBody(body)
	sdb, err := state.New(parent.Root, state.NewDatabase(tdb, nil))
	if err != nil {
		t.Fatal(err)
	}
	res, err := core.NewStateProcessor(chain.HeaderChain()).Process(context.Background(), block, sdb, nil, nil, vm.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Receipts) != 2 || res.Receipts[1].TransactionIndex != 1 || res.Receipts[1].TxHash != tx.Hash() || res.GasUsed == 0 {
		t.Fatalf("unexpected system transaction result: %+v", res)
	}
	want := bal.NewConstructionBlockAccessList()
	want.CodeChange(vm.CAS20ActivationRegistryAddress, 0, vm.CAS20MarkerCode)
	want.CodeChange(vm.CAS20PolicyRegistryAddress, 0, vm.CAS20MarkerCode)
	want.StorageWrite(0, params.HistoryStorageAddress, common.Hash{31: 1}, parent.Hash())
	want.BalanceChange(1, user, uint256.NewInt(100_001))
	want.NonceChange(user, 1, 1)
	want.BalanceChange(1, recipient, uint256.NewInt(2))
	want.BalanceChange(2, consensus.SystemAddress, common.U2560)
	want.NonceChange(testAddr, 2, 1)
	want.BalanceChange(2, validatorContract, uint256.NewInt(100))
	want.StorageWrite(2, validatorContract, common.Hash{}, common.Hash{31: 1})
	list := want.ToEncodingObj()
	replayed, _ := state.New(parent.Root, state.NewDatabase(tdb, nil))
	if err := replayed.ApplyBlockAccessList(list); err != nil {
		t.Fatal(err)
	}
	header.Root = replayed.IntermediateRoot(config.Rules(header.Number, false, header.Time))
	header.GasUsed = res.GasUsed
	header.ReceiptHash = types.DeriveSha(res.Receipts, trie.NewStackTrie(nil))
	header.Bloom = types.MergeBloom(res.Receipts)
	hash := list.Hash()
	header.BlockAccessListHash = &hash
	block = types.NewBlockWithHeader(header).WithBody(body)
	if err := core.NewBlockValidator(&config, chain).ValidateState(block, sdb, res, false); err != nil {
		t.Fatalf("Parlia execution differs from the expected BAL and post-state: %v", err)
	}
	t.Run("tracer", func(t *testing.T) {
		statedb, err := state.New(parent.Root, state.NewDatabase(tdb, nil))
		if err != nil {
			t.Fatal(err)
		}
		var view tracing.StateDB
		var reads int
		hooks := &tracing.Hooks{
			OnTxStart: func(v *tracing.VMContext, candidate *types.Transaction, _ common.Address) {
				view = nil
				if candidate.Hash() == tx.Hash() {
					view = v.StateDB
				}
			},
			// The system transaction starts recording BAL accesses before entering the call.
			OnEnter: func(depth int, _ byte, _ common.Address, to common.Address, _ []byte, _ uint64, _ *big.Int) {
				if depth == 0 && view != nil && to == validatorContract {
					reads++
					if got := view.GetBalance(tracerOnly).Uint64(); got != 123 {
						t.Fatalf("unexpected tracer balance %d", got)
					}
				}
			},
		}
		traced, err := core.NewStateProcessor(chain.HeaderChain()).Process(context.Background(), block.WithAccessList(list), statedb, nil, nil, vm.Config{Tracer: hooks}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if reads != 1 {
			t.Fatalf("tracer reads: got %d, want 1", reads)
		}
		if err := core.NewBlockValidator(&config, chain).ValidateState(block, statedb, traced, false); err != nil {
			t.Fatal(err)
		}
	})
	if _, _, err := core.AssembleBlock(engine, chain, types.CopyHeader(header), sdb, &types.Body{}, nil); err == nil {
		t.Fatal("Parlia assembly accepted a missing BAL")
	}
	t.Run("parallel", func(t *testing.T) {
		statedb, _ := state.New(parent.Root, state.NewDatabase(tdb, nil))
		block := block.WithAccessList(list)
		result, err := core.NewStateProcessor(chain.HeaderChain()).Process(context.Background(), block, statedb, nil, nil, vm.Config{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := core.NewBlockValidator(&config, chain).ValidateState(block, statedb, result, false); err != nil {
			t.Fatalf("parallel execution differs from serial BAL or state: %v", err)
		}
		if len(result.Logs) != len(res.Logs) || result.Receipts[1].TransactionIndex != 1 {
			t.Fatal("parallel logs or receipt count/index differs from serial execution")
		}
		for i, lg := range result.Logs {
			if lg.Index != uint(i) || lg.TxIndex != res.Logs[i].TxIndex {
				t.Fatalf("log %d: unexpected indices %d/%d", i, lg.Index, lg.TxIndex)
			}
		}
		invalid := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{To: &validatorContract, Gas: msg.GasLimit, GasPrice: common.Big0, Value: big.NewInt(99), Data: data})
		block = block.WithBody(types.Body{Transactions: []*types.Transaction{userTx, invalid}})
		statedb, _ = state.New(parent.Root, state.NewDatabase(tdb, nil))
		if _, err := core.NewStateProcessor(chain.HeaderChain()).Process(context.Background(), block, statedb, nil, nil, vm.Config{}, nil); err == nil || !strings.Contains(err.Error(), "expected tx hash") {
			t.Fatalf("parallel execution bypassed Parlia system transaction validation: %v", err)
		}
	})
	if !amsterdam {
		t.Run("gas reservation", func(t *testing.T) {
			header := types.CopyHeader(header)
			// Both transactions fit individually and use less than 50,000 gas
			// together, but the second cannot reserve 30,000 after the first.
			header.GasLimit = 50_000
			second := types.MustSignNewTx(userKey, engine.signer, &types.LegacyTx{
				Nonce: 1, To: &recipient, Gas: 30_000, GasPrice: common.Big0,
			})
			block := types.NewBlockWithHeader(header).WithBody(types.Body{Transactions: []*types.Transaction{userTx, second}})
			for _, candidate := range []*types.Block{block, block.WithAccessList(list)} {
				sdb, err := state.New(parent.Root, state.NewDatabase(tdb, nil))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := core.NewStateProcessor(chain.HeaderChain()).Process(context.Background(), candidate, sdb, nil, nil, vm.Config{}, nil); !errors.Is(err, core.ErrGasLimitReached) {
					t.Fatalf("expected gas reservation error, got %v", err)
				}
			}
		})
	}
	t.Run("parallel-notries", func(t *testing.T) {
		tdbConfig := *triedb.HashDefaults
		tdbConfig.NoTries = true
		fastTries := triedb.NewDatabase(db, &tdbConfig)
		defer fastTries.Close()
		fastDB := state.NewMPTDatabase(fastTries, nil).WithSnapshot(chain.Snapshots())
		statedb, err := state.New(parent.Root, fastDB)
		if err != nil {
			t.Fatal(err)
		}
		statedb.SetExpectedStateRoot(header.Root)
		block := block.WithAccessList(list)
		result, err := core.NewStateProcessor(chain.HeaderChain()).Process(context.Background(), block, statedb, nil, nil, vm.Config{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := core.NewBlockValidator(&config, chain).ValidateState(block, statedb, result, false); err != nil {
			t.Fatal(err)
		}
		root, err := statedb.Commit(config.Rules(header.Number, false, header.Time), header.Number.Uint64())
		if err != nil {
			t.Fatal(err)
		}
		reopened, err := state.New(root, fastDB)
		if err != nil {
			t.Fatal(err)
		}
		if root != header.Root || reopened.GetBalance(recipient).Uint64() != 2 || reopened.GetState(validatorContract, common.Hash{}) != (common.Hash{31: 1}) || reopened.GetNonce(testAddr) != 1 {
			t.Fatal("NoTries snapshot lost ordinary or system transaction changes")
		}
	})
	engine.Authorize(testAddr, nil, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
		return types.SignTx(tx, engine.signer, testKey)
	})
	for _, mode := range []string{"mining", "bid", "deferred-root"} {
		t.Run(mode, func(t *testing.T) {
			parentState, _ := state.New(parent.Root, state.NewDatabase(tdb, nil))
			miningState := parentState.Copy()
			miningHeader := types.CopyHeader(header)
			miningHeader.GasUsed, miningHeader.BlockAccessListHash = 0, nil
			evm := vm.NewEVM(core.NewEVMBlockContext(miningHeader, chain, nil), miningState, &config, vm.Config{})
			defer evm.Release()
			blockBAL := core.PreExecution(context.Background(), nil, parent, &config, evm, header.Number, header.Time)
			miningState.SetTxContext(userTx.Hash(), 0, 1)
			gp := core.NewGasPool(header.GasLimit)
			receipt, txBAL, err := core.ApplyTransaction(context.Background(), evm, gp, miningState, miningHeader, userTx)
			if err != nil {
				t.Fatal(err)
			}
			blockBAL.Merge(txBAL)
			miningHeader.GasUsed = gp.Used()
			body := &types.Body{Transactions: []*types.Transaction{userTx}}
			var packed *types.Block
			switch mode {
			case "mining":
				packed, _, err = core.AssembleBlock(engine, chain, miningHeader, miningState, body, []*types.Receipt{receipt}, blockBAL)
			case "bid":
				packed, _, err = engine.FinalizeAndAssembleBidBlock(chain, miningHeader, miningState, body, []*types.Receipt{receipt}, nil, blockBAL)
			case "deferred-root":
				view := core.NewUnimportedHeaderChain(chain, types.NewBlockWithHeader(parent)).WithParentState(t.Context(), parentState)
				packed, _, err = engine.FinalizeAndAssembleWithoutStateRoot(view, miningHeader, miningState, body, []*types.Receipt{receipt}, nil, blockBAL)
			}
			if err != nil {
				t.Fatal(err)
			}
			if miningState.TxIndex() != len(packed.Transactions()) {
				t.Fatal("post-execution did not follow the packed system transactions")
			}
			if mode == "deferred-root" {
				txRoot := types.DeriveSha(block.Transactions(), trie.NewStackTrie(nil))
				if packed.Root() != (common.Hash{}) || packed.TxHash() != txRoot || packed.ReceiptHash() != header.ReceiptHash || packed.GasUsed() != header.GasUsed {
					t.Fatal("deferred assembly must preserve execution results and leave the state root empty")
				}
			} else if packed.Root() != header.Root {
				t.Fatal("assembled system transactions differ from imported post-state")
			}
			if packed.AccessList() == nil || packed.AccessList().Hash() != hash || packed.Header().BlockAccessListHash == nil || *packed.Header().BlockAccessListHash != hash {
				t.Fatal("assembled block does not carry the complete BAL and hash")
			}
		})
	}

	t.Run("unimported-parent", func(t *testing.T) {
		ctx := context.Background()
		// Populate the fields preceding the BAL hash so N's header survives an RLP round trip.
		h := types.CopyHeader(header)
		h.ParentBeaconRoot = new(common.Hash)
		h.RequestsHash = &types.EmptyRequestsHash
		if amsterdam {
			slot := h.Number.Uint64()
			h.SlotNumber = &slot
		}
		parentBody := body
		parentBody.Withdrawals = types.Withdrawals{}
		unimported := types.NewBlock(h, &parentBody, res.Receipts, trie.NewStackTrie(nil)).WithAccessList(list)
		require.Nil(t, chain.GetBlock(unimported.Hash(), unimported.NumberU64()))
		engine.recentSnaps.Add(unimported.Hash(), newSnapshot(config.Parlia, engine.signatures, unimported.NumberU64(), unimported.Hash(), []common.Address{testAddr}, nil, nil))
		overlay, err := chain.StateFromBAL(parent, unimported.Header(), unimported.AccessList())
		require.NoError(t, err)
		candidateChain := core.NewUnimportedHeaderChain(chain, unimported).WithParentState(t.Context(), overlay)
		_, ok := candidateChain.CandidateParentState(parent.Hash())
		require.False(t, ok)
		err = engine.Finalize(candidateChain, h, overlay, &types.Body{}, nil, nil, nil, nil)
		require.ErrorIs(t, err, errCandidateViewInFinalize)
		// A different parent must not silently fall back to the imported state.
		_, err = engine.getMaxElectedValidators(buildQueryParent(candidateChain, parent))
		require.ErrorIs(t, err, ErrParentNotImported)

		childHeader := &types.Header{
			ParentHash:    unimported.Hash(),
			Number:        big.NewInt(3),
			Time:          6,
			Difficulty:    diffInTurn,
			Coinbase:      testAddr,
			GasLimit:      header.GasLimit,
			BaseFee:       common.Big0,
			BlobGasUsed:   new(uint64),
			ExcessBlobGas: new(uint64),
		}
		// The nonce depends on N and the transaction fee triggers deposit in N+1.
		childTx := types.MustSignNewTx(userKey, engine.signer, &types.LegacyTx{
			Nonce: 1, To: &recipient, Gas: 30_000, GasPrice: common.Big1, Value: common.Big1,
		})
		build := func(view consensus.ChainReader, statedb *state.StateDB, deferRoot bool) (*types.Block, []*types.Receipt) {
			t.Helper()
			child := types.CopyHeader(childHeader)
			parent := view.GetBlock(child.ParentHash, child.Number.Uint64()-1)
			require.NotNil(t, parent)
			cx := chainContext{ChainHeaderReader: view, parlia: engine}
			blockContext := core.NewEVMBlockContext(child, cx, nil)
			require.Equal(t, parent.ParentHash(), blockContext.GetHash(parent.NumberU64()-1))
			evm := vm.NewEVM(blockContext, statedb, &config, vm.Config{})
			defer evm.Release()
			blockBAL := core.PreExecution(ctx, nil, parent.Header(), &config, evm, child.Number, child.Time)
			statedb.SetTxContext(childTx.Hash(), 0, 1)
			gp := core.NewGasPool(child.GasLimit)
			receipt, txBAL, err := core.ApplyTransaction(ctx, evm, gp, statedb, child, childTx)
			require.NoError(t, err)
			require.Equal(t, types.ReceiptStatusSuccessful, receipt.Status)
			blockBAL.Merge(txBAL)
			child.GasUsed = gp.Used()
			body := &types.Body{Transactions: []*types.Transaction{childTx}}
			receipts := []*types.Receipt{receipt}
			var packed *types.Block
			if deferRoot {
				packed, receipts, err = engine.FinalizeAndAssembleWithoutStateRoot(view, child, statedb, body, receipts, nil, blockBAL)
			} else {
				packed, receipts, err = core.AssembleBlock(engine, view, child, statedb, body, receipts, blockBAL)
			}
			require.NoError(t, err)
			require.Len(t, packed.Transactions(), 2, "expected a user transaction and a deposit")
			return packed, receipts
		}

		childState, ok := candidateChain.CandidateParentState(unimported.Hash())
		require.True(t, ok)
		require.NotSame(t, overlay, childState)
		early, earlyReceipts := build(candidateChain, childState, true)
		require.Equal(t, common.Hash{}, early.Root())
		require.Nil(t, chain.GetBlock(unimported.Hash(), unimported.NumberU64()))

		// Import N by independently executing its body through the serial
		// processor, validating the results and persisting the state.
		rawdb.WriteTd(db, parent.Hash(), parent.Number.Uint64(), parent.Difficulty)
		_, err = chain.ProcessBlock(ctx, parent.Root, unimported.WithAccessListUnsafe(nil), core.ExecuteConfig{WriteState: true})
		require.NoError(t, err)
		imported := chain.GetBlock(unimported.Hash(), unimported.NumberU64())
		require.NotNil(t, imported)
		require.True(t, chain.HasState(imported.Root()))
		parentRules := config.Rules(imported.Number(), false, imported.Time())
		require.Equal(t, imported.Root(), overlay.IntermediateRoot(parentRules))
		require.NoError(t, overlay.Error())

		completed := early.Header()
		rebuilt, err := chain.StateFromBAL(imported.Header(), completed, early.AccessList())
		require.NoError(t, err)
		childRules := config.Rules(completed.Number, false, completed.Time)
		completed.Root = rebuilt.IntermediateRoot(childRules)
		require.NoError(t, rebuilt.Error())
		early = early.WithSeal(completed)

		importedState, err := chain.StateAtForkBoundary(imported.Header(), childHeader)
		require.NoError(t, err)
		normal, normalReceipts := build(chain, importedState, false)
		require.Equal(t, normal.Header(), early.Header())
		require.Equal(t, normalReceipts, earlyReceipts)
		require.Equal(t, normal.AccessList(), early.AccessList())
		normalRLP, err := rlp.EncodeToBytes(normal)
		require.NoError(t, err)
		earlyRLP, err := rlp.EncodeToBytes(early)
		require.NoError(t, err)
		require.Equal(t, normalRLP, earlyRLP)
	})

	t.Run("chain-maker", func(t *testing.T) {
		blocks, _ := core.GenerateChain(&config, types.NewBlockWithHeader(parent), engine, db, 1, func(_ int, b *core.BlockGen) {
			b.SetCoinbase(testAddr)
			b.AddTx(userTx)
		})
		statedb, _ := state.New(parent.Root, state.NewDatabase(tdb, nil))
		result, err := core.NewStateProcessor(chain.HeaderChain()).Process(context.Background(), blocks[0], statedb, nil, nil, vm.Config{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := core.NewBlockValidator(&config, chain).ValidateState(blocks[0], statedb, result, false); err != nil {
			t.Fatalf("generated block differs from imported BAL or state: %v", err)
		}
	})
}
