package ethapi

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus/beacon"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/internal/ethapi/override"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
)

// blockhashProbeCode is the runtime code of a probe contract returning 96
// bytes: NUMBER, BLOCKHASH(NUMBER-1) and TIMESTAMP.
//
//	number -> mem[0:32]; blockhash(number-1) -> mem[32:64]; timestamp -> mem[64:96]
var blockhashProbeCode = common.Hex2Bytes("4360005260014303406020524260405260606000f3")

// blockhashAssertCode reverts unless BLOCKHASH(NUMBER-1) equals
// calldataload(0). Used to observe the hash through eth_estimateGas, which
// only reports success or failure, not return data.
var blockhashAssertCode = common.Hex2Bytes("600143034060003514601057600080fd5b00")

var (
	blockhashProbeAddr  = common.HexToAddress("0x000000000000000000000000000000000000cccc")
	blockhashAssertAddr = common.HexToAddress("0x000000000000000000000000000000000000dddd")
)

func blockhashTestGenesis(config *params.ChainConfig) *core.Genesis {
	return &core.Genesis{
		Config: config,
		Alloc: types.GenesisAlloc{
			blockhashProbeAddr:  {Code: blockhashProbeCode},
			blockhashAssertAddr: {Code: blockhashAssertCode},
		},
	}
}

// callBlockhashProbe issues an eth_call against the probe contract and returns
// (NUMBER, BLOCKHASH(NUMBER-1), TIMESTAMP).
func callBlockhashProbe(t *testing.T, api *BlockChainAPI, blockOverrides *override.BlockOverrides) (*big.Int, common.Hash, uint64) {
	t.Helper()
	latest := rpc.BlockNumberOrHashWithNumber(rpc.LatestBlockNumber)
	res, err := api.Call(context.Background(), TransactionArgs{To: &blockhashProbeAddr}, &latest, nil, blockOverrides)
	if err != nil {
		t.Fatalf("eth_call(probe): %v", err)
	}
	if len(res) != 96 {
		t.Fatalf("probe must return 96 bytes, got %d", len(res))
	}
	return new(big.Int).SetBytes(res[:32]), common.BytesToHash(res[32:64]), new(big.Int).SetBytes(res[64:96]).Uint64()
}

// simulateBlockhashProbe runs the same probe through eth_simulateV1, which
// already links a simulated block to its parent.
func simulateBlockhashProbe(t *testing.T, backend *testBackend, blockOverrides *override.BlockOverrides) (*big.Int, common.Hash) {
	t.Helper()
	ctx := context.Background()
	stateDB, base, err := backend.StateAndHeaderByNumberOrHash(ctx, rpc.BlockNumberOrHashWithNumber(rpc.LatestBlockNumber))
	if err != nil {
		t.Fatalf("state and header: %v", err)
	}
	sim := &simulator{
		b:           backend,
		state:       stateDB,
		base:        base,
		chainConfig: backend.ChainConfig(),
		budget:      newGasBudget(0),
	}
	results, err := sim.execute(ctx, []simBlock{{
		BlockOverrides: blockOverrides,
		Calls:          []TransactionArgs{{To: &blockhashProbeAddr, Gas: newUint64(500_000)}},
	}})
	if err != nil {
		t.Fatalf("eth_simulateV1: %v", err)
	}
	data := []byte(results[0].Calls[0].ReturnValue)
	if len(data) != 96 {
		t.Fatalf("probe must return 96 bytes, got %d (error: %v)", len(data), results[0].Calls[0].Error)
	}
	return new(big.Int).SetBytes(data[:32]), common.BytesToHash(data[32:64])
}

// estimateBlockhashAssert runs eth_estimateGas against the assert contract,
// which reverts unless BLOCKHASH(NUMBER-1) equals want.
func estimateBlockhashAssert(t *testing.T, api *BlockChainAPI, blockOverrides *override.BlockOverrides, want common.Hash) error {
	t.Helper()
	latest := rpc.LatestBlockNumber
	input := hexutil.Bytes(want.Bytes())
	_, err := api.EstimateGas(context.Background(), TransactionArgs{To: &blockhashAssertAddr, Input: &input}, &rpc.BlockNumberOrHash{BlockNumber: &latest}, nil, blockOverrides)
	return err
}

