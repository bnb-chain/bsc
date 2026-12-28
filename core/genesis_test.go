// Copyright 2017 The go-ethereum Authors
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

package core

import (
	"bytes"
	"encoding/json"
	"math/big"
	"reflect"
	"strings"
	"testing"

	"github.com/davecgh/go-spew/spew"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/triedb/pathdb"
)

func TestSetupGenesis(t *testing.T) {
	testSetupGenesis(t, rawdb.HashScheme)
	testSetupGenesis(t, rawdb.PathScheme)
}

func testSetupGenesis(t *testing.T, scheme string) {
	var (
		customghash = common.HexToHash("0x89c99d90b79719238d2645c7642f2c9295246e80775b38cfd162b696817fbd50")
		customg     = Genesis{
			Config: &params.ChainConfig{HomesteadBlock: big.NewInt(3), Ethash: &params.EthashConfig{}},
			Alloc: types.GenesisAlloc{
				{1}: {Balance: big.NewInt(1), Storage: map[common.Hash]common.Hash{{1}: {1}}},
			},
		}
		oldcustomg = customg
	)
	oldcustomg.Config = &params.ChainConfig{HomesteadBlock: big.NewInt(2), Ethash: &params.EthashConfig{}}

	tests := []struct {
		name           string
		fn             func(ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error)
		wantConfig     *params.ChainConfig
		wantHash       common.Hash
		wantErr        error
		wantCompactErr *params.ConfigCompatError
	}{
		{
			name: "genesis without ChainConfig",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				return SetupGenesisBlock(db, triedb.NewDatabase(db, newDbConfig(scheme)), new(Genesis))
			},
			wantErr: errGenesisNoConfig,
		},
		{
			name: "no block in DB, genesis == nil",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				return SetupGenesisBlock(db, triedb.NewDatabase(db, newDbConfig(scheme)), nil)
			},
			wantHash:   params.BSCGenesisHash,
			wantConfig: params.BSCChainConfig,
		},
		{
			name: "mainnet block in DB, genesis == nil",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				DefaultBSCGenesisBlock().MustCommit(db, triedb.NewDatabase(db, newDbConfig(scheme)))
				return SetupGenesisBlock(db, triedb.NewDatabase(db, newDbConfig(scheme)), nil)
			},
			wantHash:   params.BSCGenesisHash,
			wantConfig: params.BSCChainConfig,
		},
		{
			name: "chapel block in DB, genesis == nil",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				DefaultChapelGenesisBlock().MustCommit(db, triedb.NewDatabase(db, newDbConfig(scheme)))
				return SetupGenesisBlock(db, triedb.NewDatabase(db, newDbConfig(scheme)), nil)
			},
			wantHash:   params.ChapelGenesisHash,
			wantConfig: params.ChapelChainConfig,
		},
		{
			name: "chapel block in DB, genesis == chapel",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				DefaultChapelGenesisBlock().MustCommit(db, triedb.NewDatabase(db, newDbConfig(scheme)))
				return SetupGenesisBlock(db, triedb.NewDatabase(db, newDbConfig(scheme)), DefaultChapelGenesisBlock())
			},
			wantHash:   params.ChapelGenesisHash,
			wantConfig: params.ChapelChainConfig,
		},
		{
			name: "custom block in DB, genesis == nil",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				tdb := triedb.NewDatabase(db, newDbConfig(scheme))
				customg.Commit(db, tdb, nil)
				return SetupGenesisBlock(db, tdb, nil)
			},
			wantHash:   customghash,
			wantConfig: customg.Config,
		},
		{
			name: "custom block in DB, genesis == chapel",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				tdb := triedb.NewDatabase(db, newDbConfig(scheme))
				customg.Commit(db, tdb, nil)
				return SetupGenesisBlock(db, tdb, DefaultChapelGenesisBlock())
			},
			wantErr: &GenesisMismatchError{Stored: customghash, New: params.ChapelGenesisHash},
		},
		{
			name: "compatible config in DB",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				tdb := triedb.NewDatabase(db, newDbConfig(scheme))
				oldcustomg.Commit(db, tdb, nil)
				return SetupGenesisBlock(db, tdb, &customg)
			},
			wantHash:   customghash,
			wantConfig: customg.Config,
		},
		{
			name: "incompatible config in DB",
			fn: func(db ethdb.Database) (*params.ChainConfig, common.Hash, *params.ConfigCompatError, error) {
				// Commit the 'old' genesis block with Homestead transition at #2.
				// Advance to block #4, past the homestead transition block of customg.
				tdb := triedb.NewDatabase(db, newDbConfig(scheme))
				oldcustomg.Commit(db, tdb, nil)

				bc, _ := NewBlockChain(db, &oldcustomg, ethash.NewFullFaker(), DefaultConfig().WithStateScheme(scheme))
				defer bc.Stop()

				_, blocks, _ := GenerateChainWithGenesis(&oldcustomg, ethash.NewFaker(), 4, nil)
				bc.InsertChain(blocks)

				// This should return a compatibility error.
				return SetupGenesisBlock(db, tdb, &customg)
			},
			wantHash:   customghash,
			wantConfig: customg.Config,
			wantCompactErr: &params.ConfigCompatError{
				What:          "Homestead fork block",
				StoredBlock:   big.NewInt(2),
				NewBlock:      big.NewInt(3),
				RewindToBlock: 1,
			},
		},
	}

	for _, test := range tests {
		db := rawdb.NewMemoryDatabase()
		config, hash, compatErr, err := test.fn(db)
		// Check the return values.
		if !reflect.DeepEqual(err, test.wantErr) {
			spew := spew.ConfigState{DisablePointerAddresses: true, DisableCapacities: true}
			t.Errorf("%s: returned error %#v, want %#v", test.name, spew.NewFormatter(err), spew.NewFormatter(test.wantErr))
		}
		if !reflect.DeepEqual(compatErr, test.wantCompactErr) {
			spew := spew.ConfigState{DisablePointerAddresses: true, DisableCapacities: true}
			t.Errorf("%s: returned error %#v, want %#v", test.name, spew.NewFormatter(compatErr), spew.NewFormatter(test.wantCompactErr))
		}
		if !reflect.DeepEqual(config, test.wantConfig) {
			t.Errorf("%s:\nreturned %v\nwant     %v", test.name, config, test.wantConfig)
		}
		if hash != test.wantHash {
			t.Errorf("%s: returned hash %s, want %s", test.name, hash.Hex(), test.wantHash.Hex())
		} else if err == nil {
			// Check database content.
			stored := rawdb.ReadBlock(db, test.wantHash, 0)
			if stored.Hash() != test.wantHash {
				t.Errorf("%s: block in DB has hash %s, want %s", test.name, stored.Hash(), test.wantHash)
			}
		}
	}
}

