// Copyright 2024 The go-ethereum Authors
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

package params

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/params/forks"
)

var bscConfigs = []struct {
	name string
	cfg  *ChainConfig
}{
	{"bsc", BSCChainConfig},
	{"chapel", ChapelChainConfig},
	{"rialto", RialtoChainConfig},
}

func TestBSCForksAreSchedulable(t *testing.T) {
	ts := uint64(1) << 40

	for _, tc := range bscConfigs {
		// Schedule the forks still unset, in order, so the ordering check passes and
		// the blobSchedule check is what is actually exercised. Rialto leaves
		// MendelTime unset, so Pasteur cannot be scheduled there on its own.
		cfg := *tc.cfg
		for _, f := range []*(*uint64){
			&cfg.FermiTime, &cfg.OsakaTime, &cfg.MendelTime, &cfg.PasteurTime,
		} {
			if *f == nil {
				*f = &ts
			}
		}
		if err := cfg.CheckConfigForkOrder(); err != nil {
			t.Errorf("%s: scheduling every shippable fork failed: %v", tc.name, err)
		}
	}
}

// Keep Amsterdam disabled in the BSC network presets until block production
// generates complete BALs.
func TestBSCAmsterdamIsNotScheduled(t *testing.T) {
	for _, tc := range bscConfigs {
		if tc.cfg.AmsterdamTime != nil {
			t.Errorf("%s: Amsterdam is scheduled before BSC BAL block production is ready", tc.name)
		}
	}
}

func TestPtolemyFork(t *testing.T) {
	base := *BSCChainConfig
	base.PtolemyTime = nil
	base.AmsterdamTime = nil
	cfg := base
	number := new(big.Int).SetUint64(100_000_000)
	activation := *cfg.JennerTime + 10
	cfg.PtolemyTime = &activation
	if err := cfg.CheckConfigForkOrder(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.LatestFork(activation - 1); got != forks.Jenner {
		t.Fatalf("fork before activation = %v, want Jenner", got)
	}
	if got := cfg.LatestFork(activation); got != forks.Ptolemy || cfg.Timestamp(got) != cfg.PtolemyTime {
		t.Fatalf("fork at activation = %v, want Ptolemy at %d", got, activation)
	}
	if !cfg.IsOnPtolemy(number, activation-1, activation) || cfg.IsOnPtolemy(number, activation, activation+1) {
		t.Fatal("IsOnPtolemy must identify only the activation block")
	}
	if rules := cfg.Rules(number, false, activation); !rules.IsPtolemy || rules.IsAmsterdam {
		t.Fatalf("activation rules: Ptolemy=%t, Amsterdam=%t", rules.IsPtolemy, rules.IsAmsterdam)
	}
	if err := cfg.CheckCompatible(&base, number.Uint64(), activation); err == nil || err.RewindToTime != activation-1 {
		t.Fatalf("incompatible activation: got %v, want rewind to %d", err, activation-1)
	}
	early := *cfg.JennerTime - 1
	cfg.PtolemyTime = &early
	if err := cfg.CheckConfigForkOrder(); err == nil {
		t.Fatal("Ptolemy must not be scheduled before Jenner")
	}

	ethereum := *MainnetChainConfig
	ethereum.PtolemyTime = &activation
	if ethereum.IsPtolemy(number, activation) || ethereum.CheckConfigForkOrder() == nil {
		t.Fatal("Ethereum must not activate or schedule Ptolemy")
	}
}

func TestHookeFork(t *testing.T) {
	base := *BSCChainConfig
	base.HookeTime = nil
	cfg := base
	activation := *cfg.JennerTime + 10
	cfg.HookeTime = &activation
	number := cfg.LondonBlock

	if err := cfg.CheckConfigForkOrder(); err != nil {
		t.Fatal(err)
	}
	if cfg.Rules(number, false, activation-1).IsHooke ||
		!cfg.Rules(number, false, activation).IsHooke {
		t.Fatal("Hooke must activate independently at its configured timestamp")
	}
	if err := cfg.CheckCompatible(&base, number.Uint64(), activation); err == nil || err.RewindToTime != activation-1 {
		t.Fatalf("incompatible activation: got %v, want rewind to %d", err, activation-1)
	}

	ptolemy := activation + 10
	both := cfg
	both.PtolemyTime = &ptolemy
	if err := both.CheckConfigForkOrder(); err != nil {
		t.Fatal(err)
	}
	if got := both.LatestFork(activation); got != forks.Hooke {
		t.Fatalf("latest fork during Hooke = %v, want Hooke", got)
	}
	if got := both.LatestFork(ptolemy); got != forks.Ptolemy || !both.Rules(number, false, ptolemy).IsHooke {
		t.Fatalf("Ptolemy must retain Hooke rules, latest fork = %v", got)
	}

	for _, jennerTime := range []*uint64{nil, &activation} {
		invalid := cfg
		invalid.JennerTime = jennerTime
		if invalid.IsHooke(number, activation) || invalid.CheckConfigForkOrder() == nil {
			t.Fatal("Hooke must be scheduled after Jenner")
		}
	}

	ethereum := *MainnetChainConfig
	ethereum.HookeTime = &activation
	if ethereum.IsHooke(ethereum.LondonBlock, activation) || ethereum.CheckConfigForkOrder() == nil {
		t.Fatal("Ethereum must not activate or schedule Hooke")
	}
}