// TestBlockNumberOverrideKeepsBlockhash covers the fix for the case where the
// block number is overridden to n+1, the usual way to preview a call for the
// next block: eth_call and eth_estimateGas must resolve BLOCKHASH(n) to the
// hash of block n, the value eth_simulateV1 already returns.
func TestBlockNumberOverrideKeepsBlockhash(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		backend func(t *testing.T) *testBackend
	}{
		{"bsc", newBlockhashBSCBackend},
		{"non-bsc", newBlockhashMergedBackend},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := tc.backend(t)
			api := NewBlockChainAPI(backend)
			head := backend.CurrentHeader()
			next := (*hexutil.Big)(new(big.Int).Add(head.Number, common.Big1))

			// Without any override the call runs on block n itself, so
			// BLOCKHASH(n-1) is the parent hash.
			number, hash, _ := callBlockhashProbe(t, api, nil)
			if number.Cmp(head.Number) != 0 {
				t.Fatalf("eth_call without override: NUMBER = %s, want %s", number, head.Number)
			}
			if hash != head.ParentHash {
				t.Fatalf("eth_call without override: BLOCKHASH(n-1) = %x, want %x", hash, head.ParentHash)
			}

			// eth_call with the number overridden to n+1 must see hash(n).
			number, hash, _ = callBlockhashProbe(t, api, &override.BlockOverrides{Number: next})
			if number.Cmp(next.ToInt()) != 0 {
				t.Fatalf("eth_call: NUMBER = %s, want %s", number, next.ToInt())
			}
			if hash != head.Hash() {
				t.Fatalf("eth_call: BLOCKHASH(n) = %x, want hash(n) %x", hash, head.Hash())
			}

			// eth_simulateV1 is the reference behaviour for the same request.
			simNumber, simHash := simulateBlockhashProbe(t, backend, &override.BlockOverrides{Number: next})
			if simNumber.Cmp(number) != 0 || simHash != hash {
				t.Fatalf("eth_call returned (%s, %x), eth_simulateV1 returned (%s, %x)", number, hash, simNumber, simHash)
			}

			// eth_estimateGas must agree: the assert contract succeeds on
			// hash(n) and reverts on the hash of block n-1.
			if err := estimateBlockhashAssert(t, api, &override.BlockOverrides{Number: next}, head.Hash()); err != nil {
				t.Fatalf("eth_estimateGas asserting hash(n): %v", err)
			}
			if err := estimateBlockhashAssert(t, api, &override.BlockOverrides{Number: next}, head.ParentHash); err == nil {
				t.Fatalf("eth_estimateGas asserting hash(n-1) must revert")
			}
		})
	}
}

// TestBlockNumberOverrideKeepsBlockhashWithBSCOverrides checks that linking the
// overridden header to the base header leaves the BSC-specific header and
// block context overrides in place.
func TestBlockNumberOverrideKeepsBlockhashWithBSCOverrides(t *testing.T) {
	t.Parallel()
	backend := newBlockhashBSCBackend(t)
	api := NewBlockChainAPI(backend)
	head := backend.CurrentHeader()

	overrideTime := hexutil.Uint64(head.Time + 3)
	blockOverrides := &override.BlockOverrides{
		Number: (*hexutil.Big)(new(big.Int).Add(head.Number, common.Big1)),
		Time:   &overrideTime,
	}
	number, hash, timestamp := callBlockhashProbe(t, api, blockOverrides)
	if want := new(big.Int).Add(head.Number, common.Big1); number.Cmp(want) != 0 {
		t.Fatalf("NUMBER = %s, want %s", number, want)
	}
	if hash != head.Hash() {
		t.Fatalf("BLOCKHASH(n) = %x, want hash(n) %x", hash, head.Hash())
	}
	if timestamp != uint64(overrideTime) {
		t.Fatalf("TIMESTAMP = %d, want %d", timestamp, uint64(overrideTime))
	}
	if err := estimateBlockhashAssert(t, api, blockOverrides, head.Hash()); err != nil {
		t.Fatalf("eth_estimateGas asserting hash(n): %v", err)
	}
}