// TestGenesisHashes checks the congruity of default genesis data to
// corresponding hardcoded genesis hash values.
func TestGenesisHashes(t *testing.T) {
	for i, c := range []struct {
		genesis *Genesis
		want    common.Hash
	}{
		{DefaultGenesisBlock(), params.MainnetGenesisHash},
	} {
		// Test via MustCommit
		db := rawdb.NewMemoryDatabase()
		if have := c.genesis.MustCommit(db, triedb.NewDatabase(db, triedb.HashDefaults)).Hash(); have != c.want {
			t.Errorf("case: %d a), want: %s, got: %s", i, c.want.Hex(), have.Hex())
		}
		// Test via ToBlock
		if have := c.genesis.ToBlock().Hash(); have != c.want {
			t.Errorf("case: %d b), want: %s, got: %s", i, c.want.Hex(), have.Hex())
		}
	}
}

func TestGenesisCommit(t *testing.T) {
	genesis := &Genesis{
		BaseFee: big.NewInt(params.InitialBaseFee),
		Config:  params.TestChainConfig,
		// difficulty is nil
	}

	db := rawdb.NewMemoryDatabase()
	genesisBlock := genesis.MustCommit(db, triedb.NewDatabase(db, triedb.HashDefaults))

	if genesis.Difficulty != nil {
		t.Fatalf("assumption wrong")
	}

	// This value should have been set as default in the ToBlock method.
	if genesisBlock.Difficulty().Cmp(params.GenesisDifficulty) != 0 {
		t.Errorf("assumption wrong: want: %d, got: %v", params.GenesisDifficulty, genesisBlock.Difficulty())
	}

	// Expect the stored total difficulty to be the difficulty of the genesis block.
	stored := rawdb.ReadTd(db, genesisBlock.Hash(), genesisBlock.NumberU64())

	if stored.Cmp(genesisBlock.Difficulty()) != 0 {
		t.Errorf("inequal difficulty; stored: %v, genesisBlock: %v", stored, genesisBlock.Difficulty())
	}
}

