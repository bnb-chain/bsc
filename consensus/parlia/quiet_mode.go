package parlia

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
)

const quietModeTxGas uint64 = 1_000_000

// ErrQuietModeTransition identifies a local request rejected by the controller at assembly.
var ErrQuietModeTransition = errors.New("local quiet mode transition rejected")

var errQuietOrdinaryTx = errors.New("ordinary transactions are not allowed during quiet mode")

// ValidateQuietModeRequest checks the canonical ABI encoding of a controller
// transition. The appointed wallet interprets the opaque ERC-1271 signature.
func ValidateQuietModeRequest(data []byte) error {
	if len(data) < 4 {
		return errors.New("missing quiet mode request selector")
	}
	var headSize byte
	switch [4]byte(data) {
	case systemcontracts.QuietModeActivateID:
		headSize = 5 * 32
	case systemcontracts.QuietModeRenewID:
		headSize = 6 * 32
	default:
		return errors.New("invalid quiet mode request selector")
	}
	headEnd := 4 + int(headSize)
	if len(data) < headEnd+32 {
		return errors.New("invalid quiet mode request length")
	}
	if [32]byte(data[headEnd-32:headEnd]) != [32]byte{31: headSize} ||
		[30]byte(data[headEnd:]) != [30]byte{} {
		return errors.New("noncanonical quiet mode request")
	}
	size := int(binary.BigEndian.Uint16(data[headEnd+30:]))
	payload := data[headEnd+32:]
	if size == 0 || size > 4096 || len(payload) != (size+31)/32*32 {
		return errors.New("invalid quiet mode request length")
	}
	if len(common.TrimLeftZeroes(payload[size:])) != 0 {
		return errors.New("noncanonical quiet mode request")
	}
	return nil
}

func timestampWord(timestamp uint64) (timeWord common.Hash) {
	binary.BigEndian.PutUint64(timeWord[24:], timestamp)
	return timeWord
}

// QuietModeBlock selects a local request after the worker has run PreExecution.
// No user transactions have run. The effective roster comes from the parent.
// A rejected or stale local request does not prevent block production.
func (p *Parlia) QuietModeBlock(chain consensus.ChainHeaderReader, header *types.Header, parentState *state.StateDB, request []byte) (bool, []byte, error) {
	if !p.chainConfig.IsPtolemy(header.Number, header.Time) {
		return false, nil, nil
	}
	quiet := systemcontracts.InQuietSession(parentState, header.Time)
	if err := core.QuietModeStateError(parentState); err != nil {
		return false, nil, err
	}
	if len(request) == 0 {
		return quiet, nil, nil
	}
	status, err := p.quietModeStatus(chain, header, parentState, request, true)
	if err != nil || status != QuietPending {
		return quiet, nil, err
	}
	return true, request, nil
}

// QuietModeStatus describes a producer's local request for one candidate.
// A new head (including a reorg) can change the result.
type QuietModeStatus string

const (
	QuietEmpty                     QuietModeStatus = "Empty"
	QuietDisabled                  QuietModeStatus = "Disabled"
	QuietPending                   QuietModeStatus = "Pending"
	QuietInsufficientAuthorization QuietModeStatus = "InsufficientAuthorization"
	QuietInsufficientReserve       QuietModeStatus = "InsufficientReserve"
	QuietNotYetValid               QuietModeStatus = "NotYetValid"
	QuietWaitingForRenewal         QuietModeStatus = "WaitingForRenewalWindow"
	QuietInvalidApproval           QuietModeStatus = "InvalidApproval"
	QuietInvalidRequest            QuietModeStatus = "InvalidRequest"
	QuietExpired                   QuietModeStatus = "Expired"
	QuietConsumed                  QuietModeStatus = "Consumed"
)

var (
	approvalNotYetValid  = [4]byte(crypto.Keccak256([]byte("ApprovalNotYetValid()")))
	reserveTooLow        = [4]byte(crypto.Keccak256([]byte("ReserveTooLow()")))
	invalidApproval      = [4]byte(crypto.Keccak256([]byte("InvalidApproval()")))
	renewalWindowNotOpen = [4]byte(crypto.Keccak256([]byte("RenewalWindowNotOpen()")))
)

