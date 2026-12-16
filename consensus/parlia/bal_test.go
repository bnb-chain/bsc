package parlia

import (
	"bytes"
	"context"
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
	buildertypes "github.com/ethereum/go-ethereum/core/types/builder"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestParliaSystemTransactionBAL(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { testParliaSystemTransactionBAL(t, false) })
	t.Run("migrated", func(t *testing.T) { testParliaSystemTransactionBAL(t, true) })
}

func testParliaSystemTransactionBAL(t *testing.T, migrated bool) {
	config := *params.ParliaTestChainConfig
	config.Parlia = &params.ParliaConfig{}
	config.HaberTime, config.HaberFixTime, config.BohrTime, config.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.PragueTime, config.LorentzTime, config.MaxwellTime, config.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.OsakaTime, config.MendelTime, config.PasteurTime = new(uint64), new(uint64), new(uint64)
	forkTime := uint64(4)
	config.JennerTime, config.AmsterdamTime = &forkTime, &forkTime
	if migrated {
		p := uint64(3)
		config.JennerTime, config.PtolemyIITime = &p, &p
	}
	config.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	validatorContract := common.HexToAddress(systemcontracts.ValidatorContract)
	userKey, err := crypto.ToECDSA(common.LeftPadBytes([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	user := crypto.PubkeyToAddress(userKey.PublicKey)
	recipient := common.HexToAddress("0xcafe")
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	tdb := triedb.NewDatabase(db, nil)
	defer tdb.Close()
	gspec := &core.Genesis{Config: &config, GasLimit: 30_000_000, Alloc: types.GenesisAlloc{
		user:                         {Balance: big.NewInt(2)},
		recipient:                    {Code: []byte{byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0), byte(vm.STOP)}, Balance: big.NewInt(1)},
		consensus.SystemAddress:      {Balance: big.NewInt(100)},
		validatorContract:            {Code: []byte{byte(vm.PUSH1), 1, byte(vm.PUSH1), 0, byte(vm.SSTORE), byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0), byte(vm.STOP)}, Nonce: 1},
		params.HistoryStorageAddress: {Code: params.HistoryStorageCode, Nonce: 1},
	}}
	// BSC forbids using coinbase as a contract. Have the system contract
	// call another delegated EOA. Its EIP-7851 code change must appear at
	// the deposit transaction index, not in post-execution.
	authority := common.HexToAddress("0xabcd")
	oldTarget, newTarget := common.HexToAddress("0xdead"), common.HexToAddress("0xbeef")
	if migrated {
		gspec.Alloc[testAddr] = types.Account{Code: types.AddressToEIP7851Delegation(oldTarget), Balance: new(big.Int)}
		gspec.Alloc[authority] = types.Account{Code: types.AddressToDelegation(oldTarget), Balance: new(big.Int)}
		gspec.Alloc[oldTarget] = types.Account{Code: common.FromHex("0x61beefa7"), Nonce: 1}
		contract := gspec.Alloc[validatorContract]
		contract.Code = append(common.FromHex("0x5f5f5f5f5f61abcd5af150"), contract.Code...) // CALL authority
		gspec.Alloc[validatorContract] = contract
	}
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
	if migrated {
		want.CodeChange(params.FrameTxExpiryVerifier, 0, params.FrameTxExpiryVerifierCode)
		want.NonceChange(params.FrameTxExpiryVerifier, 0, 1)
		require.Equal(t, types.AddressToEIP7851Delegation(newTarget), sdb.GetCode(authority))
		require.Zero(t, sdb.GetPendingDelegation(authority))
		want.CodeChange(authority, 2, types.AddressToEIP7851Delegation(newTarget))
		want.AccountRead(oldTarget)
	}
	want.StorageWrite(0, params.HistoryStorageAddress, common.Hash{31: 1}, parent.Hash())
	want.BalanceChange(1, user, uint256.NewInt(1))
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
	if _, _, err := core.AssembleBlock(engine, chain, types.CopyHeader(header), sdb, &types.Body{}, nil); err == nil {
		t.Fatal("Amsterdam assembly accepted a missing BAL")
	}
	if migrated {
		t.Run("validator eligibility", func(t *testing.T) {
			sealed := types.CopyHeader(header)
			sealed.Extra = make([]byte, extraVanity+extraSeal)
			signature, err := crypto.Sign(types.SealHash(sealed, config.ChainID).Bytes(), testKey)
			require.NoError(t, err)
			copy(sealed.Extra[extraVanity:], signature)
			signer, err := ecrecover(sealed, engine.signatures, config.ChainID)
			require.NoError(t, err)
			require.Equal(t, header.Coinbase, signer)
			require.Equal(t, types.AddressToEIP7851Delegation(oldTarget), sdb.GetCode(signer))

			ordinary := types.MustSignNewTx(testKey, engine.signer, &types.DynamicFeeTx{ChainID: config.ChainID, To: &recipient, Gas: 50000})
			frame := typedSysTx(types.FrameTxType, data)
			for _, candidate := range []*types.Transaction{ordinary, frame} {
				system, err := engine.IsSystemTransaction(candidate, header)
				require.NoError(t, err)
				require.False(t, system)
			}
			require.Error(t, engine.VerifyBidBlockSystemTxs(&buildertypes.DecodedBidBlock{Header: header, Txs: types.Transactions{userTx, frame}}, parent, 1))
			current, err := state.New(parent.Root, state.NewDatabase(tdb, nil))
			require.NoError(t, err)
			ordinaryBlock := block.WithBody(types.Body{Transactions: types.Transactions{ordinary, tx}})
			_, err = core.NewStateProcessor(chain.HeaderChain()).Process(t.Context(), ordinaryBlock, current, nil, nil, vm.Config{}, nil)
			require.ErrorIs(t, err, core.ErrSenderNoEOA)
		})
		t.Run("malformed tail", func(t *testing.T) {
			badNonce := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{Nonce: 1, To: &validatorContract, Gas: msg.GasLimit, Value: tx.Value(), Data: data})
			badData := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{To: &validatorContract, Gas: msg.GasLimit, Value: tx.Value(), Data: append(bytes.Clone(data), 1)})
			wrongSigner := types.MustSignNewTx(userKey, engine.signer, &types.LegacyTx{To: &validatorContract, Gas: msg.GasLimit, Value: tx.Value(), Data: data})
			system, err := engine.IsSystemTransaction(wrongSigner, header)
			require.NoError(t, err)
			require.False(t, system)
			for _, tc := range []struct {
				name   string
				txs    types.Transactions
				reason string
			}{
				{"wrong signer", types.Transactions{userTx, wrongSigner}, "nonce too low"},
				{"wrong nonce", types.Transactions{userTx, badNonce}, "expected tx hash"},
				{"wrong data", types.Transactions{userTx, badData}, "expected tx hash"},
				{"missing", types.Transactions{userTx}, "get none"},
				{"extra", types.Transactions{userTx, tx, tx}, "systemTxs do not match"},
				{"misordered", types.Transactions{tx, userTx}, "after systemTx"},
				{"frame after deposit", types.Transactions{userTx, tx, typedSysTx(types.FrameTxType, data)}, "after systemTx"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					invalid := block.WithAccessList(list).WithBody(types.Body{Transactions: tc.txs})
					for _, serial := range []bool{true, false} {
						current, err := state.New(parent.Root, state.NewDatabase(tdb, nil))
						require.NoError(t, err)
						_, err = core.NewStateProcessor(chain.HeaderChain()).Process(t.Context(), invalid, current, nil, nil, vm.Config{DisableParallelExecution: serial}, nil)
						require.ErrorContains(t, err, tc.reason, "serial=%t", serial)
					}
				})
			}
		})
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
		if migrated && !bytes.Equal(reopened.GetCode(authority), types.AddressToEIP7851Delegation(newTarget)) {
			t.Fatal("NoTries snapshot lost the system callback delegation")
		}
		if root != header.Root || reopened.GetBalance(recipient).Uint64() != 2 || reopened.GetState(validatorContract, common.Hash{}) != (common.Hash{31: 1}) || reopened.GetNonce(testAddr) != 1 {
			t.Fatal("NoTries snapshot lost ordinary or system transaction changes")
		}
	})
	engine.Authorize(testAddr, nil, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
		return types.SignTx(tx, engine.signer, testKey)
	})
	for _, mode := range []string{"mining", "bid"} {
		t.Run(mode, func(t *testing.T) {
			miningState, _ := state.New(parent.Root, state.NewDatabase(tdb, nil))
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
			if mode == "mining" {
				packed, _, err = core.AssembleBlock(engine, chain, miningHeader, miningState, body, []*types.Receipt{receipt}, blockBAL)
			} else {
				packed, _, err = engine.FinalizeAndAssembleBidBlock(chain, miningHeader, miningState, body, []*types.Receipt{receipt}, nil, blockBAL)
			}
			if err != nil {
				t.Fatal(err)
			}
			if migrated && mode == "bid" {
				decoded := &buildertypes.DecodedBidBlock{Header: packed.Header(), Txs: packed.Transactions()}
				require.NoError(t, engine.VerifyBidBlockSystemTxs(decoded, parent, 1))
				signed, err := engine.SignSystemTx(decoded.Txs[1], config.ChainID)
				require.NoError(t, err)
				require.Equal(t, tx.Hash(), signed.Hash())
			}
			if miningState.TxIndex() != len(packed.Transactions()) {
				t.Fatal("post-execution did not follow the packed system transactions")
			}
			if packed.ReceiptHash() != header.ReceiptHash || packed.GasUsed() != header.GasUsed {
				t.Fatal("assembled system transaction receipt or gas differs from import")
			}
			if packed.Root() != header.Root {
				t.Fatal("assembled system transactions differ from imported post-state")
			}
			if packed.AccessList() == nil || packed.AccessList().Hash() != hash || packed.Header().BlockAccessListHash == nil || *packed.Header().BlockAccessListHash != hash {
				t.Fatal("assembled block does not carry the complete BAL and hash")
			}
		})
	}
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
	if !migrated {
		return
	}
	// A non-turn block requires a slash before the deposit. A failed
	// slash is omitted by the producer and its callback must not persist.
	for _, tc := range []struct {
		name                         string
		revert, amsterdam, noDeposit bool
	}{
		{"slash", false, true, false},
		{"reverting slash", true, true, false},
		{"reverting slash no deposit", true, true, true},
		{"P slash", false, false, false},
		{"P reverting slash", true, false, false},
		{"P reverting slash no deposit", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slash := common.HexToAddress(systemcontracts.SlashContract)
			origin, err := state.New(parent.Root, state.NewDatabase(tdb, nil))
			require.NoError(t, err)
			// Only slash should invoke the callback in this fixture.
			origin.SetCode(validatorContract, []byte{byte(vm.STOP)}, tracing.CodeChangeUnspecified)
			code := common.FromHex("0x5f5f5f5f5f61abcd5af15060015f555f5fa0") // CALL, SSTORE and LOG0
			if tc.noDeposit {
				origin.SetBalance(consensus.SystemAddress, new(uint256.Int), tracing.BalanceChangeUnspecified)
			}
			if tc.revert {
				code = append(code, byte(vm.PUSH0), byte(vm.PUSH0), byte(vm.REVERT))
			}
			origin.SetCode(slash, code, tracing.CodeChangeUnspecified)
			prev := types.CopyHeader(parent)
			prev.Root, err = origin.Commit(config.Rules(parent.Number, false, parent.Time), parent.Number.Uint64())
			require.NoError(t, err)
			rawdb.WriteHeader(db, prev)
			spoiled := common.Address{1}
			snap := newSnapshot(config.Parlia, engine.signatures, 1, prev.Hash(), []common.Address{spoiled, testAddr}, nil, nil)
			require.Equal(t, spoiled, snap.inturnValidator())
			engine.recentSnaps.Add(prev.Hash(), snap)
			next := types.CopyHeader(header)
			next.ParentHash, next.Difficulty = prev.Hash(), diffNoTurn
			next.GasUsed, next.BlockAccessListHash, next.Bloom = 0, nil, types.Bloom{}
			if !tc.amsterdam {
				next.Time = 3
			}
			newState := func() *state.StateDB {
				db, err := state.New(prev.Root, state.NewDatabase(tdb, nil))
				require.NoError(t, err)
				return db
			}
			produced := newState()
			evm := vm.NewEVM(core.NewEVMBlockContext(next, chain, nil), produced, &config, vm.Config{})
			defer evm.Release()
			accesses := core.PreExecution(t.Context(), nil, prev, &config, evm, next.Number, next.Time)
			packed, _, err := core.AssembleBlock(engine, chain, next, produced, &types.Body{}, nil, accesses)
			require.NoError(t, err)
			tail := packed.Transactions()
			wantCode := types.AddressToEIP7851Delegation(newTarget)
			if tc.revert {
				if tc.noDeposit {
					require.Empty(t, tail)
				} else {
					require.Len(t, tail, 1)
				}
				if tc.amsterdam {
					for _, acc := range *packed.AccessList() {
						require.NotContains(t, []common.Address{authority, oldTarget, slash}, acc.Address, "omitted slash contaminated the BAL")
					}
				}
				wantCode = types.AddressToDelegation(oldTarget)
			} else {
				require.Len(t, tail, 2)
				require.Equal(t, slash, *tail[0].To())
				payload, err := engine.slashABI.Pack("slash", spoiled)
				require.NoError(t, err)
				require.Equal(t, payload, tail[0].Data())
			}
			require.True(t, produced.GetBalance(consensus.SystemAddress).IsZero())
			if !tc.noDeposit {
				require.Equal(t, validatorContract, *tail[len(tail)-1].To())
				require.Equal(t, uint256.NewInt(100), produced.GetBalance(validatorContract))
			}
			if tc.revert {
				require.Zero(t, produced.GetState(slash, common.Hash{}))
				for _, log := range produced.Logs() {
					require.NotEqual(t, slash, log.Address)
				}
			}
			require.Equal(t, wantCode, produced.GetCode(authority))
			require.Zero(t, produced.GetPendingDelegation(authority))

			events := 0
			hooks := &tracing.Hooks{
				OnStorageChange: func(addr common.Address, _, _, _ common.Hash) {
					if addr == slash {
						events++
					}
				},
				OnLog: func(log *types.Log) {
					if log.Address == slash {
						events++
					}
				},
			}
			cfgs := []vm.Config{{Tracer: hooks}, {DisableParallelExecution: true}}
			if tc.amsterdam {
				cfgs = append(cfgs, vm.Config{})
			}
			for _, cfg := range cfgs {
				events = 0
				current := newState()
				proc := core.NewStateProcessor(chain.HeaderChain())
				result, err := proc.Process(t.Context(), packed, current, nil, nil, cfg, nil)
				require.NoError(t, err)
				require.NoError(t, core.NewBlockValidator(&config, chain).ValidateState(packed, current, result, false))
				require.Equal(t, wantCode, current.GetCode(authority))
				require.Equal(t, uint64(len(tail)), current.GetNonce(testAddr))
				if tc.revert {
					require.Zero(t, current.GetState(slash, common.Hash{}))
					for _, log := range result.Logs {
						require.NotEqual(t, slash, log.Address)
					}
					require.Zero(t, current.GetPendingDelegation(authority))
					require.Zero(t, events, "emitted omitted slash hooks")
				} else {
					if cfg.Tracer != nil {
						require.Equal(t, 2, events, "missing real slash hooks")
					}
					// This deposit has nonce zero and would be valid by itself.
					for _, bad := range []types.Transactions{{tx}, {tx, tail[0]}, {}} {
						_, err = proc.Process(t.Context(), packed.WithBody(types.Body{Transactions: bad}), newState(), nil, nil, cfg, nil)
						require.ErrorContains(t, err, "missing slash transaction")
					}
				}
			}
		})
	}
}
