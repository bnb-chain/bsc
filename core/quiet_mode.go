package core

import (
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
)

// ErrQuietModeOrdinaryTx rejects an ordinary transaction during a quiet session.
var ErrQuietModeOrdinaryTx = errors.New("ordinary transactions are not allowed during quiet mode")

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

// quietBlock uses the parent state and the actual system envelope. A normal
// call to the controller (including a reverted call) cannot start a pause.
func quietBlock(engine consensus.Engine, header *types.Header, txs types.Transactions, parent *state.StateDB) (bool, error) {
	if err := parent.Error(); err != nil {
		return false, err
	}
	quiet := systemcontracts.InQuietSession(parent, header.Time)
	if err := quietReadError(engine, parent); quiet || err != nil {
		return quiet, err
	}
	for _, tx := range txs {
		if IsQuietModeSystemTransaction(engine, header, tx) {
			return true, nil
		}
	}
	return false, nil
}

// checkQuietBlock runs before either execution strategy reads or applies a
// block access list. Parlia still validates the exact system transition and
// transaction order at finalization.
func checkQuietBlock(engine consensus.Engine, block *types.Block, parent *state.StateDB) error {
	header, txs := block.Header(), block.Transactions()
	quiet, err := quietBlock(engine, header, txs, parent)
	if err != nil || !quiet {
		return err
	}
	posa, ok := engine.(consensus.PoSA)
	if !ok {
		return errors.New("quiet mode requires PoSA")
	}
	for _, tx := range txs {
		system, err := posa.IsSystemTransaction(tx, header)
		if err != nil {
			return err
		}
		if !system {
			return ErrQuietModeOrdinaryTx
		}
	}
	return nil
}

// ApplyQuietModeSystemMessage executes an already validated Parlia quiet-mode
// system message. The proposer signs the transaction and supplies its nonce.
// Only the protocol system address is allowed to call the controller action.
func ApplyQuietModeSystemMessage(evm *vm.EVM, msg *Message) (uint64, []byte, error) {
	rules := evm.GetRules()
	evm.SetTxContext(NewEVMTxContext(msg))
	evm.StateDB.Prepare(rules, params.SystemAddress, evm.Context.Coinbase, msg.To, vm.ActivePrecompiles(rules), msg.AccessList)
	budget := vm.NewGasBudget(msg.GasLimit, 0)
	result, remaining, err := evm.Call(params.SystemAddress, *msg.To, msg.Data, budget, msg.Value)
	return remaining.Used(budget), result, err
}

// IsQuietModeSystemTransaction identifies the privileged transaction envelope
// consistently across production, import and RPC replay.
func IsQuietModeSystemTransaction(engine consensus.Engine, header *types.Header, tx *types.Transaction) bool {
	if !systemcontracts.IsQuietModeRequestTx(tx) {
		return false
	}
	posa, ok := engine.(consensus.PoSA)
	if !ok {
		return false
	}
	system, err := posa.IsSystemTransaction(tx, header)
	return system && err == nil
}

// ReplayParliaMessage replays a transaction from a recorded block for debug
// APIs. Quiet-mode transactions have no intrinsic gas charge and increment the
// proposer nonce after the privileged call succeeds.
func ReplayParliaMessage(evm *vm.EVM, msg *Message, quietMode bool) (*ExecutionResult, error) {
	if !quietMode {
		return ApplyMessage(evm, msg, nil)
	}
	nonce := evm.StateDB.GetNonce(msg.From)
	gasUsed, _, err := ApplyQuietModeSystemMessage(evm, msg)
	if err != nil {
		return nil, err
	}
	evm.StateDB.SetNonce(msg.From, nonce+1, tracing.NonceChangeEoACall)
	return &ExecutionResult{UsedGas: gasUsed, MaxUsedGas: gasUsed}, nil
}
