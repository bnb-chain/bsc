// Copyright 2016 The go-ethereum Authors
// This file is part of go-ethereum.
//
// go-ethereum is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// go-ethereum is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with go-ethereum. If not, see <http://www.gnu.org/licenses/>.

package main

import (
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/ethereum/go-ethereum/params"
)

var customGenesisTests = []struct {
	genesis string
	query   string
	result  string
}{
	// Genesis file with a mostly-empty chain configuration (ensure missing fields work)
	{
		genesis: `{
			"alloc"      : {},
			"coinbase"   : "0x0000000000000000000000000000000000000000",
			"difficulty" : "0x20000",
			"extraData"  : "",
			"gasLimit"   : "0x2fefd8",
			"nonce"      : "0x0000000000001338",
			"mixhash"    : "0x0000000000000000000000000000000000000000000000000000000000000000",
			"parentHash" : "0x0000000000000000000000000000000000000000000000000000000000000000",
			"timestamp"  : "0x00",
			"config": {
				"terminalTotalDifficulty": 0
			}
		}`,
		query:  "eth.getBlock(0).nonce",
		result: "0x0000000000001338",
	},
	// Genesis file with specific chain configurations
	{
		genesis: `{
			"alloc"      : {},
			"coinbase"   : "0x0000000000000000000000000000000000000000",
			"difficulty" : "0x20000",
			"extraData"  : "",
			"gasLimit"   : "0x2fefd8",
			"nonce"      : "0x0000000000001339",
			"mixhash"    : "0x0000000000000000000000000000000000000000000000000000000000000000",
			"parentHash" : "0x0000000000000000000000000000000000000000000000000000000000000000",
			"timestamp"  : "0x00",
			"config"     : {
				"homesteadBlock"                : 42,
				"daoForkBlock"                  : 141,
				"daoForkSupport"                : true,
				"terminalTotalDifficulty": 0
			}
		}`,
		query:  "eth.getBlock(0).nonce",
		result: "0x0000000000001339",
	},
}

// Tests that initializing Geth with a custom genesis block and chain definitions
// work properly.
func TestCustomGenesis(t *testing.T) {
	t.Parallel()
	for i, tt := range customGenesisTests {
		// Create a temporary data directory to use and inspect later
		datadir := t.TempDir()

		// Initialize the data directory with the custom genesis block
		json := filepath.Join(datadir, "genesis.json")
		if err := os.WriteFile(json, []byte(tt.genesis), 0600); err != nil {
			t.Fatalf("test %d: failed to write genesis file: %v", i, err)
		}
		runGeth(t, "--datadir", datadir, "init", json).WaitExit()

		// Query the custom genesis block
		geth := runGeth(t, "--networkid", "1337", "--syncmode=full", "--cache", "16",
			"--datadir", datadir, "--maxpeers", "0", "--port", "0",
			"--nodiscover", "--nat", "none", "--ipcdisable",
			"--exec", tt.query, "console")
		geth.ExpectRegexp(tt.result)
		geth.ExpectExit()
	}
}

func TestLoadConfigJennerOverride(t *testing.T) {
	for _, tc := range []struct {
		name string
		toml string
		set  bool
		want uint64
	}{
		{name: "unset", toml: "[Eth]\n"},
		{name: "zero", toml: "[Eth]\nOverrideJenner = 0\n", set: true},
		{name: "timestamp", toml: "[Eth]\nOverrideJenner = 1800000000\n", set: true, want: 1800000000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tc.toml), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := gethConfig{Eth: ethconfig.Defaults}
			if err := loadConfig(path, &cfg); err != nil {
				t.Fatal(err)
			}
			got := cfg.Eth.OverrideJenner
			if (got != nil) != tc.set {
				t.Fatalf("OverrideJenner set = %t, want %t", got != nil, tc.set)
			}
			if got != nil && *got != tc.want {
				t.Fatalf("OverrideJenner = %d, want %d", *got, tc.want)
			}
		})
	}
}

