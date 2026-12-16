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

package vm

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

func TestFrameGasNestedBudget(t *testing.T) {
	cost := uint64(stateGasNewSlot)
	for _, tt := range []struct {
		name    string
		gas     GasBudget
		success bool
	}{
		{"short", NewFrameGasBudget(500000, cost-1), false},
		{"exact", NewFrameGasBudget(500000, cost), true},
		{"legacy-spill", NewGasBudget(500000, cost-1), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
			parent, child := common.BytesToAddress([]byte("parent")), common.BytesToAddress([]byte("child"))
			// Return the success bit of the child CALL.
			db.SetCode(parent, callCode(child, 0, []byte{0x60, 0, 0x52, 0x60, 0x20, 0x60, 0, 0xf3}), tracing.CodeChangeUnspecified)
			db.SetCode(child, sstore(0, 1), tracing.CodeChangeUnspecified)
			db.Finalise(params.Rules{IsEIP158: true})
			evm := amsterdam8037EVM(db)
			if tt.gas.NoSpill {
				evm.TxContext.FrameContext = &FrameContext{Frames: []types.Frame{{}}}
			}
			ret, left, err := evm.Call(common.Address{}, parent, nil, tt.gas, new(uint256.Int))
			if err != nil || len(ret) != 32 || (ret[31] == 1) != tt.success {
				t.Fatalf("CALL returned %x, %v", ret, err)
			}
			if got := db.GetState(child, common.Hash{}); (got != (common.Hash{})) != tt.success {
				t.Fatalf("unexpected storage %x", got)
			}
			if tt.gas.NoSpill && (left.Spilled != 0 || !left.NoSpill) {
				t.Fatalf("lost isolation: %+v", left)
			}
			if tt.success && left.UsedStateGas != stateGasNewSlot || !tt.success && (left.UsedStateGas != 0 || left.StateGas != tt.gas.StateGas || len(evm.TxContext.FrameContext.ChargeOwners) != 0) {
				t.Fatalf("state charge: %+v", left)
			}
		})
	}
	g := NewFrameGasBudget(500000, cost-1)
	child := g.ForwardAll()
	if !child.NoSpill || child.CanAfford(GasCosts{StateGas: cost}) {
		t.Fatal("forwarded child borrowed execution gas")
	}
}

func TestFrameGasRefundOwner(t *testing.T) {
	cost := uint64(stateGasNewSlot)
	for _, mode := range []string{"success", "revert", "batch", "same-frame"} {
		t.Run(mode, func(t *testing.T) {
			self := common.BytesToAddress([]byte("owner"))
			db, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
			code := sstore(0, 1)
			if mode == "same-frame" {
				code = append(code, sstore(0, 0)...)
			}
			db.SetCode(self, code, tracing.CodeChangeUnspecified)
			db.Finalise(params.Rules{IsEIP158: true})
			evm := amsterdam8037EVM(db)
			fc := &FrameContext{Frames: []types.Frame{{}, {}}}
			evm.TxContext.FrameContext = fc
			_, gas, err := evm.Call(common.Address{}, self, nil, NewFrameGasBudget(500000, cost), new(uint256.Int))
			if err != nil {
				t.Fatal(err)
			}
			if mode == "same-frame" {
				if gas.UsedStateGas != 0 || gas.StateGas != cost || len(fc.ChargeOwners) != 0 {
					t.Fatalf("same-frame refund: %+v", gas)
				}
				return
			}
			if gas.UsedStateGas != stateGasNewSlot || gas.StateGas != 0 {
				t.Fatalf("creation: %+v", gas)
			}
			fc.Receipts = append(fc.Receipts, types.FrameReceipt{StateGasUsed: cost})
			fc.CurrentFrame = 1
			clearCode := sstore(0, 0)
			if mode == "revert" {
				clearCode = append(clearCode, 0x60, 0, 0x60, 0, 0xfd)
			}
			db.SetCode(self, clearCode, tracing.CodeChangeUnspecified)
			snap, approvals := db.Snapshot(), fc.Snapshot()
			_, gas, err = evm.Call(common.Address{}, self, nil, NewFrameGasBudget(500000, 0), new(uint256.Int))
			if mode == "revert" && err != ErrExecutionReverted || mode != "revert" && err != nil {
				t.Fatalf("clear: %v", err)
			}
			if gas.StateGas != 0 || gas.UsedStateGas != 0 || gas.Spilled != 0 {
				t.Fatalf("refill leaked: %+v", gas)
			}
			if mode == "batch" {
				db.RevertToSnapshot(snap)
				fc.RestoreSnapshot(approvals)
			}
			_, owned := fc.ChargeOwners[FrameChargeKey{Address: self}]
			changed := db.GetState(self, common.Hash{}) != (common.Hash{})
			if mode == "success" {
				if owned || changed || fc.Receipts[0].StateGasUsed != 0 {
					t.Fatal("owner was not refunded")
				}
			} else if !owned || !changed || fc.Receipts[0].StateGasUsed != cost {
				t.Fatal("rollback lost state charge or owner")
			}
		})
	}
}
