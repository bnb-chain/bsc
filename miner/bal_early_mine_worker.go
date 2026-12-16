package miner

import (
	"errors"
	"time"

	mapset "github.com/deckarep/golang-set/v2"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
)

const (
	earlyHandoffBudget = time.Millisecond
	earlyRefillDelay   = 8 * time.Millisecond
)

// fillEarlyTransactions keeps a single candidate across parent import.
func (w *worker) fillEarlyTransactions(e *earlyWork, env *environment) error {
	if err := env.state.Error(); err != nil {
		return err
	}
	delay := e.chain.Engine().Delay(e.chain, env.header, w.config.DelayLeftOver)
	if delay == nil || *delay <= earlyHandoffBudget {
		return errBlockInterruptedByTimeout
	}
	deadline := time.Now().Add(*delay - earlyHandoffBudget)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	// Apply the turn-end cap once, even if import completes during a fill.
	imported := e.ParentImported()
	env.guard = func() bool {
		if imported != nil && isClosed(imported) {
			imported = nil
			left := w.delay(e.chain, env.header, w.config.DelayLeftOver)
			if left != nil && *left-earlyHandoffBudget < time.Until(deadline) {
				deadline = time.Now().Add(*left - earlyHandoffBudget)
				timer.Reset(time.Until(deadline))
			}
		}
		return !isClosed(e.Canceled()) && !isClosed(e.finish)
	}
	env.parentBAL = e.Parent.AccessList()
	defer func() { env.parentBAL = nil }()

	events := make(chan core.NewTxsEvent, txChanSize)
	sub := w.eth.TxPool().SubscribeTransactions(events, true)
	if sub != nil {
		defer sub.Unsubscribe()
	}

	// Start one timer per burst. Further arrivals must not postpone the refill.
	waitForRefill := func() bool {
		var refill <-chan time.Time
		for sub != nil && env.guard() {
			select {
			case <-imported:
				continue
			case <-e.Canceled():
				return false
			case <-e.finish:
				return false
			case <-timer.C:
				return false
			case <-sub.Err():
				return false
			case <-events:
				if refill == nil {
					// Leave time to execute late arrivals without spinning near the deadline.
					delay := min(earlyRefillDelay, max(time.Millisecond, time.Until(deadline)/2))
					refill = time.After(delay)
				}
			case <-refill:
				return true
			}
		}
		return false
	}

	var included mapset.Set[common.Hash]
	for env.guard() && time.Now().Before(deadline) {
		start := len(env.txs)
		err := w.fillTransactions(nil, env, timer, included)
		if errors.Is(err, errBlockInterruptedByNewHead) && isClosed(e.finish) {
			return nil
		}
		if err != nil || len(env.txs) == 0 || env.state.Error() != nil {
			return err
		}
		if !waitForRefill() {
			return nil
		}
		if included == nil {
			included = mapset.NewThreadUnsafeSetWithSize[common.Hash](len(env.txs))
		}
		for _, tx := range env.txs[start:] {
			included.Add(tx.Hash())
		}
	}
	return nil
}
