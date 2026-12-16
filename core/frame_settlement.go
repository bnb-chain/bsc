// Copyright 2026 The go-ethereum Authors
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
	"math/big"

	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
)

// settleFrameGas charges the final receipts, including the execution spent by
// failed batches. Cross-frame state refills have already reduced the owning
// receipts, and skipped frames contribute no gas in either dimension.
func (st *stateTransition) settleFrameGas(receipts []types.FrameReceipt) (gasUsed, peakUsed uint64, usage *tracing.TxGasUsage, err error) {
	fc := st.evm.FrameContext
	if fc == nil || fc.Payer == nil {
		return 0, 0, nil, fmt.Errorf("%w: no frame approved gas payment", ErrFrameTxInvalidExecution)
	}
	q := &st.frameQuote
	if len(receipts) != len(st.msg.Frames) {
		return 0, 0, nil, fmt.Errorf("%w: got %d receipts for %d frames", ErrFrameTxInvalidExecution, len(receipts), len(st.msg.Frames))
	}
	// The quote bounds the sum of the signed budgets plus intrinsic gas.
	// Start from intrinsic rather than the execution reservation: the latter
	// may already include extra capacity to meet the calldata floor.
	execution, state := q.Intrinsic, uint64(0)
	for i, receipt := range receipts {
		limits := &st.msg.Frames[i].GasLimits
		if receipt.GasUsed > limits.Execution || receipt.StateGasUsed > limits.State {
			return 0, 0, nil, fmt.Errorf("%w: frame %d gas usage exceeds its budget", ErrFrameTxInvalidExecution, i)
		}
		execution += receipt.GasUsed
		state += receipt.StateGasUsed
	}
	// Refunds reduce the payer's execution charge only, never the state
	// charge. When state growth dominates, the refund can exceed execution.
	beforeRefund := execution + state
	refund := st.calcRefund(beforeRefund)
	payerExecution := max(q.Floor, execution-min(execution, refund))
	gasUsed = payerExecution + state
	peakUsed = max(beforeRefund, gasUsed)
	tip, returned, err := FrameFeeSplit(gasUsed, st.evm.Context.BaseFee, st.msg.GasTipCap, fc.MaxCost)
	if err != nil {
		return 0, 0, nil, err
	}
	// Before Amsterdam CheckGasLegacy reserved the entire budget. After
	// Amsterdam the block charges pre-refund execution and net state once.
	left := q.MaxGas - gasUsed
	if st.evm.GetRules().IsAmsterdam {
		block := tracing.Gas{Execution: max(q.Floor, execution), State: state}
		if err := st.gp.ChargeGasAmsterdam(block.Execution, block.State, gasUsed); err != nil {
			return 0, 0, nil, err
		}
		usage = &tracing.TxGasUsage{Block: block, Refund: refund}
	} else if err := st.gp.ChargeGasLegacy(left, gasUsed); err != nil {
		return 0, 0, nil, err
	}
	st.state.AddBalance(*fc.Payer, &returned, tracing.BalanceIncreaseGasReturn)
	st.state.AddBalance(consensus.SystemAddress, &tip, tracing.BalanceIncreaseRewardTransactionFee)
	if tracer := st.evm.Config.Tracer; tracer.HasGasHook() {
		// As in settleGas, carry the combined refundable gas in Execution.
		unused := q.MaxGas - beforeRefund
		tracer.EmitGasChange(tracing.Gas{Execution: unused}, tracing.Gas{Execution: unused + refund}, tracing.GasChangeTxRefunds)
		if left < unused+refund {
			tracer.EmitGasChange(tracing.Gas{Execution: unused + refund}, tracing.Gas{Execution: left}, tracing.GasChangeTxDataFloor)
		}
		if left > 0 {
			tracer.EmitGasChange(tracing.Gas{Execution: left}, tracing.Gas{}, tracing.GasChangeTxLeftOverReturned)
		}
	}
	return gasUsed, peakUsed, usage, nil
}

// FrameFeeSplit divides the APPROVE escrow after the base fee burn. Use the
// signed tip cap, not the rounded GASPRICE. BSC frames never purchase blob gas.
func FrameFeeSplit(gasUsed uint64, baseFee *big.Int, tipCap, escrow *uint256.Int) (tip, returned uint256.Int, err error) {
	gas := uint256.NewInt(gasUsed)
	var burned uint256.Int
	if baseFee != nil {
		if baseFee.Sign() < 0 || burned.SetFromBig(baseFee) {
			return tip, returned, fmt.Errorf("%w: invalid base fee %v", ErrFrameTxInvalidExecution, baseFee)
		}
		if _, overflow := burned.MulOverflow(&burned, gas); overflow || burned.Gt(escrow) {
			return tip, returned, fmt.Errorf("%w: base fee burn exceeds escrow", ErrFrameTxInvalidExecution)
		}
	}
	returned.Sub(escrow, &burned)
	if _, overflow := tip.MulOverflow(gas, tipCap); overflow || tip.Gt(&returned) {
		tip.Set(&returned)
	}
	returned.Sub(&returned, &tip)
	return tip, returned, nil
}
