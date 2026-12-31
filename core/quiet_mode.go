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
	Active   bool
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
	q := &QuietMode{Active: systemcontracts.InQuietSession(s, header.Time), engine: engine}
	if err := quietReadError(engine, s); err != nil {
		return nil, err
	}
	// The first open block after expiry cannot activate another session.
	if q.Active || !chain.Config().IsPtolemy(parent.Number, parent.Time) || !wantsQuietActivation(txs) {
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

// wantsQuietActivation reports whether eligibility must be computed. Mining
// (nil txs) needs it for any candidate. Noncanonical or indirect activations
// are rejected regardless of eligibility, so import ignores them here.
func wantsQuietActivation(txs types.Transactions) bool {
	if txs == nil {
		return true
	}
	for _, tx := range txs {
		if systemcontracts.IsQuietModeActivation(tx) {
			return true
		}
	}
	return false
}

// checkTx runs before an ordinary transaction is applied. index is the
// position of tx among the block's ordinary transactions. A quiet block admits
// only a canonical renewal as its first ordinary transaction.
func (q *QuietMode) checkTx(tx *types.Transaction, index int) error {
	if q == nil || !q.Active {
		return nil
	}
	if index != 0 || !systemcontracts.IsQuietModeRenewal(tx) {
		return ErrQuietModeOrdinaryTx
	}
	return nil
}

// checkResult ties each controller event to the top-level transaction. With
// EIP-7702 even msg.sender == tx.origin does not rule out a nested call.
func (q *QuietMode) checkResult(tx *types.Transaction, failed bool, logs []*types.Log) error {
	transition := systemcontracts.QuietModeTransition(logs)
	if q.Active {
		if failed || transition != systemcontracts.QuietModeRenewedTopic {
			return ErrQuietModeOrdinaryTx
		}
		return nil
	}
	if transition == (common.Hash{}) {
		return nil
	}
	if failed || transition != systemcontracts.QuietModeActivatedTopic || !q.eligible || !systemcontracts.IsQuietModeActivation(tx) {
		return ErrQuietModeTransition
	}
	return nil
}
