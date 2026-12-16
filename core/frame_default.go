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
	"bytes"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
)

// runDefaultFrame dispatches the EIP-8141 default code after the target
// access and balance checks. The bool reports whether the default code
// handled this frame. Native addresses retain their regular dispatch.
func (st *stateTransition) runDefaultFrame(fc *vm.FrameContext, target common.Address, code []byte, budget *vm.GasBudget) (bool, error) {
	if len(code) != 0 || st.evm.IsProtocolVerifier(target) || st.evm.IsPrecompile(target) {
		return false, nil
	}
	frame := &fc.Frames[fc.CurrentFrame]
	switch frame.Mode {
	case types.ModeVerify:
		allowed := frame.Flags & types.ApproveScopeMask
		if allowed == types.ApproveNone || len(frame.Data) != 0 || !fc.ProvesSecp256k1Signature(target) {
			return true, vm.ErrExecutionReverted
		}
		return true, vm.FrameApprove(st.evm, fc, budget, allowed)
	case types.ModeSender:
		if target == fc.Sender && bytes.HasPrefix(frame.Data, types.FrameTxSetDelegateSelector) {
			return true, st.runDefaultSetDelegateFrame(fc, frame, budget)
		}
	}
	return false, nil
}

// runDefaultSetDelegateFrame writes the EIP-7851 marker for a codeless
// sender. Creation is priced at this point because payment approval may
// already have created the account by incrementing the sender's nonce.
func (st *stateTransition) runDefaultSetDelegateFrame(fc *vm.FrameContext, frame *types.Frame, budget *vm.GasBudget) error {
	if len(frame.Data) != types.FrameTxSetDelegateDataLength || !fc.ProvesSecp256k1Signature(fc.Sender) {
		return vm.ErrExecutionReverted
	}
	delegate := common.BytesToAddress(frame.Data[len(types.FrameTxSetDelegateSelector):])
	if delegate == (common.Address{}) {
		return vm.ErrExecutionReverted
	}
	cost, err := types.FrameAccountGas(st.evm.GetRules(), st.evm.Context.CostPerStateByte, st.state.Empty(fc.Sender), true)
	if err != nil {
		return vm.ErrGasUintOverflow
	}
	if _, ok := budget.Charge(vm.GasCosts{ExecutionGas: cost.Execution, StateGas: cost.State}); !ok {
		return vm.ErrOutOfGas
	}
	st.state.SetPendingDelegation(fc.Sender, delegate)
	return nil
}
