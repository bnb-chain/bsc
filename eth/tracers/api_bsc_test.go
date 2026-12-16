package tracers

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/internal/ethapi"
	"github.com/ethereum/go-ethereum/internal/ethapi/override"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
)

func TestTraceCallBSCBlockOverride(t *testing.T) {
	account := newAccounts(1)[0]
	config := *params.ParliaTestChainConfig
	config.ShanghaiTime = nil
	config.KeplerTime = nil
	config.FeynmanTime = nil
	config.FeynmanFixTime = nil
	config.CancunTime = nil
	config.BlobScheduleConfig = nil
	backend := newTestBackend(t, 1, &core.Genesis{
		Config: &config,
		Alloc:  types.GenesisAlloc{account.addr: {Balance: big.NewInt(params.Ether)}},
	}, func(i int, b *core.BlockGen) {})
	defer backend.teardown()

	bad := common.BigToHash(big.NewInt(1000))
	blockNumber := rpc.BlockNumberOrHashWithNumber(rpc.LatestBlockNumber)
	_, err := NewAPI(backend).TraceCall(context.Background(), ethapi.TransactionArgs{
		From: &account.addr,
		To:   &account.addr,
	}, &blockNumber, &TraceCallConfig{
		BlockOverrides: &override.BlockOverrides{PrevRandao: &bad},
	})
	if err == nil {
		t.Fatal("BSC TraceCall accepted an invalid millisecond remainder")
	}
	if !strings.Contains(err.Error(), "prevRandao") {
		t.Fatalf("unexpected block override error: %v", err)
	}
}

func TestPtolemyIITraceOverride(t *testing.T) {
	cfg := *params.BSCChainConfig
	p, a := *cfg.JennerTime+10, *cfg.JennerTime+20
	cfg.AmsterdamTime = &a
	replay, canonical := overrideConfig(&cfg, &params.ChainConfig{PtolemyIITime: &p})
	if canonical || cfg.PtolemyIITime != nil {
		t.Fatal("trace override changed the canonical fork schedule")
	}
	num := big.NewInt(100_000_000)
	if replay.IsPtolemyII(num, p-1) || !replay.IsPtolemyII(num, p) || replay.IsAmsterdam(num, p) || !replay.IsAmsterdam(num, a) {
		t.Fatal("trace replay did not respect the overridden PtolemyII boundary")
	}
}
