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

package internal

import (
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
)

// FrameTrace is shared by the native call and opcode tracers. Its frame
// indices are transaction indices, independent of the number of EVM calls.
type FrameTrace struct {
	Frames   []Frame             `json:"frames"`
	Payer    *common.Address     `json:"payer"`
	GasUsage *tracing.TxGasUsage `json:"gasUsage,omitempty"`
}

type Frame struct {
	FrameIndex       int            `json:"frameIndex"`
	Mode             uint64         `json:"mode"`
	Caller           common.Address `json:"caller"`
	Origin           common.Address `json:"origin"`
	Target           common.Address `json:"target"`
	BatchStart       *int           `json:"batchStart,omitempty"`
	Status           uint64         `json:"status"`
	ExecutionGasUsed uint64         `json:"executionGasUsed"`
	StateGasUsed     uint64         `json:"stateGasUsed"`
	RolledBack       bool           `json:"rolledBack"`
	Call             any            `json:"call,omitempty"`
}

// NewFrameTrace also initializes the declared caller and target for skipped
// frames. Such entries never receive an EVM call or opcode.
func NewFrameTrace(tx *types.Transaction, from common.Address) *FrameTrace {
	if tx == nil || tx.Type() != types.FrameTxType {
		return nil
	}
	frames := tx.Frames()
	t := &FrameTrace{Frames: make([]Frame, len(frames))}
	var batch *int
	for i, f := range frames {
		caller := params.FrameTxEntryPoint
		if f.Mode == types.ModeSender {
			caller = from
		}
		if batch == nil && f.Flags&types.AtomicBatchFlag != 0 {
			batch = &i
		}
		t.Frames[i] = Frame{FrameIndex: i, Mode: f.Mode, Caller: caller, Origin: caller, Target: f.ResolvedTarget(from), BatchStart: batch}
		if f.Flags&types.AtomicBatchFlag == 0 {
			batch = nil
		}
	}
	return t
}

// Finish uses settled receipts, not per-call gas deltas. A later frame can
// return state gas to an earlier frame, or roll back its entire batch.
func (t *FrameTrace) Finish(receipt *types.Receipt) {
	t.Payer = receipt.Payer
	for i, r := range receipt.FrameReceipts {
		f := &t.Frames[i]
		f.Status, f.ExecutionGasUsed, f.StateGasUsed = r.Status, r.GasUsed, r.StateGasUsed
		if r.Status == types.ReceiptStatusFailed {
			f.RolledBack = true
			if f.BatchStart != nil {
				for j := *f.BatchStart; j < i; j++ {
					t.Frames[j].RolledBack = true
				}
			}
		}
	}
}
