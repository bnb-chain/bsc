// Copyright 2014 The go-ethereum Authors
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

// Package miner implements Ethereum block creation and mining.
package miner

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/misc/eip1559"
	"github.com/ethereum/go-ethereum/consensus/misc/eip4844"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/eth/downloader"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
	"github.com/ethereum/go-ethereum/params"
)

// Backend wraps all methods required for mining. Only full node is capable
// to offer all the functions here.
type Backend interface {
	BlockChain() *core.BlockChain
	TxPool() *txpool.TxPool
	SubscribeSyncEvents(ch chan<- downloader.SyncEvent) event.Subscription
}

// Miner is the main object which takes care of submitting new work to consensus
// engine and gathering the sealing result.
type Miner struct {
	mux     *event.TypeMux
	eth     Backend
	engine  consensus.Engine
	exitCh  chan struct{}
	startCh chan struct{}
	stopCh  chan struct{}
	worker  *worker

	bidSimulator *bidSimulator

	wg sync.WaitGroup
}

func New(eth Backend, config *minerconfig.Config, eventMux *event.TypeMux, engine consensus.Engine) *Miner {
	bidBlockPermMgr := NewBidBlockPermissionManager(config.BidBlockRevokesJournal)
	miner := &Miner{
		mux:     eventMux,
		eth:     eth,
		engine:  engine,
		exitCh:  make(chan struct{}),
		startCh: make(chan struct{}),
		stopCh:  make(chan struct{}),
		worker:  newWorker(config, engine, eth, eventMux, bidBlockPermMgr),
	}

	miner.bidSimulator = newBidSimulator(&config.Mev, config.DelayLeftOver, config.GasPrice, eth, eth.BlockChain().Config(), engine, miner.worker)
	miner.worker.setBestBidFetcher(miner.bidSimulator)

	miner.wg.Add(1)
	go miner.update()
	return miner
}

// update keeps track of the downloader events. Please be aware that this is a one shot type of update loop.
// It's entered once and as soon as `Done` or `Failed` has been broadcasted the events are unregistered and
// the loop is exited. This to prevent a major security vuln where external parties can DOS you with blocks
// and halt your mining operation for as long as the DOS continues.
func (miner *Miner) update() {
	defer miner.wg.Done()

	syncCh := make(chan downloader.SyncEvent, 16)
	syncSub := miner.eth.SubscribeSyncEvents(syncCh)
	defer syncSub.Unsubscribe()

	shouldStart := false
	canStart := true
	for {
		select {
		case ev := <-syncCh:
			switch ev.Type {
			case downloader.SyncStarted:
				wasMining := miner.Mining()
				miner.worker.stop()
				miner.bidSimulator.stop()
				canStart = false
				if wasMining {
					// Resume mining after sync was finished
					shouldStart = true
					log.Info("Mining aborted due to sync")
				}
				miner.worker.syncing.Store(true)

			case downloader.SyncFailed:
				canStart = true
				if shouldStart {
					miner.worker.start()
					miner.bidSimulator.start()
				}
				miner.worker.syncing.Store(false)

			case downloader.SyncCompleted:
				canStart = true
				if shouldStart {
					miner.worker.start()
					miner.bidSimulator.start()
				}
				miner.worker.syncing.Store(false)

				// Stop reacting to downloader events once a sync has
				// completed, per the one-shot behavior documented above.
				syncSub.Unsubscribe()
				syncCh = nil
			}
		case <-miner.startCh:
			if canStart {
				miner.worker.start()
				miner.bidSimulator.start()
			}
			shouldStart = true
		case <-miner.stopCh:
			shouldStart = false
			miner.worker.stop()
			miner.bidSimulator.stop()
		case <-miner.exitCh:
			miner.worker.close()
			miner.bidSimulator.close()
			return
		}
	}
}

func (miner *Miner) Start() {
	miner.startCh <- struct{}{}
}

func (miner *Miner) Stop() {
	miner.stopCh <- struct{}{}
}

func (miner *Miner) Close() {
	close(miner.exitCh)
	miner.wg.Wait()
}

func (miner *Miner) Mining() bool {
	return miner.worker.isRunning()
}

func (miner *Miner) InTurn() bool {
	return miner.worker.inTurn()
}

func (miner *Miner) TryWaitProposalDoneWhenStopping() {
	miner.worker.tryWaitProposalDoneWhenStopping()
}

// Pending returns the latest block and associated receipts, logs
// and statedb. The returned values can be nil in case the pending block is
// not initialized.
func (miner *Miner) Pending() (*types.Block, types.Receipts, *state.StateDB) {
	block := miner.worker.chain.CurrentBlock()
	if block == nil {
		return nil, nil, nil
	}
	stateDb, err := miner.worker.chain.StateAt(block.Root, block.Number, block.Time)
	if err != nil {
		return nil, nil, nil
	}
	return miner.worker.chain.GetBlockByHash(block.Hash()), miner.worker.chain.GetReceiptsByHash(block.Hash()), stateDb
}

// SetExtra sets the content used to initialize the block extra field.
func (miner *Miner) SetExtra(extra []byte) error {
	if uint64(len(extra)) > params.MaximumExtraDataSize {
		return fmt.Errorf("extra exceeds max length. %d > %v", len(extra), params.MaximumExtraDataSize)
	}
	miner.worker.setExtra(extra)
	return nil
}

