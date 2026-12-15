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
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/event"
)

type blockImportSubscriber struct {
	events chan<- BlockImportStartedEvent
}

// SubscribeBlockImportStartedEvent subscribes to opportunities to build a child block
// in parallel with parent import. If ch cannot accept an event immediately,
// that opportunity is skipped. Each event has a buffered result channel
// so import can always report its outcome.
func (bc *BlockChain) SubscribeBlockImportStartedEvent(ch chan<- BlockImportStartedEvent) event.Subscription {
	subscriber := &blockImportSubscriber{events: ch}
	bc.blockImportMu.Lock()
	if bc.blockImportSubscribers == nil {
		bc.blockImportSubscribers = make(map[*blockImportSubscriber]struct{})
	}
	bc.blockImportSubscribers[subscriber] = struct{}{}
	bc.blockImportMu.Unlock()

	sub := event.NewSubscription(func(unsub <-chan struct{}) error {
		<-unsub
		bc.blockImportMu.Lock()
		delete(bc.blockImportSubscribers, subscriber)
		bc.blockImportMu.Unlock()
		return nil
	})
	tracked := bc.scope.Track(sub)
	if tracked == nil {
		sub.Unsubscribe()
	}
	return tracked
}

func (bc *BlockChain) notifyBlockImportStarted(block *types.Block, ancestor *types.Header) []chan error {
	bc.blockImportMu.Lock()
	defer bc.blockImportMu.Unlock()

	var outcomes []chan error
	for subscriber := range bc.blockImportSubscribers {
		result := make(chan error, 1)
		ev := BlockImportStartedEvent{
			Block:    block,
			Ancestor: types.CopyHeader(ancestor),
			Result:   result,
		}
		select {
		case subscriber.events <- ev:
			outcomes = append(outcomes, result)
		default:
		}
	}
	return outcomes
}
