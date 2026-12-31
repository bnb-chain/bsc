package core

import (
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/types"
)

// ErrQuietModeOrdinaryTx rejects an ordinary transaction during a quiet session.
var ErrQuietModeOrdinaryTx = errors.New("only a single successful renewal is allowed during quiet mode")

// ErrQuietModeTransition rejects a controller transition that breaks the block rules.
var ErrQuietModeTransition = errors.New("invalid quiet mode transition")

// ErrQuietModeStateUnavailable marks an unreadable controller or approval state.
var ErrQuietModeStateUnavailable = errors.New("quiet mode state unavailable")

// QuietModeStateError checks the underlying state, including when the EVM
// accesses it through a tracer or a block access list wrapper. A failed read
// returns a zero value, which can otherwise look like a missing authorization.
func QuietModeStateError(s *state.StateDB) error {
	if err := s.Error(); err != nil {
		return fmt.Errorf("%w: %w", ErrQuietModeStateUnavailable, err)
	}
	return nil
}

// Only Parlia imports use local state to judge Quiet Mode. ExecuteStateless
// runs with a beacon engine over an externally supplied witness. A missing
// node there must remain a witness error, not a local database failure.
func quietReadError(engine consensus.Engine, s *state.StateDB) error {
	if _, ok := engine.(consensus.PoSA); !ok {
		return s.Error()
	}
	return QuietModeStateError(s)
}

// quietModeAuthorizer is implemented by engines that define the validator
// roster. It reports whether a strict majority of the validators effective
// for the child of parent hold a standing authorization in the parent state.
type quietModeAuthorizer interface {
	QuietModeAuthorized(chain consensus.ChainHeaderReader, parent *types.Header, s *state.StateDB) (bool, error)
}

// QuietMode is immutable. Parallel executors share the same parent-state decision.
type QuietMode struct {
	active   bool
	council  common.Address
	eligible bool
	engine   consensus.Engine
}

// ResolveQuietMode must run before pre-execution or application of the block
// access list. Miners pass nil transactions because the candidate is still open.
func ResolveQuietMode(chain consensus.ChainHeaderReader, engine consensus.Engine, parent, header *types.Header, s *state.StateDB, txs types.Transactions) (*QuietMode, error) {
	if !chain.Config().IsPtolemy(header.Number, header.Time) {
		return nil, nil
	}
	if parent == nil || parent.Hash() != header.ParentHash {
		return nil, consensus.ErrUnknownAncestor
	}
	if err := s.Error(); err != nil {
		return nil, err
	}
	q := &QuietMode{
		active:  systemcontracts.InQuietSession(s, header.Time),
		council: systemcontracts.QuietModeCouncil(s),
		engine:  engine,
	}
	if err := quietReadError(engine, s); err != nil {
		return nil, err
	}
	// The first open block after expiry cannot activate another session.
	if q.active || !chain.Config().IsPtolemy(parent.Number, parent.Time) || !q.wantsQuietActivation(txs) {
		return q, nil
	}
	if systemcontracts.InQuietSession(s, parent.Time) || s.GetCodeSize(systemcontracts.QuietModeControllerAddr) == 0 {
		return q, quietReadError(engine, s)
	}
	authorizer, ok := engine.(quietModeAuthorizer)
	if !ok {
		// ExecuteStateless has no Parlia snapshot. Allow a reverted request,
		// but never accept an activation without proof of the majority.
		return q, nil
	}
	var err error
	q.eligible, err = authorizer.QuietModeAuthorized(chain, parent, s)
	return q, err
}

// Active reports whether the block is subject to quiet transaction rules.
func (q *QuietMode) Active() bool {
	return q != nil && q.active
}

// IsCouncilExecution checks the transaction against the Safe in the parent state.
func (q *QuietMode) IsCouncilExecution(tx *types.Transaction) bool {
	return systemcontracts.IsCouncilExecution(tx, q.council)
}

// Classify a failed database read separately from a bad block. Check the
// destination even on precheck failures (e.g. a missing sender balance).
// Only consult warm addresses after execution: a precheck failure can leave
// the previous transaction's access list in place.
func (q *QuietMode) readError(s *state.StateDB, to *common.Address, txErr error) error {
	for _, addr := range [...]common.Address{systemcontracts.QuietModeControllerAddr, q.council} {
		if addr != (common.Address{}) && ((to != nil && *to == addr) || (txErr == nil && s.AddressInAccessList(addr))) {
			return quietReadError(q.engine, s)
		}
	}
	if txErr != nil {
		return txErr
	}
	return s.Error()
}

// wantsQuietActivation reports whether eligibility must be computed. Mining
// (nil txs) needs it for any candidate. Noncanonical or indirect activations
// are rejected regardless of eligibility, so import ignores them here.
func (q *QuietMode) wantsQuietActivation(txs types.Transactions) bool {
	if txs == nil {
		return true
	}
	for _, tx := range txs {
		if q.IsCouncilExecution(tx) {
			return true
		}
	}
	return false
}

// checkTx runs before an ordinary transaction is applied. index is the
// position of tx among the block's ordinary transactions. A quiet block admits
// only one potential renewal. The controller event must confirm it.
func (q *QuietMode) checkTx(tx *types.Transaction, index int) error {
	if !q.Active() {
		return nil
	}
	if index != 0 || !q.IsCouncilExecution(tx) {
		return ErrQuietModeOrdinaryTx
	}
	return nil
}

// The Safe can return false without reverting. Check the controller event
// and bind a successful activation to a top-level call to the parent Safe.
func (q *QuietMode) checkResult(tx *types.Transaction, failed bool, logs []*types.Log) error {
	transition := systemcontracts.QuietModeTransition(logs)
	if q.active {
		if failed || transition != systemcontracts.QuietModeRenewedTopic {
			return ErrQuietModeOrdinaryTx
		}
		return nil
	}
	if transition == (common.Hash{}) {
		return nil
	}
	if failed || transition != systemcontracts.QuietModeActivatedTopic || !q.eligible || !q.IsCouncilExecution(tx) {
		return ErrQuietModeTransition
	}
	return nil
}
