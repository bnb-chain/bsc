// Copyright 2014 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package core

import (
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

// FramePrefixResult identifies the payment approval reached during simulation.
type FramePrefixResult struct {
	Payer common.Address
	// PayerFrame is the index of the frame that approved payment.
	PayerFrame int
	// SenderHasCode records successful deployment before simulation rollback.
	SenderHasCode bool
}

// ApplyFramePrefix simulates a public-pool prefix, retaining the complete
// message for fee calculation and introspection. The supplied EVM must use
// disposable state for this simulation, as Prepare resets transaction-local
// access lists. All journaled changes and gas reservations are rolled back.
func ApplyFramePrefix(evm *vm.EVM, msg *Message, gp *GasPool, prefixEnd int) (*FramePrefixResult, error) {
	if msg == nil || !msg.IsFrameTx() || prefixEnd < 0 || prefixEnd >= len(msg.Frames) {
		return nil, fmt.Errorf("%w: invalid validation prefix end", ErrFrameTxInvalidExecution)
	}
	if gp != nil {
		local := *gp
		gp = &local
	}
	ctx := evm.TxContext
	defer func() { evm.TxContext = ctx }()
	local := *msg
	evm.SetTxContext(NewEVMTxContext(&local))
	st := newStateTransition(evm, &local, gp)
	st.prefixOnly, st.prefixEnd = true, prefixEnd
	rules := evm.GetRules()
	if err := st.preCheckFrame(rules); err != nil {
		return nil, err
	}
	st.prepareFrameState(rules)
	snap := st.state.Snapshot()
	defer st.state.RevertToSnapshot(snap)
	if _, _, err := st.applyFrames(); err != nil {
		return nil, err
	}
	return &st.prefixResult, nil
}

func (st *stateTransition) prepareFrameState(rules params.Rules) {
	// PROOF has its own warm set. Other frames access protocol verifier
	// addresses under the same cold/warm rules as ordinary accounts.
	st.state.Prepare(rules, st.msg.From, st.evm.Context.Coinbase, nil, vm.ActivePrecompiles(rules), nil)
}

// executeFrameTransaction keeps the state changes and the block gas
// charge together. Any consensus error invalidates the whole transaction,
// including a failure after an APPROVE has escrowed the payer's funds.
func (st *stateTransition) executeFrameTransaction(rules params.Rules) (*ExecutionResult, error) {
	// Work on a private copy so a rejected sequence cannot leave a legacy
	// reservation behind. Publish the pool only after successful settlement.
	pool := st.gp
	if pool != nil {
		local := *pool
		st.gp = &local
	}
	if err := st.preCheckFrame(rules); err != nil {
		return nil, err
	}
	st.prepareFrameState(rules)
	previous := st.evm.TxContext
	defer func() { st.evm.TxContext = previous }()
	snapshot := st.state.Snapshot()
	payer, receipts, err := st.applyFrames()
	if err != nil {
		st.state.RevertToSnapshot(snapshot)
		return nil, err
	}
	used, peak, usage, err := st.settleFrameGas(receipts)
	if err != nil {
		st.state.RevertToSnapshot(snapshot)
		return nil, err
	}
	if pool != nil {
		*pool = *st.gp
		st.gp = pool
	}
	return &ExecutionResult{
		UsedGas: used, MaxUsedGas: peak, GasUsage: usage,
		FramePayer: payer, FrameReceipts: receipts,
	}, nil
}

// Frame receipt status codes (EIP-8141).
const (
	frameStatusFailed  uint64 = 0
	frameStatusSuccess uint64 = 1
	frameStatusSkipped uint64 = 2
)

// frameLogRange records a frame's slice of the transaction's log journal.
// Log positions are indexes into the transaction's log list so that atomic
// batch rollbacks, which truncate the log journal, keep the recorded ranges
// consistent.
type frameLogRange struct {
	start, end int
}

// applyFrames executes the frame sequence of an EIP-8141 frame transaction
// as the execution stage of the state transition.
//
// Each frame executes in order as a top-level call against fresh gas pools
// holding its declared per-dimension budgets; unused gas is not available to
// later frames. Approvals granted by the APPROVE instruction accumulate in
// the transaction-scoped frame context: execution approval unlocks SENDER
// frames and payment approval collects the maximum transaction cost from
// the payer. After all frames have run a payer must have been set; gas
// settlement then refunds the payer everything beyond the actual fee.
//
// The frame context is left installed on the EVM for settlement; the caller
// is responsible for restoring it.
func (st *stateTransition) applyFrames() (*common.Address, []types.FrameReceipt, error) {
	msg := st.msg

	maxFee := msg.FrameMaxFee
	if maxFee == nil {
		maxFee = new(uint256.Int)
	}
	frameCtx := &vm.FrameContext{
		Sender:               msg.From,
		Nonce:                msg.Nonce,
		MaxPriorityFeePerGas: msg.GasTipCap,
		MaxFee:               maxFee,
		MaxCost:              st.frameMaxCost,
		SigHash:              msg.FrameSigHash,
		Frames:               msg.Frames,
		Claims:               types.FrameTxClaims(msg.Frames, msg.From, msg.FrameSigHash),
		ChargeOwners:         make(map[vm.FrameChargeKey]int),
	}
	st.evm.TxContext.FrameContext = frameCtx

	countLogs := func() int {
		if st.prefixOnly {
			return 0 // Prefix simulation never materializes receipt logs.
		}
		return len(st.state.GetLogs(msg.TxHash, 0, common.Hash{}, 0))
	}
	frameCount := len(msg.Frames)
	if st.prefixOnly {
		frameCount = st.prefixEnd + 1
	}

	var (
		logRanges = make([]frameLogRange, 0, frameCount)

		inBatch       bool
		skipBatch     bool
		batchStart    int
		batchSnapshot int
		batchCtx      vm.FrameContextSnapshot
		batchLogCount int
	)
	for i := range msg.Frames[:frameCount] {
		frame := &msg.Frames[i]
		frameCtx.CurrentFrame = i
		hasBatchFlag := frame.Flags&types.AtomicBatchFlag != 0

		// A frame with the atomic batch flag opens a batch that runs up to
		// and including the next frame without the flag.
		if hasBatchFlag && !inBatch {
			inBatch = true
			batchStart = i
			batchSnapshot = st.state.Snapshot()
			batchCtx = frameCtx.Snapshot()
			batchLogCount = countLogs()
		}
		terminatesBatch := inBatch && !hasBatchFlag

		if skipBatch {
			// A frame of a failed atomic batch never executes; its
			// zero-usage receipt makes its allotted gas — in both
			// dimensions — count as unused.
			logCount := countLogs()
			frameCtx.Receipts = append(frameCtx.Receipts, types.FrameReceipt{Status: frameStatusSkipped})
			logRanges = append(logRanges, frameLogRange{logCount, logCount})
			if terminatesBatch {
				inBatch, skipBatch = false, false
			}
			continue
		}

		var caller common.Address
		if frame.Mode == types.ModeSender {
			if !frameCtx.SenderApproved {
				return nil, nil, fmt.Errorf("%w: SENDER frame before execution approval", ErrFrameTxInvalidExecution)
			}
			caller = msg.From
		} else {
			caller = params.FrameTxEntryPoint
		}
		// The ORIGIN opcode returns the frame caller throughout all call
		// depths, and transient storage is discarded between frames.
		st.evm.TxContext.Origin = caller
		if hooks := st.evm.Config.Tracer; hooks != nil && hooks.OnFrameStart != nil && !st.prefixOnly {
			hooks.OnFrameStart(i, caller, frame.ResolvedTarget(msg.From))
		}
		st.state.ClearTransientStorage()

		if frame.Mode == types.ModeProof {
			// A proof frame evaluates its verifier; if its claim does not
			// hold, the transaction is invalid. It is charged its full
			// execution budget, so its usage does not depend on the proof,
			// and it leaves nothing behind: its access sets are its own.
			if !st.evm.VerifyFrameClaim(false) {
				return nil, nil, fmt.Errorf("%w: proof frame claim does not hold", ErrFrameTxInvalidExecution)
			}
			logCount := countLogs()
			frameCtx.Receipts = append(frameCtx.Receipts, types.FrameReceipt{Status: frameStatusSuccess, GasUsed: frame.GasLimits.Execution})
			logRanges = append(logRanges, frameLogRange{logCount, logCount})
			continue
		}

		// Checkpoint at frame entry, before any charge: a failing frame's
		// context — its state gas, plus any edits it made to earlier
		// receipts and the ownership map — restores to here.
		var (
			entryCtx      = frameCtx.Snapshot()
			frameSnapshot = st.state.Snapshot()
			logStart      = countLogs()
		)
		receipt, vmerr := st.executeFrame(frameCtx, frame, caller)
		if vmerr != nil {
			// Discard the frame's effects, including the pre-warming of the
			// frame's resolved target, and roll back the frame context.
			st.state.RevertToSnapshot(frameSnapshot)
			frameCtx.RestoreSnapshot(entryCtx)
			// Public-mempool validation rejects every failed prefix frame,
			// including a DEFAULT deploy that block execution can tolerate.
			if st.prefixOnly {
				return nil, nil, fmt.Errorf("%w: validation prefix frame failed", ErrFrameTxInvalidExecution)
			}
			// A failing VERIFY frame — reverting or halting exceptionally —
			// invalidates the whole transaction.
			if frame.Mode == types.ModeVerify {
				return nil, nil, fmt.Errorf("%w: VERIFY frame failed", ErrFrameTxInvalidExecution)
			}
		} else {
			// Each frame of a frame transaction is a top-level frame: write
			// the delegations SETSELFDELEGATE recorded in it (EIP-7851). The
			// write is one of the frame's journaled state changes, so an
			// atomic batch unrolled later takes it back with the rest.
			st.state.ApplyPendingDelegations()
		}
		frameCtx.Receipts = append(frameCtx.Receipts, receipt)
		logRanges = append(logRanges, frameLogRange{logStart, countLogs()})

		if receipt.Status == frameStatusFailed && inBatch {
			// Unroll the atomic batch: restore the state and the frame
			// context to the condition immediately before the batch began —
			// undoing, with the batch's state changes, the refills its
			// frames applied to pre-batch receipts — and re-append the
			// receipts of the executed batch frames keeping their status
			// and execution gas, with their logs emptied and their state
			// gas zeroed. The gas the batch frames consumed remains
			// charged, since their receipts keep it.
			st.state.RevertToSnapshot(batchSnapshot)
			executed := append([]types.FrameReceipt{}, frameCtx.Receipts[batchStart:]...)
			frameCtx.RestoreSnapshot(batchCtx)
			for j, r := range executed {
				frameCtx.Receipts = append(frameCtx.Receipts, types.FrameReceipt{
					Status:  r.Status,
					GasUsed: r.GasUsed,
				})
				logRanges[batchStart+j] = frameLogRange{batchLogCount, batchLogCount}
			}
			if terminatesBatch {
				inBatch = false
			} else {
				skipBatch = true
			}
		} else if terminatesBatch {
			inBatch = false
		}
		if st.prefixOnly {
			// Check only after failure handling has restored any reverted
			// approvals. Never let an incomplete approval escape the
			// classifier's bounded validation prefix.
			if frameCtx.Payer != nil {
				st.prefixResult = FramePrefixResult{Payer: *frameCtx.Payer, PayerFrame: i, SenderHasCode: st.state.GetCodeSize(msg.From) != 0}
				return frameCtx.Payer, nil, nil
			}
			if i == st.prefixEnd {
				return nil, nil, fmt.Errorf("%w: validation prefix did not approve gas payment", ErrFrameTxInvalidExecution)
			}
		}
	}

	if frameCtx.Payer == nil {
		return nil, nil, fmt.Errorf("%w: no frame approved gas payment", ErrFrameTxInvalidExecution)
	}

	// Materialize the per-frame logs from the final log journal.
	logs := st.state.GetLogs(msg.TxHash, 0, common.Hash{}, 0)
	for i := range frameCtx.Receipts {
		frameLogs := []*types.Log{}
		if r := logRanges[i]; r.end > r.start && r.end <= len(logs) {
			frameLogs = logs[r.start:r.end]
		}
		frameCtx.Receipts[i].Logs = frameLogs
	}
	return frameCtx.Payer, frameCtx.Receipts, nil
}

// executeFrame runs a single frame as a top-level call and reduces its
// outcome to a receipt.
//
// Every frame is charged its resolved target's warm or cold access at frame
// entry, from its own execution gas budget, before anything else: resolving
// the target's code is how the protocol dispatches the frame. A VERIFY frame
// whose resolved target has no code then runs the protocol default code
// instead of an EVM, unless that target is a precompile, which dispatches in
// every mode, or a protocol verifier, which halts the frame exceptionally in
// every mode: only a proof frame, which VerifyFrameClaim evaluates instead, may
// target one. As with an ordinary CALL, a caller that cannot cover the
// transferred value fails the frame, consuming the gas charged so far; the
// remaining entry charges — the account charge for a value transfer reviving a
// dead account and the access for resolving a delegation — halt
// the frame exceptionally when a budget cannot cover them, consuming the
// execution budget whole.
//
// A failing frame reports zero state gas; the caller extends the rollback
// over the frame-entry charges by restoring the entry snapshots.
func (st *stateTransition) executeFrame(frameCtx *vm.FrameContext, frame *types.Frame, caller common.Address) (types.FrameReceipt, error) {
	var (
		target = frame.ResolvedTarget(frameCtx.Sender)
		budget = vm.NewFrameGasBudget(frame.GasLimits.Execution, frame.GasLimits.State)
	)
	// Charge the resolved target's access before it is warmed: under
	// EIP-7928 every account load is recorded in the block access list, so
	// an access the budget cannot cover must not happen at all.
	rules := st.evm.GetRules()
	coldCost := params.ColdAccountAccessCostEIP2929
	if rules.IsAmsterdam {
		coldCost = params.ColdAccountAccessAmsterdam
	}
	accessCost := coldCost
	if st.state.AddressInAccessList(target) {
		accessCost = params.WarmStorageReadCostEIP2929
	}
	if !budget.ChargeExecutionOnly(accessCost) {
		return types.FrameReceipt{Status: frameStatusFailed, GasUsed: frame.GasLimits.Execution}, vm.ErrOutOfGas
	}
	st.state.AddAddressToAccessList(target)

	// Resolving the target's code is how the protocol dispatches the frame;
	// the account read lands in the block access list even when a later
	// entry check fails the frame.
	code := st.state.GetCode(target)

	// As with an ordinary CALL, a caller that cannot cover the transferred
	// value fails the frame, consuming the gas charged so far.
	value := frame.Value
	if value == nil {
		value = new(uint256.Int)
	}
	if !value.IsZero() && st.state.GetBalance(caller).Cmp(value) < 0 {
		return types.FrameReceipt{
			Status:  frameStatusFailed,
			GasUsed: frame.GasLimits.Execution - budget.ExecutionGas,
		}, vm.ErrInsufficientBalance
	}
	if handled, vmerr := st.runDefaultFrame(frameCtx, target, code, &budget); handled {
		if vmerr != nil && vmerr != vm.ErrExecutionReverted {
			return types.FrameReceipt{Status: frameStatusFailed, GasUsed: frame.GasLimits.Execution}, vmerr
		}
		return frameReceipt(frame, budget, vmerr), vmerr
	}
	// A value transfer reviving a dead account is permanent state growth,
	// charged at the active fork rate before its code executes.
	if !value.IsZero() && st.state.Empty(target) {
		cost, err := types.FrameAccountGas(rules, st.evm.Context.CostPerStateByte, true, false)
		if err != nil {
			return types.FrameReceipt{Status: frameStatusFailed, GasUsed: frame.GasLimits.Execution}, vm.ErrGasUintOverflow
		}
		if _, ok := budget.Charge(vm.GasCosts{ExecutionGas: cost.Execution, StateGas: cost.State}); !ok {
			return types.FrameReceipt{Status: frameStatusFailed, GasUsed: frame.GasLimits.Execution}, vm.ErrOutOfGas
		}
	}
	// Resolving a delegation loads the delegated code: a warm or
	// cold account access from the frame's execution budget. A delegation at
	// a protocol verifier's address is not followed: the call halts anyway.
	if addr, ok := types.ParseDelegationForFork(code, rules.IsPtolemyII); ok && !st.evm.IsProtocolVerifier(target) {
		delegationCost := coldCost
		if st.state.AddressInAccessList(addr) {
			delegationCost = params.WarmStorageReadCostEIP2929
		}
		if !budget.ChargeExecutionOnly(delegationCost) {
			return types.FrameReceipt{Status: frameStatusFailed, GasUsed: frame.GasLimits.Execution}, vm.ErrOutOfGas
		}
		st.state.AddAddressToAccessList(addr)
		// Record the delegated code load in the block level access list.
		st.state.GetCode(addr)
	}

	var (
		leftover vm.GasBudget
		vmerr    error
	)
	if frame.Mode == types.ModeVerify {
		// Only VERIFY's APPROVE may bypass write protection.
		_, leftover, vmerr = st.evm.StaticCall(caller, target, frame.Data, budget)
	} else {
		_, leftover, vmerr = st.evm.Call(caller, target, frame.Data, budget, value)
	}
	return frameReceipt(frame, leftover, vmerr), vmerr
}

func frameReceipt(frame *types.Frame, leftover vm.GasBudget, vmerr error) types.FrameReceipt {
	receipt := types.FrameReceipt{
		Status:       frameStatusSuccess,
		GasUsed:      frame.GasLimits.Execution - leftover.ExecutionGas,
		StateGasUsed: frame.GasLimits.State - leftover.StateGas,
	}
	if vmerr != nil {
		receipt.Status = frameStatusFailed
		receipt.StateGasUsed = 0
	}
	return receipt
}
