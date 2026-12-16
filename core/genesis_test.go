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
	"testing"

	"github.com/davecgh/go-spew/spew"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/triedb/pathdb"
	"github.com/stretchr/testify/require"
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
		{DefaultBSCGenesisBlock(), params.BSCGenesisHash},
		{DefaultChapelGenesisBlock(), params.ChapelGenesisHash},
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

func TestPtolemyIIOverrideRestart(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	tdb := triedb.NewDatabase(db, triedb.HashDefaults)
	defer tdb.Close()
	genesis := &Genesis{Config: jennerTestChainConfig(0), Timestamp: 10}
	p, a := uint64(20), uint64(30)
	o := &ChainOverrides{OverridePtolemyII: &p, OverrideAmsterdam: &a}
	_, hash, compat, err := SetupGenesisBlockWithOverride(db, tdb, genesis, o, nil)
	if err != nil || compat != nil {
		t.Fatalf("init: %v %v", err, compat)
	}
	if genesis.Config.PtolemyIITime != nil || hash != genesis.ToBlock().Hash() {
		t.Fatal("future override modified the input genesis or its hash")
	}
	for _, overrides := range []*ChainOverrides{nil, o} {
		cfg, got, compat, err := SetupGenesisBlockWithOverride(db, tdb, nil, overrides, nil)
		if err != nil || compat != nil || got != hash {
			t.Fatalf("restart: hash=%s err=%v compat=%v", got, err, compat)
		}
		if cfg.PtolemyIITime == nil || *cfg.PtolemyIITime != p || cfg.AmsterdamTime == nil || *cfg.AmsterdamTime != a {
			t.Fatal("restart lost the stored fork schedule")
		}
	}

	// A future change must be persisted even when restarting without a genesis file.
	next := p + 1
	_, _, compat, err = SetupGenesisBlockWithOverride(db, tdb, nil, &ChainOverrides{OverridePtolemyII: &next}, nil)
	if err != nil || compat != nil {
		t.Fatalf("reschedule: %v %v", err, compat)
	}
	cfg, _, err := LoadChainConfig(db, nil)
	if err != nil || cfg.PtolemyIITime == nil || *cfg.PtolemyIITime != next {
		t.Fatalf("failed to load rescheduled fork: %v", err)
	}

	// Advance the stored header past both proposed times. The original
	// activation must remain available for conflict detection.
	head := &types.Header{Number: big.NewInt(1), ParentHash: hash, Time: next, Difficulty: big.NewInt(1)}
	rawdb.WriteHeader(db, head)
	rawdb.WriteHeadHeaderHash(db, head.Hash())
	_, _, compat, err = SetupGenesisBlockWithOverride(db, tdb, nil, o, nil)
	if err != nil || compat == nil || compat.RewindToTime != p-1 {
		t.Fatalf("conflicting restart: err=%v compat=%v", err, compat)
	}
	for _, invalid := range []uint64{0, a, a + 1} {
		if _, _, _, err := SetupGenesisBlockWithOverride(db, tdb, nil, &ChainOverrides{OverridePtolemyII: &invalid}, nil); err == nil {
			t.Errorf("accepted incompatible override at %d", invalid)
		}
	}
	if stored := rawdb.ReadChainConfig(db, hash); stored.PtolemyIITime == nil || *stored.PtolemyIITime != next {
		t.Fatal("conflicting restart rewrote the stored config")
	}
}

func TestPtolemyIIOverridePreset(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	tdb := triedb.NewDatabase(db, triedb.HashDefaults)
	defer tdb.Close()
	p := *params.BSCChainConfig.JennerTime + 1
	for range 2 {
		cfg, hash, compat, err := SetupGenesisBlockWithOverride(db, tdb, nil, &ChainOverrides{OverridePtolemyII: &p}, nil)
		if err != nil || compat != nil || hash != params.BSCGenesisHash || cfg.PtolemyIITime == nil || *cfg.PtolemyIITime != p {
			t.Fatalf("preset override: hash=%s err=%v compat=%v", hash, err, compat)
		}
		if params.BSCChainConfig.PtolemyIITime != nil {
			t.Fatal("override modified the BSC preset")
		}
	}
}

func TestPtolemyIIExpiryGenesis(t *testing.T) {
	addr := params.FrameTxExpiryVerifier
	for _, tc := range []struct {
		name       string
		activation uint64
		balance    int64
	}{
		{"from zero", 0, 0},
		{"at genesis time", 20, 42},
		{"future", 21, 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &Genesis{Config: jennerTestChainConfig(0), Timestamp: 20}
			g.Config.PtolemyIITime = &tc.activation
			if tc.balance > 0 {
				g.Alloc = types.GenesisAlloc{addr: {Balance: big.NewInt(tc.balance)}}
			}
			db := rawdb.NewMemoryDatabase()
			defer db.Close()
			tdb := triedb.NewDatabase(db, triedb.HashDefaults)
			defer tdb.Close()
			want := g.ToBlock()
			block, err := g.Commit(db, tdb, nil)
			require.NoError(t, err)
			require.Equal(t, want.Hash(), block.Hash())
			require.Empty(t, g.Alloc[addr].Code)
			require.Zero(t, g.Alloc[addr].Nonce)
			stored, err := ReadGenesis(db)
			require.NoError(t, err)
			require.Equal(t, want.Hash(), stored.ToBlock().Hash())
			statedb, err := state.New(block.Root(), state.NewDatabase(tdb, nil))
			require.NoError(t, err)
			var code []byte
			var nonce uint64
			if tc.activation <= g.Timestamp {
				code = params.FrameTxExpiryVerifierCode
				nonce = 1
			}
			account := stored.Alloc[addr]
			require.Equal(t, code, account.Code)
			require.Equal(t, nonce, account.Nonce)
			require.Equal(t, tc.balance, account.Balance.Int64())
			require.Equal(t, code, statedb.GetCode(addr))
			require.Equal(t, nonce, statedb.GetNonce(addr))
			require.Equal(t, tc.balance, statedb.GetBalance(addr).ToBig().Int64())
			_, hash, compat, err := SetupGenesisBlock(db, tdb, g)
			require.NoError(t, err)
			require.Nil(t, compat)
			require.Equal(t, want.Hash(), hash)
		})
	}
}
