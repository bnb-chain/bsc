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

package framepool

import (
	"cmp"
	"container/heap"
	"errors"
	"math"
	"math/big"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
)

func TestFrameLimits(t *testing.T) {
	cfg := new(Config).sanitize()
	if cfg != DefaultConfig || txMaxSize != 128*1024 || cfg.bumped(uint256.NewInt(100), uint256.NewInt(109)) || !cfg.bumped(uint256.NewInt(100), uint256.NewInt(110)) || cfg.bumped(uint256.NewInt(101), uint256.NewInt(111)) {
		t.Fatal("incorrect default limits or fractional price bump")
	}
	for _, tc := range []struct{ bytes, slots int }{{0, 1}, {txSlotSize, 2}, {3 * txSlotSize, 4}, {txMaxSize, 5}} {
		tx := types.NewTx(&types.LegacyTx{Data: make([]byte, tc.bytes)})
		if got := numSlots(tx); got != uint64(tc.slots) {
			t.Fatalf("encoded size %d: got %d slots, want %d", tx.Size(), got, tc.slots)
		}
	}
	updatePoolMetrics(1, 2)
	pooltipGauge.Update(3)
	if pendingGauge.Snapshot().Value() != 1 || slotusedGauge.Snapshot().Value() != 2 || pooltipGauge.Snapshot().Value() != 3 {
		t.Fatal("pool gauges do not match usage")
	}
	updatePoolMetrics(0, 0)
	pooltipGauge.Update(0)
}

func TestFrameEviction(t *testing.T) {
	config, head := simulationConfig(false)
	entry := func(nonce, tip, expiry uint64) *frameTx {
		tx := types.NewTx(&types.FrameTx{Sender: simulationSender, ChainID: uint256.MustFromBig(config.ChainID), Nonce: nonce,
			Frames: []types.Frame{verifyFrame(types.ApproveExecutionAndPayment)},
			Fees:   types.Fees{MaxFee: uint256.NewInt(1_000_000), MaxPriorityFeePerGas: uint256.NewInt(tip)}})
		q, err := tx.FrameGasQuote(config.Rules(head.Number, true, head.Time), nil)
		if err != nil {
			t.Fatal(err)
		}
		f := &frameTx{tx: tx, sender: *tx.FrameSender(), simResult: new(simResult), index: -1}
		f.prefix, err = ClassifyPrefix(tx.Frames(), f.sender)
		if err != nil {
			t.Fatal(err)
		}
		if expiry != 0 {
			f.expiryDeadline = &expiry
		}
		f.setQuote(q, big.NewInt(1))
		if f.maxGas != q.MaxGas || f.executionGas != q.Execution || f.feeCap.Uint64() != 1_000_000/q.MaxGas || f.maxCost.Uint64() != 1_000_000 || f.tipCap.Uint64() != tip || f.prefix.Payer != f.sender {
			t.Fatal("pricing did not use the PtolemyII quote")
		}
		return f
	}
	var h evictHeap
	low, high := entry(1, 1, 0), entry(2, 2, 0)
	if victims, err := h.capacityVictims(low, nil, 0, 1, true); err != nil || len(victims) != 0 {
		t.Fatal("empty pool refused first transaction")
	}
	heap.Push(&h, low)
	heap.Push(&h, high)
	if victims, err := h.capacityVictims(high, low, 2, 2, true); err != nil || len(victims) != 0 {
		t.Fatal("replacement did not credit old slots")
	}
	if _, err := h.capacityVictims(entry(3, 1, 0), nil, 2, 2, true); !errors.Is(err, txpool.ErrUnderpriced) {
		t.Fatal("hash tie-break improved admission priority")
	}
	expiring, expiring2 := entry(4, 2, 100), entry(5, 2, 100)
	heap.Push(&h, expiring2)
	heap.Push(&h, expiring)
	first, second := expiring, expiring2
	if cmp.Compare(first.tx.Hash().Hex(), second.tx.Hash().Hex()) > 0 {
		first, second = second, first
	}
	if victims, err := h.capacityVictims(high, nil, 4, 4, true); err != nil || len(victims) != 1 || victims[0] != first || h.Len() != 4 {
		t.Fatal("capacity check failed or modified the live heap")
	}
	c := evictionCursor{heap: h, front: []int{0}}
	var got []*frameTx
	for v := c.next(); v != nil; v = c.next() {
		got = append(got, v)
	}
	if !slices.Equal(got, []*frameTx{first, second, low, high}) {
		t.Fatal("nondeterministic eviction order")
	}
	low.effectiveTip.SetInt64(5)
	heap.Fix(&h, low.index)
	heap.Remove(&h, first.index)
	if first.index != -1 || heap.Pop(&h) != second || heap.Pop(&h) != high || heap.Pop(&h) != low || h.Len() != 0 {
		t.Fatal("heap indexes not maintained")
	}
}

func TestFrameAnnouncements(t *testing.T) {
	if q := newAnnouncementQueue(math.MaxUint64); q.limit != 1<<20 {
		t.Fatal("overflowing announcement limit")
	}
	q := newAnnouncementQueue(1)
	tx := types.NewTx(&types.LegacyTx{})
	for i := range 6 {
		q.push(tx, i%2 == 1)
	}
	if len(q.announces) != 4 || q.enqueued != 6 || q.published.Load() != 2 || !q.overflowing {
		t.Fatal("incorrect queue overflow accounting")
	}
	for i := range 4 {
		item, ok := q.pop()
		if !ok || item.tx != tx || item.reorg != (i%2 == 1) {
			t.Fatal("queue lost insertion source or commit order")
		}
		q.published.Add(1)
	}
	if _, ok := q.pop(); ok || q.overflowing || q.announces != nil {
		t.Fatal("empty queue retained events")
	}
	q.push(tx, false)
	q.discard()
	if q.published.Load() != q.enqueued || announceQueueGauge.Snapshot().Value() != 0 {
		t.Fatal("dropped notifications not accounted for")
	}
}
