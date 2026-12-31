package core

import (
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/event"
)

// SubscribeBlockImportStartedEvent registers a single miner for parallel builds.
// It returns nil if a subscriber already exists or the chain is closed.
// Events are skipped if the miner cannot receive them immediately.
func (bc *BlockChain) SubscribeBlockImportStartedEvent(ch chan<- BlockImportStartedEvent) event.Subscription {
	bc.blockImportMu.Lock()
	if ch == nil || bc.blockImportCh != nil {
		bc.blockImportMu.Unlock()
		return nil
	}
	bc.blockImportCh = ch
	bc.blockImportMu.Unlock()

	sub := event.NewSubscription(func(unsub <-chan struct{}) error {
		<-unsub
		bc.blockImportMu.Lock()
		bc.blockImportCh = nil
		bc.blockImportMu.Unlock()
		return nil
	})
	tracked := bc.scope.Track(sub)
	if tracked == nil {
		sub.Unsubscribe()
	}
	return tracked
}

func (bc *BlockChain) notifyBlockImportStarted(block *types.Block, ancestor *types.Header) chan error {
	bc.blockImportMu.Lock()
	defer bc.blockImportMu.Unlock()

	if bc.blockImportCh == nil {
		return nil
	}
	result := make(chan error, 1)
	select {
	case bc.blockImportCh <- BlockImportStartedEvent{Block: block, Ancestor: types.CopyHeader(ancestor), Result: result}:
		return result
	default:
		return nil
	}
}
