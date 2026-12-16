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

package types

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/holiman/uint256"
)

// FrameGasQuote prices a frame transaction for a specific candidate block.
// Execution and State are independent block reservations. MaxPriorityFee
// is the total tip budget in wei. GasPrice is the rounded per-gas EVM view.
type FrameGasQuote struct {
	Intrinsic, Floor                  uint64
	Execution, State                  uint64
	MaxGas                            uint64
	MaxCost, MaxPriorityFee, GasPrice uint256.Int
}

// EffectiveGasTip returns the rounded per-gas tip used by fee queries
// and tracers. Settlement retains the full precision of the escrow.
func (q *FrameGasQuote) EffectiveGasTip() *big.Int {
	return new(uint256.Int).Div(&q.MaxPriorityFee, uint256.NewInt(q.MaxGas)).ToBig()
}

// FrameGasQuote checks the static BSC rules and derives the gas reservation
// and escrow. A nil base fee denotes zero. The result is never cached on tx.
func (tx *Transaction) FrameGasQuote(rules params.Rules, baseFee *uint256.Int) (FrameGasQuote, error) {
	ftx, ok := tx.inner.(*FrameTx)
	if !ok {
		return FrameGasQuote{}, ErrTxTypeNotSupported
	}
	if err := ftx.ValidateStaticBSC(rules); err != nil {
		return FrameGasQuote{}, err
	}
	execution, state := FrameTxBudgetTotals(ftx.Frames)
	if !rules.IsAmsterdam && state != 0 {
		return FrameGasQuote{}, fmt.Errorf("%w: state gas before Amsterdam", ErrFrameTxInvalidFormat)
	}
	base, transfer := params.TxGas, params.CallValueTransferGas
	if rules.IsAmsterdam {
		base, transfer = params.FrameTxIntrinsicGas, params.TxValueCost2780
	}
	intrinsic, err := frameTxIntrinsicGas(ftx.Frames, ftx.Sender, base, transfer)
	if err != nil {
		return FrameGasQuote{}, err
	}
	if math.MaxUint64-intrinsic < execution {
		return FrameGasQuote{}, fmt.Errorf("%w: total frame gas too high", ErrFrameTxInvalidFormat)
	}
	var floor uint64
	if rules.IsAmsterdam {
		floor, err = FrameTxFloorGas(ftx.Frames)
	} else {
		floor, err = frameTxFloorGasPtolemyII(ftx.Frames)
	}
	if err != nil {
		return FrameGasQuote{}, err
	}
	execution = max(intrinsic+execution, floor)
	if execution > params.MaxTxGas {
		return FrameGasQuote{}, fmt.Errorf("%w: transaction gas limit too high (cap: %d, derived execution gas: %d)", ErrFrameTxInvalidFormat, params.MaxTxGas, execution)
	}
	if math.MaxUint64-execution < state {
		return FrameGasQuote{}, fmt.Errorf("%w: total frame gas too high", ErrFrameTxInvalidFormat)
	}
	quote := FrameGasQuote{Intrinsic: intrinsic, Floor: floor, Execution: execution, State: state, MaxGas: execution + state}
	if err := quote.price(ftx.Fees, baseFee); err != nil {
		return FrameGasQuote{}, err
	}
	return quote, nil
}

// price caps the full tip product before dividing to obtain GASPRICE. This
// keeps the remainder in escrow. BSC frame transactions never buy blob gas.
func (q *FrameGasQuote) price(fees Fees, baseFee *uint256.Int) error {
	if baseFee == nil {
		baseFee = new(uint256.Int)
	}
	gas := uint256.NewInt(q.MaxGas)
	if _, overflow := q.MaxCost.MulOverflow(gas, baseFee); overflow || fees.MaxFee.Lt(&q.MaxCost) {
		return ErrGasFeeCapTooLow
	}
	available := new(uint256.Int).Sub(fees.MaxFee, &q.MaxCost)
	if _, overflow := q.MaxPriorityFee.MulOverflow(gas, fees.MaxPriorityFeePerGas); overflow || q.MaxPriorityFee.Gt(available) {
		q.MaxPriorityFee.Set(available)
	}
	// Both sums are bounded by max_fee since the base cost is covered
	// and MaxGas includes the nonzero intrinsic cost.
	q.MaxCost.Add(&q.MaxCost, &q.MaxPriorityFee)
	q.GasPrice.Div(&q.MaxCost, gas)
	return nil
}