// QuietModeRequestStatus checks the parent and simulates on a copy. Status
// reporting is local policy, never a replacement for consensus validation.
func (p *Parlia) QuietModeRequestStatus(chain consensus.ChainHeaderReader, header *types.Header, parentState *state.StateDB, request []byte) (QuietModeStatus, error) {
	return p.quietModeStatus(chain, header, parentState, request, false)
}

func (p *Parlia) quietModeStatus(chain consensus.ChainHeaderReader, header *types.Header, parentState *state.StateDB, request []byte, prepared bool) (QuietModeStatus, error) {
	if len(request) == 0 {
		return QuietEmpty, nil
	}
	if err := ValidateQuietModeRequest(request); err != nil {
		return QuietInvalidRequest, nil
	}
	parent := chain.GetHeader(header.ParentHash, header.Number.Uint64()-1)
	if parent == nil {
		return "", consensus.ErrUnknownAncestor
	}
	controller := systemcontracts.QuietModeControllerAddr
	if !p.chainConfig.IsPtolemy(parent.Number, parent.Time) || len(parentState.GetCode(controller)) == 0 {
		return QuietDisabled, core.QuietModeStateError(parentState)
	}
	// Discard stale requests before looking up validators or running the EVM.
	renew := [4]byte(request) == systemcontracts.QuietModeRenewID
	session := common.Hash(request[36:68])
	current := parentState.GetState(controller, systemcontracts.QuietModeSessionSlot)
	// Renewal has one additional ABI word (previousExpiry) before deadline.
	deadlineOffset := 4 + 3*32
	if renew {
		deadlineOffset += 32
	}
	deadline := common.Hash(request[deadlineOffset : deadlineOffset+32])
	if renew {
		previous := common.Hash(request[68:100])
		expiry := parentState.GetState(controller, systemcontracts.QuietModeExpirySlot)
		if session.Cmp(current) < 0 || (session == current && previous.Cmp(expiry) < 0) {
			return QuietConsumed, core.QuietModeStateError(parentState)
		}
		if session != current || previous != expiry {
			return QuietInvalidRequest, core.QuietModeStateError(parentState)
		}
	} else if session.Cmp(current) <= 0 {
		return QuietConsumed, core.QuietModeStateError(parentState)
	} else if session.Big().Cmp(new(big.Int).Add(current.Big(), common.Big1)) != 0 {
		return QuietInvalidRequest, core.QuietModeStateError(parentState)
	}
	if deadline.Cmp(timestampWord(header.Time)) <= 0 {
		return QuietExpired, core.QuietModeStateError(parentState)
	}
	if appointment := parentState.GetState(controller, systemcontracts.QuietModeAppointmentSlot); appointment == (common.Hash{}) || appointment != common.Hash(request[4:36]) {
		return QuietInvalidApproval, core.QuietModeStateError(parentState)
	}
	if !renew && systemcontracts.InQuietSession(parentState, parent.Time) {
		return QuietInvalidRequest, core.QuietModeStateError(parentState)
	}
	eligible, err := p.quietModeRequestEligible(chain, header.Time, parent, parentState, request)
	if err != nil {
		return "", err
	}
	if err := core.QuietModeStateError(parentState); err != nil {
		return "", err
	}
	if !eligible && renew {
		return QuietExpired, nil
	}
	// Check the wallet's approval even when grants or funding are still missing.
	// Invalid approvals must never occupy the local request slot.
	cx := chainContext{ChainHeaderReader: chain, parlia: p}
	simulation := parentState.Copy()
	evm := vm.NewEVM(core.NewEVMBlockContext(header, cx, nil), simulation, p.chainConfig, vm.Config{})
	defer evm.Release()
	// RPC starts at the parent. The worker already ran the beginning-of-block
	// changes. Simulate the same remaining upgrades as Finalize on the copy.
	if !prepared {
		core.PreExecution(context.Background(), header.ParentBeaconRoot, parent, p.chainConfig, evm, header.Number, header.Time)
	}
	systemcontracts.TryUpdateBuildInSystemContract(p.chainConfig, header.Number, parent.Time, header.Time, simulation, false)
	_, result, err := core.ApplyQuietModeSystemMessage(evm, p.quietModeMessage(header, request))
	if stateErr := core.QuietModeStateError(simulation); stateErr != nil {
		return "", stateErr
	}
	if err == nil {
		if !eligible {
			return QuietInsufficientAuthorization, nil
		}
		return QuietPending, nil
	}
	if errors.Is(err, vm.ErrExecutionReverted) && len(result) == 4 {
		switch [4]byte(result) {
		case approvalNotYetValid:
			return QuietNotYetValid, nil
		case reserveTooLow:
			return QuietInsufficientReserve, nil
		case invalidApproval:
			return QuietInvalidApproval, nil
		case renewalWindowNotOpen:
			return QuietWaitingForRenewal, nil
		}
	}
	return QuietInvalidRequest, nil
}

