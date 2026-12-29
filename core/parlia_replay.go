package core

import (
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
)

// ParliaReplay tracks the protocol changes surrounding the system transactions
// of a single recorded block. RPCs prepare transactions in order, before
// copying the transaction's prestate or executing it.
type ParliaReplay struct {
	isSystem    func(*types.Transaction) bool
	config      *params.ChainConfig
	header      *types.Header
	parentTime  uint64
	upgraded    bool
	distributed bool
}

// NewParliaReplay starts a fresh replay for the given block header.
func NewParliaReplay(engine consensus.Engine, config *params.ChainConfig, header *types.Header, parentTime uint64) *ParliaReplay {
	return &ParliaReplay{isSystem: systemTxOracle(engine, header), config: config, header: header, parentTime: parentTime}
}

// ParliaReplayTx separates the historical block-tracing phase from the
// classification of this transaction. Before Cancun an ordinary transaction
// could follow a system transaction. It must never inherit the protocol caller.
type ParliaReplayTx struct {
	SystemPhase bool // At or after the first system transaction.
	System      bool // This transaction has a valid system envelope.
	Quiet       bool // This system transaction calls the Quiet Mode controller.
}

// Prepare applies upgrades and distributes fees once for block tracing.
func (r *ParliaReplay) Prepare(s *state.StateDB, tx *types.Transaction) ParliaReplayTx {
	return r.prepare(s, tx, !r.distributed)
}

// PrepareWithFeeCheck preserves the per-system-transaction fee check used by
// intermediate roots and account diffs. Other tracers distribute only once.
func (r *ParliaReplay) PrepareWithFeeCheck(s *state.StateDB, tx *types.Transaction) ParliaReplayTx {
	return r.prepare(s, tx, true)
}

func (r *ParliaReplay) prepare(s *state.StateDB, tx *types.Transaction, checkFees bool) ParliaReplayTx {
	if r.isSystem == nil || !r.isSystem(tx) {
		return ParliaReplayTx{SystemPhase: r.upgraded}
	}
	// The controller runs after the upgrade but before fee distribution.
	// Keep the original payout order for all other system transactions.
	quiet := systemcontracts.IsQuietModeRequestTx(tx)
	if !quiet && checkFees {
		balance := s.GetBalance(consensus.SystemAddress)
		if !balance.IsZero() {
			s.SetBalance(consensus.SystemAddress, common.U2560, tracing.BalanceChangeUnspecified)
			s.AddBalance(r.header.Coinbase, balance, tracing.BalanceChangeUnspecified)
		}
		r.distributed = true
	}
	if !r.upgraded {
		systemcontracts.TryUpdateBuildInSystemContract(r.config, r.header.Number, r.parentTime, r.header.Time, s, false)
		r.upgraded = true
	}
	return ParliaReplayTx{SystemPhase: true, System: true, Quiet: quiet}
}
