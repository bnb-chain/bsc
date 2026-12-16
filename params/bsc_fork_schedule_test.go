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

func TestPtolemyIIFork(t *testing.T) {
	for _, tc := range bscConfigs {
		if tc.cfg.PtolemyIITime != nil {
			t.Errorf("%s: PtolemyII must remain unscheduled", tc.name)
		}
	}
	num := big.NewInt(100_000_000)
	p, a := *BSCChainConfig.JennerTime+10, *BSCChainConfig.JennerTime+20
	for _, tc := range []struct {
		name                 string
		ptolemyII, amsterdam *uint64
		time                 uint64
		wantP, wantA         bool
		fork                 forks.Fork
	}{
		{"neither", nil, nil, a, false, false, forks.Jenner},
		{"Amsterdam only", nil, &a, a, false, true, forks.Amsterdam},
		{"PtolemyII only", &p, nil, a, true, false, forks.PtolemyII},
		{"before PtolemyII", &p, &a, p - 1, false, false, forks.Jenner},
		{"at PtolemyII", &p, &a, p, true, false, forks.PtolemyII},
		{"after PtolemyII", &p, &a, p + 1, true, false, forks.PtolemyII},
		{"before Amsterdam", &p, &a, a - 1, true, false, forks.PtolemyII},
		{"at Amsterdam", &p, &a, a, true, true, forks.Amsterdam},
		{"after Amsterdam", &p, &a, a + 1, true, true, forks.Amsterdam},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := *BSCChainConfig
			cfg.PtolemyIITime, cfg.AmsterdamTime = tc.ptolemyII, tc.amsterdam
			if err := cfg.CheckConfigForkOrder(); err != nil {
				t.Fatal(err)
			}
			r := cfg.Rules(num, false, tc.time)
			if r.IsPtolemy || r.IsPtolemyII != tc.wantP || r.IsAmsterdam != tc.wantA {
				t.Fatalf("Ptolemy=%t, PtolemyII=%t, Amsterdam=%t", r.IsPtolemy, r.IsPtolemyII, r.IsAmsterdam)
			}
			if got := cfg.LatestFork(tc.time); got != tc.fork {
				t.Fatalf("latest fork = %v, want %v", got, tc.fork)
			}
			if cfg.Timestamp(forks.PtolemyII) != tc.ptolemyII || cfg.BlobConfig(tc.fork) != cfg.BlobScheduleConfig.Prague {
				t.Fatal("unexpected PtolemyII timestamp or blob schedule")
			}
		})
	}
}

func TestPtolemyIIForkOrder(t *testing.T) {
	if forks.PtolemyII != forks.Ptolemy+1 || forks.PtolemyII >= forks.BPO1 || forks.PtolemyII.String() != "PtolemyII" {
		t.Fatal("unexpected PtolemyII fork identifier")
	}
	p := *BSCChainConfig.JennerTime + 10
	cfg := *BSCChainConfig
	cfg.PtolemyIITime = &p
	cfg.PtolemyTime = newUint64(p + 1)
	if err := cfg.CheckConfigForkOrder(); err == nil {
		t.Fatal("PtolemyII must not precede Ptolemy")
	}
	cfg.PtolemyTime = &p
	if err := cfg.CheckConfigForkOrder(); err != nil {
		t.Fatalf("Ptolemy and PtolemyII may activate together: %v", err)
	}
	cfg.PtolemyTime = nil
	for _, a := range []uint64{p - 1, p} {
		cfg.AmsterdamTime = &a
		if err := cfg.CheckConfigForkOrder(); err == nil {
			t.Fatalf("accepted Amsterdam at %d with PtolemyII at %d", a, p)
		}
	}
	eth := *MainnetChainConfig
	eth.PtolemyIITime = &p
	if eth.CheckConfigForkOrder() == nil || eth.Rules(big.NewInt(100_000_000), true, p).IsPtolemyII {
		t.Fatal("PtolemyII must require Parlia")
	}
}

func TestPtolemyIITransition(t *testing.T) {
	cfg := *ParliaTestChainConfig
	cfg.HaberTime, cfg.HaberFixTime, cfg.BohrTime, cfg.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.PragueTime, cfg.LorentzTime, cfg.MaxwellTime, cfg.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.OsakaTime, cfg.MendelTime, cfg.PasteurTime, cfg.JennerTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.BlobScheduleConfig = BSCChainConfig.BlobScheduleConfig
	cfg.PtolemyIITime = newUint64(0)
	if err := cfg.CheckConfigForkOrder(); err != nil {
		t.Fatal(err)
	}
	if !cfg.Rules(big.NewInt(0), false, 0).IsPtolemyII || cfg.IsOnPtolemyII(big.NewInt(0), 0, 0) || cfg.IsOnPtolemyII(big.NewInt(1), 0, 1) {
		t.Fatal("genesis activation must not trigger another transition")
	}
	num := big.NewInt(10)
	cfg.PtolemyIITime = newUint64(100)
	for _, tc := range []struct {
		parent, current uint64
		want            bool
	}{
		{98, 99, false},
		{99, 100, true},
		{100, 100, false},
		{100, 101, false},
		{99, 101, true}, // A different branch crosses the same fork after a skipped second.
	} {
		if got := cfg.IsOnPtolemyII(num, tc.parent, tc.current); got != tc.want {
			t.Errorf("transition %d -> %d: got %t, want %t", tc.parent, tc.current, got, tc.want)
		}
	}
}

func TestPtolemyIICompatibility(t *testing.T) {
	stored := *BSCChainConfig
	p := *stored.JennerTime + 10
	stored.PtolemyIITime = &p
	for _, next := range []*uint64{nil, newUint64(p + 1)} {
		cfg := stored
		cfg.PtolemyIITime = next
		if err := stored.CheckCompatible(&cfg, 100_000_000, p-1); err != nil {
			t.Fatalf("future change: %v", err)
		}
		if err := stored.CheckCompatible(&cfg, 100_000_000, p); err == nil || err.What != "PtolemyII fork timestamp" || err.RewindToTime != p-1 {
			t.Fatalf("conflict at activation: got %v, want rewind to %d", err, p-1)
		}
	}
}