func TestReadWriteGenesisAlloc(t *testing.T) {
	var (
		db    = rawdb.NewMemoryDatabase()
		alloc = &types.GenesisAlloc{
			{1}: {Balance: big.NewInt(1), Storage: map[common.Hash]common.Hash{{1}: {1}}},
			{2}: {Balance: big.NewInt(2), Storage: map[common.Hash]common.Hash{{2}: {2}}},
		}
		hash, _ = hashAlloc(alloc, false)
	)
	blob, _ := json.Marshal(alloc)
	rawdb.WriteGenesisStateSpec(db, hash, blob)

	var reload types.GenesisAlloc
	err := reload.UnmarshalJSON(rawdb.ReadGenesisStateSpec(db, hash))
	if err != nil {
		t.Fatalf("Failed to load genesis state %v", err)
	}
	if len(reload) != len(*alloc) {
		t.Fatal("Unexpected genesis allocation")
	}
	for addr, account := range reload {
		want, ok := (*alloc)[addr]
		if !ok {
			t.Fatal("Account is not found")
		}
		if !reflect.DeepEqual(want, account) {
			t.Fatal("Unexpected account")
		}
	}
}

func newDbConfig(scheme string) *triedb.Config {
	if scheme == rawdb.HashScheme {
		return triedb.HashDefaults
	}
	config := *pathdb.Defaults
	config.NoAsyncFlush = true
	return &triedb.Config{PathDB: &config}
}

func TestBinaryGenesisCommit(t *testing.T) {
	var ubtTime uint64 = 0
	ubtConfig := &params.ChainConfig{
		ChainID:                 big.NewInt(1),
		HomesteadBlock:          big.NewInt(0),
		DAOForkBlock:            nil,
		DAOForkSupport:          false,
		EIP150Block:             big.NewInt(0),
		EIP155Block:             big.NewInt(0),
		EIP158Block:             big.NewInt(0),
		ByzantiumBlock:          big.NewInt(0),
		ConstantinopleBlock:     big.NewInt(0),
		PetersburgBlock:         big.NewInt(0),
		IstanbulBlock:           big.NewInt(0),
		MuirGlacierBlock:        big.NewInt(0),
		BerlinBlock:             big.NewInt(0),
		LondonBlock:             big.NewInt(0),
		ArrowGlacierBlock:       big.NewInt(0),
		GrayGlacierBlock:        big.NewInt(0),
		MergeNetsplitBlock:      nil,
		ShanghaiTime:            &ubtTime,
		CancunTime:              &ubtTime,
		PragueTime:              &ubtTime,
		OsakaTime:               &ubtTime,
		UBTTime:                 &ubtTime,
		TerminalTotalDifficulty: big.NewInt(0),
		EnableUBTAtGenesis:      true,
		Ethash:                  nil,
		Clique:                  nil,
		BlobScheduleConfig: &params.BlobScheduleConfig{
			Cancun: params.DefaultCancunBlobConfig,
			Prague: params.DefaultPragueBlobConfig,
		},
	}

	genesis := &Genesis{
		BaseFee:    big.NewInt(params.InitialBaseFee),
		Config:     ubtConfig,
		Timestamp:  ubtTime,
		Difficulty: big.NewInt(0),
		Alloc: types.GenesisAlloc{
			{1}: {Balance: big.NewInt(1), Storage: map[common.Hash]common.Hash{{1}: {1}}},
		},
	}

	expected := common.FromHex("0870fd587c41dc778019de8c5cb3193fe4ef1f417976461952d3712ba39163f5")
	got := genesis.ToBlock().Root().Bytes()
	if !bytes.Equal(got, expected) {
		t.Fatalf("invalid genesis state root, expected %x, got %x", expected, got)
	}

	db := rawdb.NewMemoryDatabase()

	config := *pathdb.Defaults
	config.NoAsyncFlush = true

	triedb := triedb.NewDatabase(db, &triedb.Config{
		IsUBT:             true,
		PathDB:            &config,
		BinTrieGroupDepth: triedb.DefaultBinTrieGroupDepth,
	})
	block := genesis.MustCommit(db, triedb)
	if !bytes.Equal(block.Root().Bytes(), expected) {
		t.Fatalf("invalid genesis state root, expected %x, got %x", expected, block.Root())
	}

	// Test that the trie is a unified binary trie
	if !triedb.IsUBT() {
		t.Fatalf("expected trie to be a unified binary trie")
	}
	vdb := rawdb.NewTable(db, string(rawdb.VerklePrefix))
	if !rawdb.HasAccountTrieNode(vdb, nil) {
		t.Fatal("could not find node")
	}
}

