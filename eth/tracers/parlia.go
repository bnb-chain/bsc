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

package tracers

import (
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
)

// PrepareSystemTransaction prepares the system tail for tracing or replay.
// From PtolemyII, transfer the accumulated fees immediately before the
// validator deposit, not before a preceding initialization or slash.
func PrepareSystemTransaction(config *params.ChainConfig, engine consensus.Engine, block *types.Block, parentTime uint64, statedb *state.StateDB, tx *types.Transaction, before bool) bool {
	if tx.Type() == types.FrameTxType {
		return false
	}
	posa, ok := engine.(consensus.PoSA)
	if !ok {
		return false
	}
	if before {
		if system, _ := posa.IsSystemTransaction(tx, block.Header()); !system {
			return false
		}
		systemcontracts.TryUpdateBuildInSystemContract(config, block.Number(), parentTime, block.Time(), statedb, false)
	}
	transfer := before
	if config.IsPtolemyII(block.Number(), block.Time()) {
		to := tx.To()
		transfer = to != nil && *to == common.HexToAddress(systemcontracts.ValidatorContract) && tx.Value().Sign() > 0
	}
	if transfer {
		if balance := statedb.GetBalance(consensus.SystemAddress); !balance.IsZero() {
			statedb.SetBalance(consensus.SystemAddress, common.U2560, tracing.BalanceDecreaseBSCDistributeReward)
			statedb.AddBalance(block.Coinbase(), balance, tracing.BalanceIncreaseBSCDistributeReward)
		}
	}
	return true
}

// ReplayMessage reproduces Parlia's direct call and success-only nonce
// increment when advancing to a later transaction during debug replay.
// The caller performs transaction finalization.
func ReplayMessage(evm *vm.EVM, msg *core.Message, system bool) (uint64, error) {
	if system && !msg.IsFrameTx() {
		if evm.GetRules().IsPtolemyII && msg.To != nil {
			evm.SetTxContext(core.NewEVMTxContext(msg))
			nonce := evm.StateDB.GetNonce(msg.From)
			gas, err := core.ApplyParliaMessage(msg, evm)
			if err == nil {
				evm.StateDB.ApplyPendingDelegations()
				evm.StateDB.SetNonce(msg.From, nonce+1, tracing.NonceChangeEoACall)
			}
			return gas, err
		}
		msg.SkipNonceCheck().SkipEOACheck().SkipGasLimitCapCheck().SkipExecutionGasCapCheck()
	}
	result, err := core.ApplyMessage(evm, msg, nil)
	if err != nil {
		return 0, err
	}
	return result.UsedGas, nil
}

func traceSystemTx(evm *vm.EVM, msg *core.Message, tx *types.Transaction, txctx *Context) (err error) {
	hooks := evm.Config.Tracer
	if hooks.OnSystemTxStart != nil {
		hooks.OnSystemTxStart()
	}
	if hooks.OnSystemTxEnd != nil {
		defer hooks.OnSystemTxEnd()
	}
	if hooks.OnTxStart != nil {
		hooks.OnTxStart(evm.GetVMContext(), tx, msg.From)
	}
	var receipt *types.Receipt
	if hooks.OnTxEnd != nil {
		defer func() { hooks.OnTxEnd(receipt, err) }()
	}
	used, err := ReplayMessage(evm, msg, true)
	if err != nil {
		return err
	}
	evm.StateDB.Finalise(evm.GetRules())
	receipt = types.NewReceipt(nil, false, used)
	receipt.TxHash, receipt.GasUsed = tx.Hash(), used
	receipt.BlockNumber, receipt.BlockHash, receipt.TransactionIndex = evm.Context.BlockNumber, txctx.BlockHash, uint(txctx.TxIndex)
	receipt.Logs = evm.StateDB.GetLogs(tx.Hash(), evm.Context.BlockNumber.Uint64(), txctx.BlockHash, evm.Context.Time)
	receipt.Bloom = types.CreateBloom(receipt)
	return nil
}