func (miner *Miner) SetGasTip(tip *big.Int) error {
	miner.worker.setGasTip(tip)
	return nil
}

// SubmitQuietModeRequest queues a request without silently replacing live work.
// An explicit empty request clears the slot. A consumed or expired request is
// retained for reorgs until it is replaced, with no further EVM work.
func (miner *Miner) SubmitQuietModeRequest(data []byte) error {
	if _, ok := miner.engine.(*parlia.Parlia); !ok {
		return fmt.Errorf("quiet mode requires Parlia")
	}
	if len(data) == 0 {
		miner.worker.quietModeRequest.Store(nil)
		return nil
	}
	if err := parlia.ValidateQuietModeRequest(data); err != nil {
		return err
	}
	old := miner.worker.quietModeRequest.Load()
	if old != nil && !bytes.Equal(*old, data) {
		status, err := miner.quietModeStatus(*old)
		if err != nil {
			return err
		}
		if liveQuietModeRequest(status) {
			return fmt.Errorf("quiet mode request already queued (%s), clear it before replacing", status)
		}
	}
	status, err := miner.quietModeStatus(data)
	if err != nil {
		return err
	}
	if !liveQuietModeRequest(status) {
		return fmt.Errorf("quiet mode request rejected: %s", status)
	}
	request := common.CopyBytes(data)
	if !miner.worker.quietModeRequest.CompareAndSwap(old, &request) {
		return fmt.Errorf("quiet mode request changed during submission")
	}
	return nil
}

func liveQuietModeRequest(status parlia.QuietModeStatus) bool {
	switch status {
	case parlia.QuietPending, parlia.QuietNotYetValid, parlia.QuietInsufficientAuthorization, parlia.QuietInsufficientReserve, parlia.QuietWaitingForRenewal:
		return true
	default:
		return false
	}
}

// QuietModeRequestStatus estimates eligibility for a local child of the canonical head.
func (miner *Miner) QuietModeRequestStatus() (parlia.QuietModeStatus, error) {
	queued := miner.worker.quietModeRequest.Load()
	if queued == nil {
		return parlia.QuietEmpty, nil
	}
	return miner.quietModeStatus(*queued)
}

func (miner *Miner) quietModeStatus(data []byte) (parlia.QuietModeStatus, error) {
	p, ok := miner.engine.(*parlia.Parlia)
	if !ok {
		return "", fmt.Errorf("quiet mode requires Parlia")
	}
	chain := miner.worker.chain
	parent := chain.CurrentBlock()
	config := chain.Config()
	// Like Parlia, require the controller in the parent state. The installation
	// block itself cannot include an activation or renewal.
	if !config.IsPtolemy(parent.Number, parent.Time) {
		return parlia.QuietDisabled, nil
	}
	s, err := chain.StateAt(parent.Root, parent.Number, parent.Time)
	if err != nil {
		return "", err
	}
	// ERC-1271 can inspect the block context. Use Parlia's proposal clock
	// including subsecond slots and backoff. The worker rechecks at selection.
	candidate := &types.Header{
		ParentHash: parent.Hash(), Number: new(big.Int).Add(parent.Number, common.Big1),
		Coinbase: p.ConsensusAddress(), Time: parent.Time,
		GasLimit: core.CalcGasLimit(parent.GasLimit, miner.worker.getGasCeil()),
		BaseFee:  eip1559.CalcBaseFee(config, parent),
	}
	if candidate.Coinbase == (common.Address{}) {
		candidate.Coinbase = miner.worker.etherbase()
	}
	if err := p.PrepareBlockContext(chain, candidate); err != nil {
		return "", err
	}
	if config.IsCancun(candidate.Number, candidate.Time) {
		excess := eip4844.CalcExcessBlobGas(config, parent, candidate.Time)
		candidate.ExcessBlobGas = &excess
		if config.IsBohr(candidate.Number, candidate.Time) {
			candidate.ParentBeaconRoot = new(common.Hash)
		}
	}
	if config.IsAmsterdam(candidate.Number, candidate.Time) {
		slot := candidate.Number.Uint64()
		candidate.SlotNumber = &slot
	}
	return p.QuietModeRequestStatus(chain, candidate, s, data)
}

// SetRecommitInterval sets the interval for sealing work resubmitting.
func (miner *Miner) SetRecommitInterval(interval time.Duration) {
	miner.worker.setRecommitInterval(interval)
}

func (miner *Miner) SetEtherbase(addr common.Address) {
	miner.worker.setEtherbase(addr)
}

// SetPrioAddresses sets a list of addresses to prioritize for transaction inclusion.
func (miner *Miner) SetPrioAddresses(prio []common.Address) {
	miner.worker.setPrioAddresses(prio)
}

// SetGasCeil sets the gaslimit to strive for when mining blocks post 1559.
// For pre-1559 blocks, it sets the ceiling.
func (miner *Miner) SetGasCeil(ceil uint64) {
	miner.worker.setGasCeil(ceil)
}

// BuildPayload builds the payload according to the provided parameters.
func (miner *Miner) BuildPayload(ctx context.Context, args *BuildPayloadArgs, witness bool) (*Payload, error) {
	return miner.worker.buildPayload(ctx, args, witness)
}

func (miner *Miner) GasCeil() uint64 {
	return miner.worker.getGasCeil()
}