func TestChainOverridesHooke(t *testing.T) {
	config := jennerTestChainConfig(100)
	hookeTime := uint64(200)
	if err := (&ChainOverrides{OverrideHooke: &hookeTime}).apply(config); err != nil {
		t.Fatal(err)
	}
	if config.HookeTime == nil || *config.HookeTime != hookeTime {
		t.Fatalf("HookeTime = %v, want %d", config.HookeTime, hookeTime)
	}
	if err := (&ChainOverrides{OverrideHooke: config.JennerTime}).apply(config); err == nil {
		t.Fatal("apply must reject a Hooke override at Jenner")
	}
}

func TestQuietModeGenesisAllocation(t *testing.T) {
	cfg := *jennerTestChainConfig(0)
	timestamp := uint64(100)
	cfg.PtolemyTime = &timestamp
	account := systemcontracts.QuietModeControllerAddr
	genesis := Genesis{Config: &cfg, Timestamp: timestamp, Alloc: types.GenesisAlloc{account: {Balance: big.NewInt(1)}}}
	if err := genesis.checkQuietModeAllocation(&cfg); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []types.Account{
		{Code: []byte{0x01}},
		{Storage: map[common.Hash]common.Hash{{1}: {2}}},
	} {
		genesis.Alloc[account] = entry
		if genesis.checkQuietModeAllocation(&cfg) == nil {
			t.Error("conflicting controller allocation accepted")
		}
	}
	genesis.Alloc[account] = types.Account{Code: systemcontracts.QuietModeControllerCode(), Storage: map[common.Hash]common.Hash{{1}: {2}}}
	if err := genesis.checkQuietModeAllocation(&cfg); err != nil {
		t.Fatal(err)
	}
	cfg.LondonBlock = big.NewInt(1)
	if genesis.checkQuietModeAllocation(&cfg) == nil {
		t.Fatal("controller installed before London")
	}
	cfg.LondonBlock = common.Big0
	genesis.Timestamp--
	if genesis.checkQuietModeAllocation(&cfg) == nil {
		t.Fatal("controller installed before Ptolemy")
	}
}

