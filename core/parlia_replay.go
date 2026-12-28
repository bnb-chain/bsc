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
	engine      consensus.PoSA
	config      *params.ChainConfig
	header      *types.Header
	parentTime  uint64
	upgraded    bool
	distributed bool
}

// NewParliaReplay starts a fresh replay for the given block header.
func NewParliaReplay(engine consensus.Engine, config *params.ChainConfig, header *types.Header, parentTime uint64) *ParliaReplay {
	posa, _ := engine.(consensus.PoSA)
	return &ParliaReplay{engine: posa, config: config, header: header, parentTime: parentTime}
}

// Prepare returns whether tx is a system transaction and whether it must
// execute with the Quiet Mode protocol caller. A selector alone is insufficient.
func (r *ParliaReplay) Prepare(s *state.StateDB, tx *types.Transaction) (system, quiet bool) {
	return r.prepare(s, tx, !r.distributed)
}

// PrepareWithFeeCheck preserves the per-system-transaction fee check used by
// intermediate roots and account diffs. Other tracers distribute only once.
func (r *ParliaReplay) PrepareWithFeeCheck(s *state.StateDB, tx *types.Transaction) (system, quiet bool) {
	return r.prepare(s, tx, true)
}

func (r *ParliaReplay) prepare(s *state.StateDB, tx *types.Transaction, checkFees bool) (system, quiet bool) {
	if r.engine == nil {
		return false, false
	}
	if ok, err := r.engine.IsSystemTransaction(tx, r.header); err != nil || !ok {
		return false, false
	}
	// The controller runs after the upgrade but before fee distribution.
	// Keep the original payout order for all other system transactions.
	quiet = systemcontracts.IsQuietModeRequestTx(tx)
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
	return true, quiet
}