// TestMakeHeaderFor checks the header the overrides produce: the BSC semantics
// of MakeHeaderFor still apply, and only a number override of exactly n+1
// links the header to the base block.
func TestMakeHeaderFor(t *testing.T) {
	t.Parallel()
	base := &types.Header{
		ParentHash: common.HexToHash("0x1111111111111111111111111111111111111111111111111111111111111111"),
		Number:     big.NewInt(10),
		Time:       1000,
		Difficulty: big.NewInt(2),
		MixDigest:  common.BigToHash(big.NewInt(500)),
	}
	overrideTime := hexutil.Uint64(2000)
	for _, tc := range []struct {
		name          string
		config        *params.ChainConfig
		overrides     *override.BlockOverrides
		wantChild     bool
		wantMixDigest common.Hash
	}{
		{
			name:          "bsc next block",
			config:        params.ParliaTestChainConfig,
			overrides:     &override.BlockOverrides{Number: (*hexutil.Big)(big.NewInt(11))},
			wantChild:     true,
			wantMixDigest: base.MixDigest,
		},
		{
			// On BSC the MixDigest carries the millisecond remainder of the
			// timestamp, so MakeHeaderBSC clears it when only time is set.
			name:          "bsc next block with time",
			config:        params.ParliaTestChainConfig,
			overrides:     &override.BlockOverrides{Number: (*hexutil.Big)(big.NewInt(11)), Time: &overrideTime},
			wantChild:     true,
			wantMixDigest: common.Hash{},
		},
		{
			name:          "bsc same block",
			config:        params.ParliaTestChainConfig,
			overrides:     &override.BlockOverrides{Number: (*hexutil.Big)(big.NewInt(10))},
			wantChild:     false,
			wantMixDigest: base.MixDigest,
		},
		{
			name:          "bsc two blocks ahead",
			config:        params.ParliaTestChainConfig,
			overrides:     &override.BlockOverrides{Number: (*hexutil.Big)(big.NewInt(12))},
			wantChild:     false,
			wantMixDigest: base.MixDigest,
		},
		{
			name:          "bsc no number override",
			config:        params.ParliaTestChainConfig,
			overrides:     &override.BlockOverrides{Time: &overrideTime},
			wantChild:     false,
			wantMixDigest: common.Hash{},
		},
		{
			name:          "non-bsc next block with time",
			config:        params.MergedTestChainConfig,
			overrides:     &override.BlockOverrides{Number: (*hexutil.Big)(big.NewInt(11)), Time: &overrideTime},
			wantChild:     true,
			wantMixDigest: base.MixDigest,
		},
		{
			name:          "non-bsc two blocks ahead",
			config:        params.MergedTestChainConfig,
			overrides:     &override.BlockOverrides{Number: (*hexutil.Big)(big.NewInt(12))},
			wantChild:     false,
			wantMixDigest: base.MixDigest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, isChild := makeHeaderFor(tc.config, base, tc.overrides)
			if isChild != tc.wantChild {
				t.Fatalf("isChild = %v, want %v", isChild, tc.wantChild)
			}
			wantParent := base.ParentHash
			if tc.wantChild {
				wantParent = base.Hash()
			}
			if h.ParentHash != wantParent {
				t.Fatalf("ParentHash = %x, want %x", h.ParentHash, wantParent)
			}
			if h.MixDigest != tc.wantMixDigest {
				t.Fatalf("MixDigest = %x, want %x", h.MixDigest, tc.wantMixDigest)
			}
			if h == base {
				t.Fatalf("the base header must not be overridden in place")
			}
		})
	}
	if h, isChild := makeHeaderFor(params.ParliaTestChainConfig, base, nil); isChild || h != base {
		t.Fatalf("nil overrides must return the base header unchanged")
	}
}

func newBlockhashBSCBackend(t *testing.T) *testBackend {
	t.Helper()
	// The plain faker rejects Shanghai+ headers; the full fake skips header
	// verification, like the other BSC tests in this package.
	return newTestBackend(t, 3, blockhashTestGenesis(params.ParliaTestChainConfig), ethash.NewFullFaker(), func(i int, b *core.BlockGen) {
		b.SetCoinbase(common.Address{1})
	})
}

func newBlockhashMergedBackend(t *testing.T) *testBackend {
	t.Helper()
	return newTestBackend(t, 3, blockhashTestGenesis(params.MergedTestChainConfig), beacon.New(ethash.NewFaker()), func(i int, b *core.BlockGen) {
		b.SetPoS()
	})
}
