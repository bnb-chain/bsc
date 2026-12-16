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

import "github.com/ethereum/go-ethereum/metrics"

var (
	pendingGauge  = metrics.NewRegisteredGauge("framepool/pending", nil)
	slotusedGauge = metrics.NewRegisteredGauge("framepool/slotused", nil)
	pooltipGauge  = metrics.NewRegisteredGauge("framepool/pooltip", nil)

	announceQueueGauge   = metrics.NewRegisteredGauge("framepool/announce/queued", nil)
	announceDroppedMeter = metrics.NewRegisteredMeter("framepool/announce/dropped", nil)
)

func updatePoolMetrics(pending int, slots uint64) {
	pendingGauge.Update(int64(pending))
	slotusedGauge.Update(int64(slots))
}
