package tracers

import (
	"context"
	"encoding/json"
	"math/big"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestQuietModeTraceCallerAndGas(t *testing.T) {
	cfg := *params.ParliaTestChainConfig
	cfg.LondonBlock = new(big.Int)
	cfg.PtolemyTime = new(uint64)
	api := NewAPI(&testBackend{chainConfig: &cfg})
	address := systemcontracts.QuietModeControllerAddr
	sender := common.HexToAddress("0x1234")
	data := systemcontracts.QuietModeActivateID[:]
	tx := types.NewTransaction(0, address, common.Big0, 1_000_000, common.Big0, data)
	header := &types.Header{Number: big.NewInt(2), Time: 100, GasLimit: 30_000_000, Difficulty: common.Big1, Coinbase: sender, BaseFee: common.Big0}
	blockCtx := core.NewEVMBlockContext(header, nil, &sender)
	blockCtx.BlobBaseFee = common.Big1
	for _, mode := range []core.ParliaReplayTx{{}, {SystemPhase: true}, {SystemPhase: true, System: true, Quiet: true}} {
		s, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
		require.NoError(t, err)
		// Record CALLER to distinguish the privileged transaction from an
		// ordinary call with the very same input.
		s.SetCode(address, []byte{byte(vm.CALLER), byte(vm.PUSH1), 0, byte(vm.SSTORE), byte(vm.STOP)}, tracing.CodeChangeUnspecified)
		msg := &core.Message{From: sender, To: &address, Value: common.U2560, GasPrice: common.U2560, GasFeeCap: common.U2560, GasTipCap: common.U2560, GasLimit: tx.Gas(), Data: data}
		result, err := api.traceTx(t.Context(), tx, msg, &Context{TxHash: tx.Hash()}, blockCtx, s, nil, mode, nil)
		require.NoError(t, err)
		var trace struct {
			Gas    uint64
			Failed bool
		}
		require.NoError(t, json.Unmarshal(result.(json.RawMessage), &trace))
		require.False(t, trace.Failed)
		want := sender
		if mode.Quiet {
			want = params.SystemAddress
		}
		// Legacy block tracers subtract intrinsic gas throughout the system
		// phase. That correction is independent of the EVM caller.
		if mode.SystemPhase {
			require.Less(t, trace.Gas, uint64(25_000))
		} else {
			require.Greater(t, trace.Gas, uint64(40_000))
		}
		require.Equal(t, common.BytesToHash(want.Bytes()), s.GetState(address, common.Hash{}))
		require.Equal(t, uint64(1), s.GetNonce(sender))
	}
}

type feeReplayEngine struct{ consensus.PoSA }

func (feeReplayEngine) Author(header *types.Header) (common.Address, error) {
	return header.Coinbase, nil
}

func (feeReplayEngine) IsSystemTransaction(*types.Transaction, *types.Header) (bool, error) {
	return true, nil
}

// Keep the replay state so we can observe each stage of the fork override.
type replayStateBackend struct {
	*testBackend
	replayed *state.StateDB
}

func (b *replayStateBackend) StateAtBlock(ctx context.Context, block *types.Block, base *state.StateDB, readOnly, preferDisk bool) (*state.StateDB, StateReleaseFunc, error) {
	s, release, err := b.testBackend.StateAtBlock(ctx, block, base, readOnly, preferDisk)
	b.replayed = s
	return s, release, err
}

func TestParliaReplay(t *testing.T) {
	old := systemcontracts.GenesisHash
	t.Cleanup(func() { systemcontracts.GenesisHash = old })
	proposer := newAccounts(1)[0]
	genesis := &core.Genesis{
		Config:  params.TestChainConfig,
		BaseFee: new(big.Int),
		Alloc: types.GenesisAlloc{
			proposer.addr:           {Balance: big.NewInt(100)},
			consensus.SystemAddress: {Balance: big.NewInt(11)},
		},
	}
	backend := newTestBackend(t, 1, genesis, func(_ int, b *core.BlockGen) {
		b.SetCoinbase(proposer.addr)
		for nonce, value := range []int64{3, 2} {
			b.AddTx(types.MustSignNewTx(proposer.key, types.HomesteadSigner{}, &types.LegacyTx{
				Nonce: uint64(nonce), To: &consensus.SystemAddress, Gas: 30_000, Value: big.NewInt(value), Data: []byte{1},
			}))
		}
	})
	defer backend.teardown()
	backend.engine = feeReplayEngine{}
	block := backend.chain.GetBlockByNumber(1)
	t.Run("intermediateRoots", func(t *testing.T) {
		roots, err := NewAPI(backend).IntermediateRoots(t.Context(), block.Hash(), nil)
		require.NoError(t, err)
		require.Len(t, roots, 2)

		// Each system call credits the previous fee balance to the proposer and
		// deposits a new balance. No block reward is paid during replay.
		prev := backend.chain.GetBlockByNumber(0)
		expected, err := backend.chain.StateAt(prev.Root(), prev.Number(), prev.Time())
		require.NoError(t, err)
		rules := genesis.Config.Rules(block.Number(), false, block.Time())
		for i, deposit := range []uint64{3, 2} {
			expected.SetBalance(proposer.addr, uint256.NewInt(111-deposit), tracing.BalanceChangeUnspecified)
			expected.SetBalance(consensus.SystemAddress, uint256.NewInt(deposit), tracing.BalanceChangeUnspecified)
			expected.SetNonce(proposer.addr, uint64(i+1), tracing.NonceChangeEoACall)
			require.Equal(t, expected.IntermediateRoot(rules), roots[i])
		}
	})
	t.Run("traceOverrides", func(t *testing.T) {
		systemcontracts.GenesisHash = params.BSCGenesisHash
		cfg := *params.ParliaTestChainConfig
		cfg.CancunTime = nil // The test block has no blob fields.
		local := *backend
		local.chainConfig = &cfg
		tracer := &replayStateBackend{testBackend: &local}
		at := block.Time()
		config := &StdTraceConfig{TxHash: block.Transactions()[0].Hash()}
		config.Overrides = &params.ChainConfig{JennerTime: &at, PtolemyTime: &at}
		dumps, err := NewAPI(tracer).standardTraceBlockToFile(t.Context(), block, config)
		for _, dump := range dumps {
			defer os.Remove(dump)
		}
		require.NoError(t, err)
		require.Len(t, dumps, 1)
		// Overrides affect pre-execution, but upgrades at the system transaction
		// boundary keep the canonical schedule.
		require.Equal(t, systemcontracts.QuietModeControllerCode(), tracer.replayed.GetCode(systemcontracts.QuietModeControllerAddr))
		require.Zero(t, len(tracer.replayed.GetCode(common.HexToAddress(systemcontracts.PaymentLaneContract))))
	})
}