func TestQuietModePtolemyAtBlockOne(t *testing.T) {
	for _, tc := range []struct {
		name       string
		genesis    uint64
		activation uint64
	}{
		{"zero", 100, 0},
		{"before genesis", 100, 99},
		{"at genesis", 100, 100},
		{"after genesis", 100, 101},
		{"first second", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := jennerTestChainConfig(0)
			genesis := Genesis{Config: cfg, Timestamp: tc.genesis, Difficulty: big.NewInt(1), Alloc: make(types.GenesisAlloc)}
			db := rawdb.NewMemoryDatabase()
			defer db.Close()
			tdb := triedb.NewDatabase(db, nil)
			defer tdb.Close()
			block := genesis.MustCommit(db, tdb)

			// Scheduling the installation at block one is compatible while the head is genesis.
			cfg.PtolemyTime = &tc.activation
			if _, _, compat, err := SetupGenesisBlock(db, tdb, &genesis); err != nil || compat != nil {
				t.Fatalf("update at genesis: %v %v", compat, err)
			}
			header := block.Header()
			header.Number = big.NewInt(1)
			header.Time++
			header.ParentHash = block.Hash()
			rawdb.WriteHeader(db, header)
			rawdb.WriteHeadHeaderHash(db, header.Hash())
			cfg.PtolemyTime = nil
			_, _, compat, err := SetupGenesisBlock(db, tdb, &genesis)
			if err == nil || !strings.Contains(err.Error(), "requires replay from genesis") || compat != nil {
				t.Fatalf("expected a startup error without automatic rewind: %v %v", compat, err)
			}
			if rawdb.ReadChainConfig(db, block.Hash()).PtolemyTime == nil {
				t.Fatal("updated incompatible schedule before rewind")
			}
		})
	}
}

func TestQuietModeStoredGenesisOverride(t *testing.T) {
	for _, tc := range []struct {
		name             string
		activation       uint64
		conflict, legacy bool
	}{
		{name: "retroactive"},
		{name: "legacy", activation: 1, legacy: true},
		{name: "address conflict", conflict: true},
		{name: "future", activation: 105},
	} {
		t.Run(tc.name, func(t *testing.T) {
			genesis := Genesis{Config: jennerTestChainConfig(0), Timestamp: 100, Difficulty: big.NewInt(1), Alloc: make(types.GenesisAlloc)}
			if tc.conflict {
				genesis.Alloc[systemcontracts.QuietModeControllerAddr] = types.Account{Balance: common.Big0, Code: []byte{0x01}}
			}
			db := rawdb.NewMemoryDatabase()
			defer db.Close()
			tdb := triedb.NewDatabase(db, nil)
			defer tdb.Close()
			block := genesis.MustCommit(db, tdb)
			header := block.Header()
			for n := int64(1); n <= 4; n++ {
				header.ParentHash, header.Number, header.Time = header.Hash(), big.NewInt(n), header.Time+1
				rawdb.WriteHeader(db, header)
				rawdb.WriteCanonicalHash(db, header.Hash(), uint64(n))
			}
			rawdb.WriteHeadHeaderHash(db, header.Hash())

			// Restart with only overrides. Legacy databases lack an allocation.
			if tc.legacy {
				rawdb.WriteGenesisStateSpec(db, block.Hash(), nil)
			}
			override := &ChainOverrides{OverridePtolemy: &tc.activation, OverrideJenner: new(uint64)}
			_, _, compat, err := SetupGenesisBlockWithOverride(db, tdb, nil, override, nil)
			saved := rawdb.ReadChainConfig(db, block.Hash()).PtolemyTime
			if tc.activation > header.Time {
				if err != nil || compat != nil || saved == nil || *saved != tc.activation {
					t.Fatalf("future schedule was not saved: %v %v %v", saved, compat, err)
				}
				return
			}
			want := "requires replay from genesis"
			if tc.conflict {
				want = "already has genesis code or storage"
			}
			if err == nil || !strings.Contains(err.Error(), want) || compat != nil {
				t.Fatalf("expected %q without automatic rewind, got %v %v", want, compat, err)
			}
			if saved != nil || rawdb.ReadHeadHeaderHash(db) != header.Hash() {
				t.Fatal("rejected Ptolemy override changed the stored configuration or head")
			}
		})
	}
}
