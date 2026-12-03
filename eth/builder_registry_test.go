package eth

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
	"github.com/ethereum/go-ethereum/rpc"
)

type registryTestChain struct{ header *types.Header }

func (c *registryTestChain) CurrentFinalBlock() *types.Header { return c.header }

type registryTestBuilder struct {
	Addr common.Address
	Url  string
	Name string
}

func encodeRegistryBuilders(t *testing.T, builders ...registryTestBuilder) []byte {
	t.Helper()
	output, err := registryABI.Methods["getBuilders"].Outputs.Pack(builders)
	require.NoError(t, err)
	return output
}

func TestBuilderRegistryTransitions(t *testing.T) {
	newKey := common.HexToAddress("0x2")
	chain := &registryTestChain{header: &types.Header{Number: big.NewInt(100), Time: uint64(time.Now().Unix())}}
	cfg := minerconfig.BuilderRegistryConfig{ContractAddress: common.HexToAddress("0x1234")}
	var active map[common.Address]string
	var output []byte
	var callErr error
	r := &builderRegistry{
		config: cfg,
		chain:  chain,
		readRegistry: func(ctx context.Context, block rpc.BlockNumberOrHash, to common.Address, data []byte, gas uint64) ([]byte, error) {
			require.Equal(t, rpc.BlockNumberOrHashWithHash(chain.header.Hash(), true), block)
			require.Equal(t, cfg.ContractAddress, to)
			require.Equal(t, crypto.Keccak256([]byte("getBuilders()"))[:4], data)
			return output, callErr
		},
		apply: func(next map[common.Address]string) { active = next },
	}
	check := func(result string, want map[common.Address]string) {
		t.Helper()
		require.Equal(t, result, r.sync(context.Background()))
		require.Equal(t, want, active)
	}

	// Missing finalized state or an invalid reply publishes no builders.
	header := chain.header
	chain.header = nil
	check("error", nil)
	chain.header = header
	check("error", nil)
	output = make([]byte, 64) // Noncanonical ABI encoding of an empty array.
	check("error", nil)
	output = encodeRegistryBuilders(t)
	check("applied", map[common.Address]string{})

	chain.header.Number = big.NewInt(101)
	output = encodeRegistryBuilders(t, registryTestBuilder{Addr: newKey, Url: "http://new"})
	rotated := map[common.Address]string{newKey: "http://new"}
	check("applied", rotated)
	chain.header.Number = big.NewInt(102)
	output = encodeRegistryBuilders(t, registryTestBuilder{Addr: newKey, Url: "https://updated.example"})
	updated := map[common.Address]string{newKey: "https://updated.example"}
	check("applied", updated)
	check("unchanged", updated)
	callErr = errors.New("state unavailable")
	check("error", updated)
	callErr = nil

	output = encodeRegistryBuilders(t)
	chain.header.Number = big.NewInt(100)
	check("error", updated)
	chain.header.Number = big.NewInt(103)
	check("applied", map[common.Address]string{})
}

func TestBuilderRegistryStopWaitsForRead(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	r := &builderRegistry{
		config: minerconfig.BuilderRegistryConfig{ContractAddress: common.HexToAddress("0x1234")},
		chain:  &registryTestChain{header: &types.Header{Number: big.NewInt(1), Time: uint64(time.Now().Unix())}},
		readRegistry: func(ctx context.Context, _ rpc.BlockNumberOrHash, _ common.Address, _ []byte, _ uint64) ([]byte, error) {
			close(started)
			<-ctx.Done()
			close(finished)
			return nil, ctx.Err()
		},
		apply: func(map[common.Address]string) { t.Error("cancelled read published a list") },
	}
	r.start()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		r.stop()
		t.Fatal("registry did not start its first read")
	}
	r.start() // An explicit miner_startMev must reuse the running poller.
	r.stop()
	select {
	case <-finished:
	default:
		t.Fatal("stop returned before the registry read finished")
	}
}
