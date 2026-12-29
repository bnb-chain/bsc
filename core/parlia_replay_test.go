package core

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestQuietModeReplayOrder(t *testing.T) {
	// Simulate a built-in contract upgrade coinciding with a system request.
	// Reuse the Jenner upgrade as a concrete observable change to the state.
	previous := systemcontracts.GenesisHash
	systemcontracts.GenesisHash = params.BSCGenesisHash
	t.Cleanup(func() { systemcontracts.GenesisHash = previous })
	cfg := *params.BSCChainConfig
	header := &types.Header{Number: big.NewInt(100_000_000), Time: *cfg.JennerTime, Coinbase: common.HexToAddress("0x3456")}
	s, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	s.SetBalance(consensus.SystemAddress, uint256.NewInt(11), tracing.BalanceChangeUnspecified)
	payment := common.HexToAddress(systemcontracts.PaymentLaneContract)
	tx := func(n uint64) *types.Transaction {
		return types.NewTransaction(n, systemcontracts.QuietModeControllerAddr, common.Big0, 1_000_000, common.Big0, systemcontracts.QuietModeActivateID[:])
	}
	ordinary, quiet := tx(0), tx(1)
	payout := types.NewTransaction(2, common.HexToAddress(systemcontracts.ValidatorContract), big.NewInt(11), 100_000, common.Big0, nil)
	engine := posaFaker{system: map[common.Hash]struct{}{quiet.Hash(): {}, payout.Hash(): {}}}
	replay := NewParliaReplay(engine, &cfg, header, header.Time-1)

	require.Equal(t, ParliaReplayTx{}, replay.Prepare(s, ordinary))
	require.Empty(t, s.GetCode(payment))

	require.Equal(t, ParliaReplayTx{SystemPhase: true, System: true, Quiet: true}, replay.Prepare(s, quiet))
	require.NotEmpty(t, s.GetCode(payment))
	require.Equal(t, uint64(11), s.GetBalance(consensus.SystemAddress).Uint64())
	require.True(t, s.GetBalance(header.Coinbase).IsZero())

	// Subsequent transactions must see any intervening state, without
	// reapplying the same upgrade or moving rewards a second time.
	s.SetCode(payment, []byte{0x01}, tracing.CodeChangeUnspecified)
	require.Equal(t, ParliaReplayTx{SystemPhase: true, System: true}, replay.Prepare(s, payout))
	require.Equal(t, []byte{0x01}, s.GetCode(payment))
	require.True(t, s.GetBalance(consensus.SystemAddress).IsZero())
	require.Equal(t, uint64(11), s.GetBalance(header.Coinbase).Uint64())
	s.SetBalance(consensus.SystemAddress, uint256.NewInt(5), tracing.BalanceChangeUnspecified)
	replay.Prepare(s, payout)
	require.Equal(t, uint64(11), s.GetBalance(header.Coinbase).Uint64())

	// Trace a historical ordering with an ordinary call after a system
	// transaction. A matching selector alone cannot grant a system caller.
	require.Equal(t, ParliaReplayTx{SystemPhase: true}, replay.Prepare(s, ordinary))
	require.Equal(t, ParliaReplayTx{SystemPhase: true}, replay.PrepareWithFeeCheck(s, ordinary))
	require.Equal(t, uint64(5), s.GetBalance(consensus.SystemAddress).Uint64())
}
