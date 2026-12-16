package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prysmaticlabs/prysm/v5/crypto/bls"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/triedb"
)

// Public fields only, no keystore passwords or geth binary required.
func seedIdentities(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for i, name := range []string{"sender", "payer", "v1", "v2", "v3", "v4"} {
		root := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Join(root, "keystore"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(root, "keystore", "UTC--test"), map[string]string{"address": fmt.Sprintf("%040x", 65545-i)}); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			continue
		}
		if err := os.MkdirAll(filepath.Join(root, "bls", "keystore"), 0700); err != nil {
			t.Fatal(err)
		}
		key, err := bls.RandKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(root, "bls", "keystore", "keystore-test.json"), map[string]string{"pubkey": fmt.Sprintf("%x", key.PublicKey().Marshal())}); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestProfiles(t *testing.T) {
	dir := seedIdentities(t)
	m, err := identities(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareNetwork(dir, m); err != nil {
		t.Fatal(err)
	}
	if err := writeGenesis(dir, "", m, false, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if params.ParliaTestChainConfig.AmsterdamTime != nil || params.ParliaTestChainConfig.JennerTime != nil {
		t.Fatal("mutated test config")
	}
	var prior common.Hash
	for _, profile := range profiles {
		t.Run(profile, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(dir, profile+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var g core.Genesis
			if err := json.Unmarshal(data, &g); err != nil {
				t.Fatal(err)
			}
			if profile == "ordered" {
				if g.Config.PtolemyIITime == nil || g.Config.AmsterdamTime == nil || *g.Config.AmsterdamTime < *g.Config.PtolemyIITime+240 {
					t.Fatal("invalid fork spacing")
				}
				account := g.Alloc[params.FrameTxExpiryVerifier]
				if account.Balance == nil || account.Balance.Uint64() != 291 || len(account.Code) != 0 || account.Nonce != 0 {
					t.Fatal("unexpected pre-P verifier")
				}
			}
			if g.Config.IsPtolemyII(common.Big0, 0) != (profile == "ptolemy-ii") {
				t.Fatal("wrong PtolemyII schedule")
			}
			if g.Config.ChainID.Uint64() != 81410 || !g.Config.IsPtolemy(common.Big0, 0) || g.Config.IsAmsterdam(common.Big0, 0) != (profile == "a-only") {
				t.Fatal("wrong fork schedule")
			}
			if len(g.ExtraData) != 32+1+4*(20+48)+1+65 || g.ExtraData[32] != 4 || g.ExtraData[len(g.ExtraData)-66] != 1 {
				t.Fatal("invalid Bohr genesis Extra")
			}
			for i, v := range m.Validators {
				off := 33 + i*68
				if i > 0 && bytes.Compare(m.Validators[i-1].Address[:], v.Address[:]) >= 0 {
					t.Fatal("validators not sorted")
				}
				if !bytes.Equal(g.ExtraData[off:off+20], v.Address[:]) || !bytes.Equal(g.ExtraData[off+20:off+68], v.Vote) {
					t.Fatalf("validator %d mismatch", i)
				}
			}
			db := rawdb.NewMemoryDatabase()
			trie := triedb.NewDatabase(db, nil)
			defer trie.Close()
			block, err := g.Commit(db, trie, nil)
			if err != nil {
				t.Fatal(err)
			}
			if block.Hash() == prior || (block.Header().BlockAccessListHash != nil) != (profile == "a-only") {
				t.Fatal("invalid control genesis header")
			}
			prior = block.Hash()
			if err := verify(&g, m); err != nil {
				t.Fatal(err)
			}
			val := common.HexToAddress(systemcontracts.ValidatorContract)
			account := g.Alloc[val]
			account.Storage = nil
			g.Alloc[val] = account
			if err := verify(&g, m); err == nil {
				t.Fatal("missing BLS preallocation passed preflight")
			}
		})
	}
}

func TestDuplicateVoteKey(t *testing.T) {
	dir := seedIdentities(t)
	path := func(node string) string { return filepath.Join(dir, node, "bls", "keystore", "keystore-test.json") }
	data, err := os.ReadFile(path("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("v2"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := identities(dir, false); err == nil {
		t.Fatal("accepted duplicate vote key")
	}
}

func TestFutureP(t *testing.T) {
	dir := seedIdentities(t)
	m, err := identities(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, delay := range []time.Duration{-time.Second, 0, 1500 * time.Millisecond} {
		if err := writeGenesis(dir, "", m, true, delay); err == nil {
			t.Fatalf("accepted fork delay %s", delay)
		}
	}
	const delay = 3 * time.Minute
	earliest := uint64(time.Now().Add(delay).Unix())
	if err := writeGenesis(dir, "", m, true, delay); err != nil {
		t.Fatal(err)
	}
	latest := uint64(time.Now().Add(delay).Unix())
	g, err := readGenesis(dir, "ptolemy-ii")
	if err != nil {
		t.Fatal(err)
	}
	if g.Config.PtolemyIITime == nil || *g.Config.PtolemyIITime < earliest || *g.Config.PtolemyIITime > latest || g.Config.AmsterdamTime != nil {
		t.Fatal("expected future P only")
	}
	ordered, err := readGenesis(dir, "ordered")
	if err != nil {
		t.Fatal(err)
	}
	if ordered.Config.PtolemyIITime == nil || ordered.Config.AmsterdamTime == nil ||
		*ordered.Config.PtolemyIITime != *g.Config.PtolemyIITime || *ordered.Config.AmsterdamTime != *g.Config.PtolemyIITime+240 {
		t.Fatal("inconsistent P or Amsterdam schedule")
	}
	for _, sponsored := range []bool{false, true} {
		factory, wallet, code := deployment(m.Sender, sponsored)
		if !bytes.Equal(g.Alloc[factory].Code, code) || len(g.Alloc[wallet].Code) != 0 || g.Alloc[wallet].Balance.Sign() <= 0 {
			t.Fatal("invalid CREATE2 fixtures")
		}
	}
}
