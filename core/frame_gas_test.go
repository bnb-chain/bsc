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
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

func TestFrameGasSettlementUsage(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		db, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
		db.AddRefund(15000)
		evm := vm.NewEVM(vm.BlockContext{BlockNumber: big.NewInt(1), Random: &common.Hash{}}, db, params.AllDevChainProtocolChanges, vm.Config{})
		pool := NewGasPool(100000)
		st := newStateTransition(evm, &Message{GasLimit: 100000, GasPrice: new(uint256.Int)}, pool)
		st.gasRemaining = vm.NewGasBudget(40000, 0)
		if amsterdam {
			st.gasRemaining.UsedStateGas = 20000
		} else if err := pool.CheckGasLegacy(100000); err != nil {
			t.Fatal(err)
		}
		used, peak, usage, err := st.settleGas(params.Rules{IsPrague: true, IsPtolemyII: true, IsAmsterdam: amsterdam}, 50000)
		if err != nil || used != 50000 || peak != 60000 || pool.CumulativeUsed() != used {
			t.Fatalf("settlement at Amsterdam=%t: used %d peak %d pool %d, %v", amsterdam, used, peak, pool.CumulativeUsed(), err)
		}
		if !amsterdam {
			if usage != nil || pool.Available(false) != 50000 {
				t.Fatal("unexpected pre-Amsterdam dimensions")
			}
			continue
		}
		want := tracing.Gas{Execution: 50000, State: 20000}
		if usage == nil || usage.Block != want || usage.Refund != 12000 || pool.CumulativeExecution() != want.Execution || pool.CumulativeState() != want.State {
			t.Fatalf("incorrect settlement: %+v, pool %+v", usage, pool)
		}
	}
}