// TestCustomBackend that the backend selection and detection (leveldb vs pebble) works properly.
func TestCustomBackend(t *testing.T) {
	t.Parallel()
	// Test pebble, but only on 64-bit platforms
	if strconv.IntSize != 64 {
		t.Skip("Custom backends are only available on 64-bit platform")
	}
	genesis := `{
		"alloc"      : {},
		"coinbase"   : "0x0000000000000000000000000000000000000000",
			"difficulty" : "0x20000",
			"extraData"  : "",
			"gasLimit"   : "0x2fefd8",
			"nonce"      : "0x0000000000001338",
			"mixhash"    : "0x0000000000000000000000000000000000000000000000000000000000000000",
			"parentHash" : "0x0000000000000000000000000000000000000000000000000000000000000000",
			"timestamp"  : "0x00",
			"config": {
				"terminalTotalDifficulty": 0
			}
		}`
	type backendTest struct {
		initArgs   []string
		initExpect string
		execArgs   []string
		execExpect string
	}
	testfunc := func(t *testing.T, tt backendTest) error {
		// Create a temporary data directory to use and inspect later
		datadir := t.TempDir()

		// Initialize the data directory with the custom genesis block
		json := filepath.Join(datadir, "genesis.json")
		if err := os.WriteFile(json, []byte(genesis), 0600); err != nil {
			return fmt.Errorf("failed to write genesis file: %v", err)
		}
		{ // Init
			args := append(tt.initArgs, "--datadir", datadir, "init", json)
			geth := runGeth(t, args...)
			geth.ExpectRegexp(tt.initExpect)
			geth.ExpectExit()
		}
		{ // Exec + query
			args := append(tt.execArgs, "--networkid", "1337", "--syncmode=full", "--cache", "16",
				"--datadir", datadir, "--maxpeers", "0", "--port", "0",
				"--nodiscover", "--nat", "none", "--ipcdisable",
				"--exec", "eth.getBlock(0).nonce", "console")
			geth := runGeth(t, args...)
			geth.ExpectRegexp(tt.execExpect)
			geth.ExpectExit()
		}
		return nil
	}
	for i, tt := range []backendTest{
		{ // When not specified, it should default to pebble
			execArgs:   []string{"--db.engine", "pebble"},
			execExpect: "0x0000000000001338",
		},
		{ // Explicit leveldb
			initArgs:   []string{"--db.engine", "leveldb"},
			execArgs:   []string{"--db.engine", "leveldb"},
			execExpect: "0x0000000000001338",
		},
		{ // Explicit leveldb first, then autodiscover
			initArgs:   []string{"--db.engine", "leveldb"},
			execExpect: "0x0000000000001338",
		},
		{ // Explicit pebble
			initArgs:   []string{"--db.engine", "pebble"},
			execArgs:   []string{"--db.engine", "pebble"},
			execExpect: "0x0000000000001338",
		},
		{ // Explicit pebble, then auto-discover
			initArgs:   []string{"--db.engine", "pebble"},
			execExpect: "0x0000000000001338",
		},
		{ // Can't start pebble on top of leveldb
			initArgs:   []string{"--db.engine", "leveldb"},
			execArgs:   []string{"--db.engine", "pebble"},
			execExpect: `Fatal: Failed to register the Ethereum service: db.engine choice was pebble but found pre-existing leveldb database in specified data directory`,
		},
		{ // Can't start leveldb on top of pebble
			initArgs:   []string{"--db.engine", "pebble"},
			execArgs:   []string{"--db.engine", "leveldb"},
			execExpect: `Fatal: Failed to register the Ethereum service: db.engine choice was leveldb but found pre-existing pebble database in specified data directory`,
		},
		{ // Reject invalid backend choice
			initArgs:   []string{"--db.engine", "mssql"},
			initExpect: `Fatal: Invalid choice for db.engine 'mssql', allowed 'leveldb' or 'pebble'`,
			// Since the init fails, this will return the (default) mainnet genesis
			// block nonce
			execExpect: `0x0000000000000000`,
		},
	} {
		if err := testfunc(t, tt); err != nil {
			t.Fatalf("test %d-leveldb: %v", i, err)
		}
	}
}

// TestPtolemyIIOverride checks CLI > TOML > genesis and preserves a zero
// override when exporting the configuration.
func TestPtolemyIIOverride(t *testing.T) {
	dir := t.TempDir()
	ts := *params.BSCChainConfig.JennerTime + 10
	cfg := *params.BSCChainConfig
	cfg.PtolemyIITime = &ts
	genesis := &core.Genesis{Config: &cfg, Alloc: types.GenesisAlloc{}, Difficulty: big.NewInt(1), GasLimit: 30_000_000}
	blob, err := json.Marshal(genesis)
	if err != nil {
		t.Fatal(err)
	}
	genesisFile := filepath.Join(dir, "genesis.json")
	if err := os.WriteFile(genesisFile, blob, 0600); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.toml")
	config := fmt.Sprintf(`[Eth]
OverridePtolemyII = %d
[Node.P2P]
ListenAddr = ""
NoDial = true
NoDiscovery = true
`, ts+1)
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want uint64
	}{
		{"TOML", nil, ts + 1},
		{"CLI", []string{"--override.ptolemyii", strconv.FormatUint(ts+2, 10)}, ts + 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := t.TempDir()
			args := []string{"--config", configFile, "--datadir", data, "init"}
			args = append(args, tc.args...)
			init := runGeth(t, append(args, genesisFile)...)
			init.WaitExit()
			if init.Err != nil {
				t.Fatal(init.Err, init.StderrText())
			}
			dump := runGeth(t, "--datadir", data, "dumpgenesis")
			dump.ExpectRegexp(fmt.Sprintf(`"ptolemyIITime":%d`, tc.want))
			dump.WaitExit()
			if dump.Err != nil {
				t.Fatal(dump.Err, dump.StderrText())
			}
			if tc.name == "CLI" {
				// A full node restart must use the override in the effective chain config.
				restart := runGeth(t, "--datadir", data, "--config", configFile, "--maxpeers=0", "--nat=none",
					"--ipcdisable", "--cache=16", "--syncmode=full", "--override.ptolemyii", strconv.FormatUint(ts+3, 10),
					"--exec", "admin.nodeInfo.protocols.eth.config.ptolemyIITime", "console")
				restart.ExpectRegexp(strconv.FormatUint(ts+3, 10))
				restart.ExpectExit()
			}
		})
	}
	dumpFile := filepath.Join(dir, "dump.toml")
	cmd := runGeth(t, "--config", configFile, "--override.ptolemyii=0", "dumpconfig", dumpFile)
	cmd.WaitExit()
	if cmd.Err != nil {
		t.Fatal(cmd.Err, cmd.StderrText())
	}
	var roundtrip gethConfig
	if err := loadConfig(dumpFile, &roundtrip); err != nil {
		t.Fatal(err)
	}
	if got := roundtrip.Eth.OverridePtolemyII; got == nil || *got != 0 {
		t.Fatalf("dumpconfig lost zero override: %v", got)
	}
}
