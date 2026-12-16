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
	"math/big"

	"github.com/ethereum/go-ethereum/log"
	"github.com/holiman/uint256"
)

// Slot accounting and the size cap match the BSC legacy pool.
const (
	txSlotSize = 32 * 1024
	txMaxSize  = 4 * txSlotSize
)

// Config contains the resource limits of the frame transaction pool. The pool
// keeps one executable transaction per sender and no queue, so the legacy
// pool's per-account and queue limits have no counterpart here. The minimum
// tip is shared with the other subpools through txpool.New.
type Config struct {
	GlobalSlots uint64 // Maximum number of 32 KiB transaction slots
	PriceBump   uint64 // Minimum percentage increase of both replacement fees
}

// DefaultConfig bounds pending transactions to 32 MiB and requires both
// replacement fee fields to increase by at least 10%.
var DefaultConfig = Config{
	GlobalSlots: 1024,
	PriceBump:   10,
}

func (config *Config) sanitize() Config {
	conf := *config
	if conf.GlobalSlots < 1 {
		log.Warn("Sanitizing invalid framepool slot cap", "provided", conf.GlobalSlots, "updated", DefaultConfig.GlobalSlots)
		conf.GlobalSlots = DefaultConfig.GlobalSlots
	}
	if conf.PriceBump < 1 {
		log.Warn("Sanitizing invalid framepool price bump", "provided", conf.PriceBump, "updated", DefaultConfig.PriceBump)
		conf.PriceBump = DefaultConfig.PriceBump
	}
	return conf
}

func (config *Config) bumped(old, next *uint256.Int) bool {
	if next.Cmp(old) <= 0 {
		return false
	}
	// Cross-multiply to avoid rounding a fractional percentage bump down and
	// to avoid wrapping even for a uint64 configuration or 256-bit fees.
	factor := new(big.Int).Add(new(big.Int).SetUint64(config.PriceBump), big.NewInt(100))
	threshold := new(big.Int).Mul(old.ToBig(), factor)
	return new(big.Int).Mul(next.ToBig(), big.NewInt(100)).Cmp(threshold) >= 0
}
