package parlia

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/triedb"
)

// TestFrameMigrationBaseline exercises existing transaction types and the
// Parlia system tail with PtolemyII disabled on both sides of Amsterdam.
func TestFrameMigrationBaseline(t *testing.T) {
	// The pre-migration producer gives both blocks identical transactions
	// and final state. Amsterdam changes gas accounting and the receipts.
	wantTxs := common.HexToHash("0x819a1fdaaa6069ebc0a11ab0a93bbbfcdf87fd6be5e41c4310cbd2b71a57c9e1")
	wantState := common.HexToHash("0xe1e673c2fe33996dee76877a70851403be2663921e5bc29a971fb3182dea591b")
	for _, tc := range []struct {
		name         string
		amsterdam    bool
		wantGas      uint64
		wantReceipts common.Hash
		wantBAL      common.Hash
	}{
		{
			name:         "pre-Amsterdam",
			wantGas:      85_874,
			wantReceipts: common.HexToHash("0x39a220aec0f961e0e165850cb23c9f0bf833bab5e5c94148bdd6c6ab39489707"),
		}, {
			name:         "Amsterdam",
			amsterdam:    true,
			wantGas:      167_794,
			wantReceipts: common.HexToHash("0x01aa3862f7f84fc64f840a7662c48f07133b5c00ff68531789322995d1dc72d9"),
			wantBAL:      common.HexToHash("0xb870111430419d2a0ecef72ececae40cdd031ea8c2e3c3e0e9579e9043c8bb80"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := *params.ParliaTestChainConfig
			config.Parlia = &params.ParliaConfig{}
			config.HaberTime, config.HaberFixTime, config.BohrTime, config.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
			config.PragueTime, config.LorentzTime, config.MaxwellTime, config.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
			config.OsakaTime, config.MendelTime, config.PasteurTime = new(uint64), new(uint64), new(uint64)
			forkTime := uint64(4)
			config.JennerTime = &forkTime
			if tc.amsterdam {
				config.AmsterdamTime = &forkTime
			}
			config.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
			userKey, err := crypto.ToECDSA(common.LeftPadBytes([]byte{1}, 32))
			if err != nil {
				t.Fatal(err)
			}
			user := crypto.PubkeyToAddress(userKey.PublicKey)
			recipient := common.HexToAddress("0xcafe")
			logger := common.HexToAddress("0xbeef")
			reverter := common.HexToAddress("0xbad")
			validator := common.HexToAddress(systemcontracts.ValidatorContract)
			gspec := &core.Genesis{Config: &config, GasLimit: 30_000_000, Alloc: types.GenesisAlloc{
				user:                         {Balance: big.NewInt(2)},
				recipient:                    {Balance: big.NewInt(1)},
				logger:                       {Nonce: 1, Code: common.FromHex("0x60006000a000")}, // LOG0
				reverter:                     {Nonce: 1, Code: common.FromHex("0x60006000fd")},   // REVERT
				consensus.SystemAddress:      {Balance: big.NewInt(100)},
				validator:                    {Nonce: 1, Code: common.FromHex("0x600160005560006000a000")}, // SSTORE, LOG0
				params.HistoryStorageAddress: {Nonce: 1, Code: params.HistoryStorageCode},
			}}
			db := rawdb.NewMemoryDatabase()
			defer db.Close()
			tdb := triedb.NewDatabase(db, nil)
			defer tdb.Close()
			genesis := gspec.MustCommit(db, tdb)
			engine := New(&config, db, nil, genesis.Hash())
			defer engine.Close()
			engine.recentSnaps.Add(genesis.Hash(), newSnapshot(config.Parlia, engine.signatures, 0, genesis.Hash(), []common.Address{testAddr}, nil, nil))
			chain, err := core.NewBlockChain(db, gspec, engine, core.DefaultConfig())
			if err != nil {
				t.Fatal(err)
			}
			defer chain.Stop()

			// Skip block one's system contract initialization, as in TestParliaSystemTransactionBAL.
			parent := genesis.Header()
			parent.Number = big.NewInt(1)
			parent.Coinbase, parent.Difficulty = testAddr, diffInTurn
			rawdb.WriteHeader(db, parent)
			engine.recentSnaps.Add(parent.Hash(), newSnapshot(config.Parlia, engine.signatures, 1, parent.Hash(), []common.Address{testAddr}, nil, nil))
			engine.Authorize(testAddr, nil, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
				return types.SignTx(tx, engine.signer, testKey)
			})
			blocks, _ := core.GenerateChain(&config, types.NewBlockWithHeader(parent), engine, db, 1, func(_ int, b *core.BlockGen) {
				b.SetCoinbase(testAddr)
				signer := b.Signer()
				b.AddTx(types.MustSignNewTx(userKey, signer, &types.LegacyTx{To: &recipient, Gas: 50_000, Value: common.Big1}))
				b.AddTx(types.MustSignNewTx(userKey, signer, &types.AccessListTx{ChainID: config.ChainID, Nonce: 1, To: &logger, Gas: 50_000}))
				b.AddTx(types.MustSignNewTx(userKey, signer, &types.DynamicFeeTx{ChainID: config.ChainID, Nonce: 2, To: &reverter, Gas: 50_000, Value: common.Big1}))
			})
			block := blocks[0]
			txs := block.Transactions()
			if len(txs) != 4 {
				t.Fatalf("got %d transactions, want 3 user transactions and a deposit", len(txs))
			}
			if system, err := engine.IsSystemTransaction(txs[3], block.Header()); err != nil || !system || txs[3].To() == nil || *txs[3].To() != validator {
				t.Fatalf("unexpected system tail %v: %v", txs[3], err)
			}
			if block.TxHash() != wantTxs || block.Root() != wantState || block.GasUsed() != tc.wantGas || block.ReceiptHash() != tc.wantReceipts {
				t.Fatalf("baseline changed: transactions=%s state=%s gas=%d receipts=%s", block.TxHash(), block.Root(), block.GasUsed(), block.ReceiptHash())
			}
			header := block.Header()
			if tc.amsterdam {
				if block.AccessList() == nil || header.BlockAccessListHash == nil || *header.BlockAccessListHash != tc.wantBAL || block.AccessList().Hash() != tc.wantBAL {
					t.Fatalf("unexpected block access list or hash: %v", header.BlockAccessListHash)
				}
				if header.SlotNumber == nil || *header.SlotNumber != block.NumberU64() {
					t.Fatal("unexpected Amsterdam slot number")
				}
			} else if block.AccessList() != nil || header.BlockAccessListHash != nil || header.SlotNumber != nil {
				t.Fatal("unexpected block access list or slot number before Amsterdam")
			}
			// Replay from the same parent, first serially, then with normal
			// execution (parallel when the block has a BAL).
			for pass := range 2 {
				sdb, err := state.New(parent.Root, state.NewDatabase(tdb, nil))
				if err != nil {
					t.Fatal(err)
				}
				result, err := core.NewStateProcessor(chain.HeaderChain()).Process(t.Context(), block, sdb, nil, nil, vm.Config{DisableParallelExecution: pass == 0}, nil)
				if err != nil {
					t.Fatalf("replay %d: %v", pass, err)
				}
				if err := core.NewBlockValidator(&config, chain).ValidateState(block, sdb, result, false); err != nil {
					t.Fatalf("replay %d: %v", pass, err)
				}
				if len(result.Receipts) != len(txs) {
					t.Fatalf("replay %d: got %d receipts, want %d", pass, len(result.Receipts), len(txs))
				}
				for i, status := range []uint64{1, 1, 0, 1} {
					r := result.Receipts[i]
					if r.TxHash != txs[i].Hash() || r.TransactionIndex != uint(i) || r.Status != status {
						t.Fatalf("replay %d: unexpected receipt %d: %+v", pass, i, r)
					}
				}
				if sdb.GetNonce(user) != 3 || sdb.GetBalance(recipient).CmpUint64(2) != 0 || !sdb.GetBalance(reverter).IsZero() || sdb.GetBalance(validator).CmpUint64(100) != 0 {
					t.Fatalf("replay %d: unexpected user or system state", pass)
				}
			}
		})
	}
}
