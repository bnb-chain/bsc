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
	"errors"
	"math"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

func pricedFrame(limits Limits) *FrameTx {
	return &FrameTx{
		ChainID: uint256.NewInt(56),
		Sender:  common.Address{1},
		Frames:  []Frame{{Mode: ModeSender, Value: new(uint256.Int), GasLimits: limits}},
		Fees:    Fees{MaxFee: uint256.NewInt(250000), MaxPriorityFeePerGas: uint256.NewInt(3)},
	}
}

func TestFrameGasQuote(t *testing.T) {
	p := params.Rules{IsInBSC: true, IsPtolemyII: true}
	a := p
	a.IsAmsterdam = true
	payload := pricedFrame(Limits{Execution: 1000})
	tx := NewTx(payload)
	hash, contextFree := tx.Hash(), tx.Gas()
	for _, rules := range []params.Rules{{IsInBSC: true}, {IsInBSC: true, IsAmsterdam: true}} {
		if _, err := tx.FrameGasQuote(rules, nil); !errors.Is(err, ErrTxTypeNotSupported) {
			t.Fatalf("frame enabled before PtolemyII: %v", err)
		}
	}
	for _, rules := range []params.Rules{p, a, p} {
		q, err := tx.FrameGasQuote(rules, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := uint64(21475)
		if rules.IsAmsterdam {
			want = 12475
		}
		if q.Intrinsic != want || q.Execution != want+1000 || q.Execution != q.MaxGas || q.State != 0 {
			t.Fatalf("Amsterdam=%t: %+v", rules.IsAmsterdam, q)
		}
		if tx.Hash() != hash || tx.Gas() != contextFree {
			t.Fatal("fork state leaked into payload")
		}
	}
	if _, err := NewTx(&LegacyTx{}).FrameGasQuote(p, nil); !errors.Is(err, ErrTxTypeNotSupported) {
		t.Fatal(err)
	}
	payload.Frames[0].GasLimits.State = 1
	if _, err := NewTx(payload).FrameGasQuote(p, nil); !errors.Is(err, ErrFrameTxInvalidFormat) {
		t.Fatalf("P accepted state gas: %v", err)
	}
	if q, err := NewTx(payload).FrameGasQuote(a, nil); err != nil || q.State != 1 || q.Execution+1 != q.MaxGas {
		t.Fatalf("A: %+v, %v", q, err)
	}
	payload.BlobVersionedHashes = []common.Hash{{1}}
	if _, err := NewTx(payload).FrameGasQuote(a, nil); !errors.Is(err, ErrFrameTxBlobsNotSupported) {
		t.Fatalf("A accepted blob hashes: %v", err)
	}
}

func TestFrameGasTransfer(t *testing.T) {
	sender := common.Address{1}
	other := common.Address{}
	for _, tc := range []struct {
		target *common.Address
		value  uint64
		p, a   uint64
	}{
		{nil, 1, 21475, 12475},
		{&sender, 1, 21475, 12475},
		{&other, 0, 21475, 12475},
		{&other, 1, 30475, 18475},
	} {
		payload := pricedFrame(Limits{})
		payload.Frames[0].Target = tc.target
		payload.Frames[0].Value.SetUint64(tc.value)
		tx := NewTx(payload)
		for _, a := range []bool{false, true} {
			want := tc.p
			if a {
				want = tc.a
			}
			q, err := tx.FrameGasQuote(params.Rules{IsInBSC: true, IsPtolemyII: true, IsAmsterdam: a}, nil)
			if err != nil || q.Intrinsic != want {
				t.Fatalf("Amsterdam=%t, target=%v, value=%d: intrinsic=%d, error=%v", a, tc.target, tc.value, q.Intrinsic, err)
			}
		}
	}
}

func TestFrameGasLimits(t *testing.T) {
	for _, a := range []bool{false, true} {
		rules := params.Rules{IsInBSC: true, IsPtolemyII: true, IsAmsterdam: a}
		intrinsic := uint64(21475)
		if a {
			intrinsic = 12475
		}
		exact := params.MaxTxGas - intrinsic
		tx := NewTx(pricedFrame(Limits{Execution: exact}))
		if q, err := tx.FrameGasQuote(rules, nil); err != nil || q.Execution != params.MaxTxGas {
			t.Fatalf("cap: %+v, %v", q, err)
		}
		for _, execution := range []uint64{exact + 1, math.MaxUint64} {
			tx := NewTx(pricedFrame(Limits{Execution: execution}))
			if _, err := tx.FrameGasQuote(rules, nil); !errors.Is(err, ErrFrameTxInvalidFormat) {
				t.Fatalf("execution %d: %v", execution, err)
			}
		}
	}
	a := params.Rules{IsInBSC: true, IsPtolemyII: true, IsAmsterdam: true}
	for _, state := range []uint64{50_000_000, math.MaxUint64 - 15_000_000} {
		tx := NewTx(pricedFrame(Limits{Execution: 15_000_000 - 12475, State: state}))
		q, err := tx.FrameGasQuote(a, nil)
		if err != nil || q.Execution != 15_000_000 || q.State != state || q.MaxGas != 15_000_000+state {
			t.Fatalf("independent reservations: %+v, %v", q, err)
		}
	}
	overflow := NewTx(pricedFrame(Limits{State: math.MaxUint64 - 12475}))
	// The intrinsic sum fits but the encoded-frame floor plus state overflows.
	if _, err := overflow.FrameGasQuote(a, nil); !errors.Is(err, ErrFrameTxInvalidFormat) {
		t.Fatalf("floor overflow: %v", err)
	}
	floor := pricedFrame(Limits{})
	floor.Frames[0].Data = make([]byte, params.MaxTxGas/64)
	tx := NewTx(floor)
	if _, err := tx.FrameGasQuote(a, nil); !errors.Is(err, ErrFrameTxInvalidFormat) {
		t.Fatalf("floor above cap: %v", err)
	}
	a.IsAmsterdam = false
	if _, err := tx.FrameGasQuote(a, nil); err != nil {
		t.Fatalf("Amsterdam floor used before activation: %v", err)
	}
}

func TestFrameFeeBudget(t *testing.T) {
	rules := params.Rules{IsInBSC: true, IsPtolemyII: true}
	payload := pricedFrame(Limits{Execution: 100000 - 21475})
	for _, tc := range []struct {
		base, maxFee, tip        uint64
		cost, priority, gasPrice uint64
	}{
		{0, 250000, 3, 250000, 250000, 2},
		{1, 250001, 3, 250001, 150001, 2},
		{2, 200000, 3, 200000, 0, 2},
		{2, 500003, 3, 500000, 300000, 5},
		{0, 0, 0, 0, 0, 0},
	} {
		payload.Fees = Fees{MaxFee: uint256.NewInt(tc.maxFee), MaxPriorityFeePerGas: uint256.NewInt(tc.tip)}
		q, err := NewTx(payload).FrameGasQuote(rules, uint256.NewInt(tc.base))
		if err != nil || q.MaxGas != 100000 || !q.MaxCost.Eq(uint256.NewInt(tc.cost)) || !q.MaxPriorityFee.Eq(uint256.NewInt(tc.priority)) || !q.GasPrice.Eq(uint256.NewInt(tc.gasPrice)) {
			t.Fatalf("case %+v: %+v, %v", tc, q, err)
		}
		if tip := q.EffectiveGasTip().Uint64(); tip != tc.gasPrice-tc.base {
			t.Fatalf("case %+v: effective gas tip %d", tc, tip)
		}
	}
	payload.Fees.MaxFee.SetUint64(199999)
	if _, err := NewTx(payload).FrameGasQuote(rules, uint256.NewInt(2)); !errors.Is(err, ErrGasFeeCapTooLow) {
		t.Fatalf("short budget: %v", err)
	}
	payload.Fees.MaxFee.SetAllOne()
	payload.Fees.MaxPriorityFeePerGas.SetAllOne()
	tx := NewTx(payload)
	if _, err := tx.FrameGasQuote(rules, new(uint256.Int).SetAllOne()); !errors.Is(err, ErrGasFeeCapTooLow) {
		t.Fatalf("base fee overflow: %v", err)
	}
	q, err := tx.FrameGasQuote(rules, uint256.NewInt(1))
	available := new(uint256.Int).Sub(payload.Fees.MaxFee, uint256.NewInt(100000))
	if err != nil || !q.MaxPriorityFee.Eq(available) || !q.MaxCost.Eq(payload.Fees.MaxFee) {
		t.Fatalf("tip saturation: %+v, %v", q, err)
	}
}

func TestFrameAccountGas(t *testing.T) {
	for _, tc := range []struct {
		amsterdam           bool
		create, write, both Limits
	}{
		{false, Limits{Execution: 25000}, Limits{Execution: 12500}, Limits{Execution: 37500}},
		{true, Limits{State: 183600}, Limits{Execution: 9000, State: 35190}, Limits{Execution: 9000, State: 218790}},
	} {
		rules := params.Rules{IsInBSC: true, IsPtolemyII: true, IsAmsterdam: tc.amsterdam}
		cost := func(empty, write bool, want Limits) Limits {
			t.Helper()
			got, err := FrameAccountGas(rules, 1530, empty, write)
			if err != nil || got != want {
				t.Fatalf("empty=%t write=%t: %+v, want %+v, error %v", empty, write, got, want, err)
			}
			return got
		}
		// Payment first creates the account via nonce. A delegation written
		// first creates it via code. The second operation sees a live account.
		create, write := cost(true, false, tc.create), cost(false, true, tc.write)
		both := cost(true, true, tc.both)
		cost(false, false, Limits{})
		if both.Execution != create.Execution+write.Execution || both.State != create.State+write.State {
			t.Fatal("incremental costs do not add up")
		}
	}
	rules := params.Rules{IsInBSC: true, IsPtolemyII: true, IsAmsterdam: true}
	if _, err := FrameAccountGas(rules, math.MaxUint64, true, true); err == nil {
		t.Fatal("state cost overflow")
	}
	if got, err := FrameAccountGas(rules, 0, true, true); err != nil || got != (Limits{Execution: 9000}) {
		t.Fatalf("wrong schedule at zero state byte price: %+v, %v", got, err)
	}
}

func TestSetSelfDelegateWriteGas(t *testing.T) {
	x, y := common.Address{1}, common.Address{2}
	for _, tc := range []struct {
		code            []byte
		pending, target common.Address
		changed         bool
	}{
		{AddressToDelegation(x), common.Address{}, x, true},
		{AddressToEIP7851Delegation(x), common.Address{}, x, false},
		{AddressToEIP7851Delegation(x), common.Address{}, y, true},
		{AddressToEIP7851Delegation(x), y, y, false},
		{AddressToEIP7851Delegation(x), y, x, true},
	} {
		for _, a := range []bool{false, true} {
			rules := params.Rules{IsInBSC: true, IsPtolemyII: true, IsAmsterdam: a}
			want := uint64(100)
			if tc.changed {
				if a {
					want = 9100
				} else {
					want = 12600
				}
			}
			got := params.WarmStorageReadCostEIP2929 + SetSelfDelegateWriteGas(rules, tc.code, tc.pending, tc.target)
			if got != want {
				t.Fatalf("Amsterdam=%t, change=%+v: got %d, want %d", a, tc, got, want)
			}
		}
	}
}
