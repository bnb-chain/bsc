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
	"sync/atomic"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
)

// Reorg recoveries are insertions but not new discoveries.
type announcement struct {
	tx    *types.Transaction
	reorg bool
}

// announcementQueue retains the latest acceptances in commit order. All
// operations except the published count are protected by the pool lock.
type announcementQueue struct {
	announces   []announcement
	enqueued    uint64
	published   atomic.Uint64 // Sent or dropped
	overflowing bool
	limit       int
}

func newAnnouncementQueue(slots uint64) announcementQueue {
	return announcementQueue{limit: int(4 * min(slots, (1<<20)/4))}
}

// push never waits on subscribers. A full queue drops the oldest acceptance.
func (q *announcementQueue) push(tx *types.Transaction, reorg bool) {
	if len(q.announces) == q.limit {
		if !q.overflowing {
			q.overflowing = true
			log.Warn("Framepool subscriber stalled, dropping oldest acceptance events", "queued", len(q.announces))
		}
		q.pop()
		q.published.Add(1)
		announceDroppedMeter.Mark(1)
	}
	q.announces = append(q.announces, announcement{tx: tx, reorg: reorg})
	q.enqueued++
	announceQueueGauge.Update(int64(len(q.announces)))
}

func (q *announcementQueue) pop() (announcement, bool) {
	if len(q.announces) == 0 {
		return announcement{}, false
	}
	item := q.announces[0]
	q.announces[0] = announcement{}
	q.announces = q.announces[1:]
	if len(q.announces) == 0 {
		q.announces, q.overflowing = nil, false
	}
	announceQueueGauge.Update(int64(len(q.announces)))
	return item, true
}

func (q *announcementQueue) discard() {
	q.published.Add(uint64(len(q.announces)))
	q.announces, q.overflowing = nil, false
	announceQueueGauge.Update(0)
}