// frameTokenCounter counts tokens as the RLP encoder emits the individual
// frame fields and list headers. No outer list is encoded.
type frameTokenCounter uint64

func (c *frameTokenCounter) Write(b []byte) (int, error) {
	if uint64(len(b)) > (math.MaxUint64-uint64(*c))/params.TxTokenPerNonZeroByte {
		return 0, errors.New("gas uint64 overflow")
	}
	zeros := uint64(bytes.Count(b, []byte{0}))
	*c += frameTokenCounter(uint64(len(b))*params.TxTokenPerNonZeroByte - zeros*(params.TxTokenPerNonZeroByte-1))
	return len(b), nil
}

func frameTxFloorGasPtolemyII(frames []Frame) (uint64, error) {
	var tokens frameTokenCounter
	for i := range frames {
		frame := &frames[i]
		if err := rlp.Encode(&tokens, frame); err != nil {
			return 0, err
		}
		if frame.Mode == ModeProof {
			// Remove the zero-byte discount only from the witness. The
			// original key, message and RLP length prefixes are still priced.
			_, proof := splitProofData(frame.Data)
			zeros := uint64(bytes.Count(proof, []byte{0}))
			if zeros > (math.MaxUint64-uint64(tokens))/(params.TxTokenPerNonZeroByte-1) {
				return 0, errors.New("gas uint64 overflow")
			}
			tokens += frameTokenCounter(zeros * (params.TxTokenPerNonZeroByte - 1))
		}
	}
	if uint64(tokens) > (math.MaxUint64-params.TxGas)/params.TxCostFloorPerToken {
		return 0, errors.New("gas uint64 overflow")
	}
	return params.TxGas + uint64(tokens)*params.TxCostFloorPerToken, nil
}

// FrameAccountGas prices the account creation and optional delegation write
// at the moment of a transfer, payment approval or default set-delegate.
// Pass the account's current emptiness, including earlier frame effects.
func FrameAccountGas(rules params.Rules, costPerStateByte uint64, empty, write bool) (Limits, error) {
	if !rules.IsPtolemyII {
		return Limits{}, ErrTxTypeNotSupported
	}
	var cost Limits
	if !rules.IsAmsterdam {
		if empty {
			cost.Execution = params.CallNewAccountGas
		}
		if write {
			cost.Execution += params.SetSelfDelegateWriteGasPtolemyII
		}
		return cost, nil
	}
	var size uint64
	if empty {
		size = params.AccountCreationSize
	}
	if write {
		cost.Execution = params.SetSelfDelegateWriteGas
		size += params.AuthorizationCreationSize
	}
	if size != 0 && costPerStateByte > math.MaxUint64/size {
		return Limits{}, errors.New("gas uint64 overflow")
	}
	cost.State = size * costPerStateByte
	return cost, nil
}

// SetSelfDelegateWriteGas returns the dynamic charge of SETSELFDELEGATE.
// The opcode charges the 100 gas warm access separately. A pending target
// supersedes the original code, including a change of prefix alone.
func SetSelfDelegateWriteGas(rules params.Rules, code []byte, pending, target common.Address) uint64 {
	if pending != (common.Address{}) {
		if pending == target {
			return 0
		}
	} else if bytes.Equal(code, AddressToEIP7851Delegation(target)) {
		return 0
	}
	if rules.IsAmsterdam {
		return params.SetSelfDelegateWriteGas
	}
	return params.SetSelfDelegateWriteGasPtolemyII
}