// A block with a request excludes ordinary transactions, so the controller
// slots reflect the parent state before any Parlia system operations run.
func (p *Parlia) quietModeRequestEligible(chain consensus.ChainHeaderReader, timestamp uint64, parent *types.Header, state vm.StateDB, request []byte) (bool, error) {
	if !p.chainConfig.IsPtolemy(parent.Number, parent.Time) || len(state.GetCode(systemcontracts.QuietModeControllerAddr)) == 0 {
		return false, nil
	}
	if [4]byte(request) == systemcontracts.QuietModeRenewID {
		expiry := state.GetState(systemcontracts.QuietModeControllerAddr, systemcontracts.QuietModeExpirySlot)
		return expiry == common.Hash(request[68:100]) && expiry.Cmp(timestampWord(timestamp)) > 0, nil
	}
	// A quiet parent cannot be followed immediately by another activation.
	if systemcontracts.InQuietSession(state, parent.Time) {
		return false, nil
	}
	snap, err := p.snapshot(chain, parent.Number.Uint64(), parent.Hash(), nil)
	if err != nil {
		return false, err
	}
	validators := snap.validators()
	required := len(validators)/2 + 1
	var authorized int
	for _, validator := range validators {
		key := systemcontracts.QuietModeAuthorizationSlot(validator)
		if state.GetState(systemcontracts.QuietModeControllerAddr, key) == (common.Hash{31: 1}) {
			authorized++
			if authorized == required {
				return true, nil
			}
		}
	}
	return false, nil
}

func (p *Parlia) quietModeMessage(header *types.Header, request []byte) *core.Message {
	msg := p.getSystemMessage(header.Coinbase, systemcontracts.QuietModeControllerAddr, request, common.Big0)
	msg.GasLimit = quietModeTxGas
	return msg
}

func (p *Parlia) finalizeQuietMode(chain consensus.ChainHeaderReader, header, parent *types.Header, state vm.StateDB,
	txs *[]*types.Transaction, receipts *[]*types.Receipt, systemTxs *[]*types.Transaction, usedGas *uint64,
	mode systemTxMode, tracer *tracing.Hooks, request []byte) error {
	if !p.chainConfig.IsPtolemy(header.Number, header.Time) {
		if len(request) != 0 {
			return errors.New("quiet mode rules are disabled")
		}
		return nil
	}
	if systemTxs != nil && len(*systemTxs) > 0 && systemcontracts.IsQuietModeRequestTx((*systemTxs)[0]) {
		request = (*systemTxs)[0].Data()
	}
	if len(*txs) != 0 && (len(request) != 0 || systemcontracts.InQuietSession(state, header.Time)) {
		return errQuietOrdinaryTx
	}
	if mode != systemTxImporting {
		for _, tx := range *txs {
			if core.IsQuietModeSystemTransaction(p, header, tx) {
				return errors.New("quiet mode system transaction in ordinary transaction list")
			}
		}
	}
	if len(request) == 0 {
		return nil
	}
	if err := ValidateQuietModeRequest(request); err != nil {
		return err
	}
	eligible, err := p.quietModeRequestEligible(chain, header.Time, parent, state, request)
	if err != nil {
		return err
	}
	if !eligible {
		return errors.New("quiet mode request does not meet parent-state requirements")
	}
	cx := chainContext{ChainHeaderReader: chain, parlia: p}
	if err := p.applyTransaction(p.quietModeMessage(header, request), state, header, cx, txs, receipts, systemTxs, usedGas, mode, tracer); err != nil {
		return fmt.Errorf("quiet mode transition failed: %w", err)
	}
	return nil
}
