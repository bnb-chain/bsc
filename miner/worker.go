// Copyright 2015 The go-ethereum Authors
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

package miner

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	mapset "github.com/deckarep/golang-set/v2"
	"github.com/holiman/uint256"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/lru"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/misc/eip1559"
	"github.com/ethereum/go-ethereum/consensus/misc/eip4844"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/paymentlane"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/stateless"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/txorder"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	buildertypes "github.com/ethereum/go-ethereum/core/types/builder"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/metrics"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
	"github.com/ethereum/go-ethereum/params"
)

const (
	// resultQueueSize is the size of channel listening to sealing result.
	resultQueueSize = 10

	// txChanSize is the size of channel listening to NewTxsEvent.
	// The number is referenced from the size of tx pool.
	txChanSize = 4096

	// chainHeadChanSize is the size of channel listening to ChainHeadEvent.
	chainHeadChanSize = 10
	// badBidBlockChanSize is the size of channel listening to BadBidBlockEvent.
	badBidBlockChanSize = 10

	// minRecommitInterval is the minimal time interval to recreate the sealing block with
	// any newly arrived transactions.
	minRecommitInterval = 1 * time.Second

	// staleThreshold is the maximum depth of the acceptable stale block.
	staleThreshold = 11

	// the current mining loops could have asynchronous risk of mining block with
	// same height, keep recently mined blocks to avoid double sign for safety,
	recentMinedCacheLimit = 20
)

var (
	bidExistGauge        = metrics.NewRegisteredGauge("worker/bidExist", nil)
	bidWinGauge          = metrics.NewRegisteredGauge("worker/bidWin", nil)
	inturnBlocksGauge    = metrics.NewRegisteredGauge("worker/inturnBlocks", nil)
	bestBidGasUsedGauge  = metrics.NewRegisteredGauge("worker/bestBidGasUsed", nil)  // MGas
	bestWorkGasUsedGauge = metrics.NewRegisteredGauge("worker/bestWorkGasUsed", nil) // MGas
	bidBlockExistGauge   = metrics.NewRegisteredGauge("worker/bidBlockExist", nil)
	bidBlockWinGauge     = metrics.NewRegisteredGauge("worker/bidBlockWin", nil)
	bidBlockCommitGauge  = metrics.NewRegisteredGauge("worker/bidBlockCommit", nil)
	bidBlockGasUsedGauge = metrics.NewRegisteredGauge("worker/bidBlockGasUsed", nil) // MGas
	bidBlockRevokeGauge  = metrics.NewRegisteredGauge("worker/bidBlockRevoke", nil)  // cumulative revoke count
	// bidBlockVerifyFailedGauge counts sealed BidBlocks that failed async InsertChain verification (cumulative).
	bidBlockVerifyFailedGauge = metrics.NewRegisteredGauge("worker/bidBlockVerifyFailed", nil)
	// bidBlockRevokedBuildersGauge snapshots how many builders are revoked, taken at each revoke.
	bidBlockRevokedBuildersGauge = metrics.NewRegisteredGauge("worker/bidBlockRevokedBuilders", nil)
	// bidBlockEvidenceRevokeCounter counts revokes driven by other validators' bad
	// BidBlocks rather than by this node's own InsertChain failure.
	bidBlockEvidenceRevokeCounter = metrics.NewRegisteredCounter("worker/bidBlockEvidenceRevoke", nil)

	// Producing-side lane metrics; core/payment_lane.go reports the imported side.
	paymentLaneQuotaGauge         = metrics.NewRegisteredGauge("paymentlane/paymentLaneQuota", nil)
	paymentLaneGasUsedGauge       = metrics.NewRegisteredGauge("paymentlane/paymentGasUsed", nil)
	paymentLaneIdleGauge          = metrics.NewRegisteredGauge("paymentlane/paymentLaneIdle", nil)
	paymentLaneExecutionUsedGauge = metrics.NewRegisteredGauge("paymentlane/paymentExecutionUsed", nil)
	paymentLaneStateUsedGauge     = metrics.NewRegisteredGauge("paymentlane/paymentStateUsed", nil)
	paymentLaneExecutionIdleGauge = metrics.NewRegisteredGauge("paymentlane/paymentExecutionIdle", nil)
	paymentLaneStateIdleGauge     = metrics.NewRegisteredGauge("paymentlane/paymentStateIdle", nil)
	generalLaneYieldedCounter     = metrics.NewRegisteredCounter("paymentlane/generalLaneYielded", nil) // txs dropped for the quota
	paymentLaneDeclineCounter     = metrics.NewRegisteredCounter("paymentlane/produceDeclined", nil)

	// TODO(BEP-732): Compare p50/p95 time to seal under the same load.
	// Measure BAL apply time, import/build overlap, and candidate cancellations.
	writeBlockTimer      = metrics.NewRegisteredTimer("worker/writeblock", nil)
	finalizeBlockTimer   = metrics.NewRegisteredTimer("worker/finalizeblock", nil)
	pendingPlainTxsTimer = metrics.NewRegisteredTimer("worker/pendingPlainTxs", nil)
	pendingBlobTxsTimer  = metrics.NewRegisteredTimer("worker/pendingBlobTxs", nil)

	errBlockInterruptedByNewHead   = errors.New("new head arrived while building block")
	errBlockInterruptedByRecommit  = errors.New("recommit interrupt while building block")
	errBlockInterruptedByTimeout   = errors.New("timeout while building block")
	errBlockInterruptedByOutOfGas  = errors.New("out of gas while building block")
	errBlockInterruptedByBetterBid = errors.New("better bid arrived while building block")
	errStateReadFailure            = errors.New("state read failed while building block")
)

// maxBlobsPerBlock returns the maximum number of blobs per block.
// Users can specify the maximum number of blobs per block if necessary.
func (w *worker) maxBlobsPerBlock(time uint64) int {
	maxBlobs := eip4844.MaxBlobsPerBlock(w.chainConfig, time)
	if w.config.MaxBlobsPerBlock != 0 && w.config.MaxBlobsPerBlock < maxBlobs {
		maxBlobs = w.config.MaxBlobsPerBlock
	}
	return maxBlobs
}

type blockBuildingChain interface {
	consensus.ChainReader
	core.ChainContext
}

// parentContext keeps a block build on a single parent and chain view.
// openState returns a fresh writable state for each build attempt.
type parentContext struct {
	header    *types.Header
	chain     blockBuildingChain
	openState func() (*state.StateDB, error)

	// Retain the BAL-derived state for root verification after parent import.
	candidateState *state.StateDB
	importResult   <-chan error
	submitted      chan bool // Whether the local block or a builder bid reached the sealing queue.
}

func (w *worker) importedParent(header *types.Header) *parentContext {
	return &parentContext{
		header: header,
		chain:  w.chain,
		openState: func() (*state.StateDB, error) {
			return w.chain.StateWithCacheAt(header.Root)
		},
	}
}

func (w *worker) unimportedParent(ctx context.Context, ev core.BlockImportStartedEvent) (*parentContext, error) {
	block := ev.Block
	header := block.Header()
	statedb, err := w.chain.StateFromBAL(ev.Ancestor, header, block.AccessList())
	if err != nil {
		return nil, err
	}
	return &parentContext{
		header:         header,
		chain:          core.NewUnimportedHeaderChain(w.chain, block).WithParentState(ctx, statedb),
		candidateState: statedb,
		importResult:   ev.Result,
		submitted:      make(chan bool, 1), // A superseded build must not block reporting its result.
		openState: func() (*state.StateDB, error) {
			return statedb.Copy(), nil
		},
	}, nil
}

func (parent *parentContext) isUnimported() bool {
	return parent.candidateState != nil
}

// environment is the worker's current environment and holds all
// information of the sealing block generation.
type environment struct {
	signer   types.Signer
	state    *state.StateDB // apply state changes here
	tcount   int            // tx count in cycle
	size     uint64         // size of the block we are building
	gasPool  *core.GasPool  // available gas used to pack transactions
	coinbase common.Address
	evm      *vm.EVM

	header   *types.Header
	parent   *parentContext
	txs      []*types.Transaction
	receipts []*types.Receipt
	sidecars types.BlobSidecars
	blobs    int
	bal      *bal.ConstructionBlockAccessList

	// revertedTxs and revertedIdx record transactions that were executed during
	// block building but then reverted (excluded from the block), together with
	// the index each was tried at.
	revertedTxs []*types.Transaction
	revertedIdx []uint32

	witness *stateless.Witness

	committed bool

	// fromBid marks an env owned by the bid simulator (retained in bidsToSim,
	// discarded by its clearLoop). The worker must not discard it even when a
	// winning bid's env becomes w.current, or the EVM arena is released twice.
	fromBid bool

	// lane is this block's BEP-703 state, resolved from the parent in makeEnv.
	lane *core.LaneState
	// generalLaneYielded counts drops this env made for the quota.
	generalLaneYielded int
}

// discard terminates the background prefetcher go-routine. It should
// always be called for all created environment instances otherwise
// the go-routine leak can happen.
func (env *environment) discard() {
	if env.state != nil {
		env.state.StopPrefetcher()
	}
	if env.evm != nil {
		env.evm.Release()
		env.evm = nil
	}
}

// task contains all information for consensus engine sealing and result submitting.
type task struct {
	receipts []*types.Receipt
	state    *state.StateDB
	block    *types.Block

	bidBlockInfo *bidBlockTaskInfo

	// Only the winning local candidate consumes this result, before queueing.
	parentCheck <-chan error

	createdAt     time.Time
	miningStartAt time.Time
}

// txFitsSize reports whether the transaction fits into the block size limit.
func (env *environment) txFitsSize(tx *types.Transaction) bool {
	return env.size+tx.Size() < params.MaxBlockSize-maxBlockSizeBufferZone
}

const (
	commitInterruptNone int32 = iota
	commitInterruptNewHead
	commitInterruptResubmit
	commitInterruptTimeout
	commitInterruptOutOfGas
	commitInterruptBetterBid
)

// Block size is capped by the protocol at params.MaxBlockSize. When producing blocks, we
// try to say below the size including a buffer zone, this is to avoid going over the
// maximum size with auxiliary data added into the block.
const maxBlockSizeBufferZone = 1_000_000

// newWorkReq represents a request for new sealing work submitting with relative interrupt notifier.
type newWorkReq struct {
	interruptCh chan int32
	timestamp   int64
	parent      *parentContext
}

// newPayloadResult is the result of payload generation.
type newPayloadResult struct {
	err      error
	block    *types.Block
	fees     *big.Int               // total block fees
	sidecars []*types.BlobTxSidecar // collected blobs of blob transactions
	stateDB  *state.StateDB         // StateDB after executing the transactions
	receipts []*types.Receipt       // Receipts collected during construction
	requests [][]byte               // Consensus layer requests collected during block construction
	witness  *stateless.Witness     // Witness is an optional stateless proof

	// revertedTxs and revertedIdx record the transactions tried-and-reverted
	// during construction and the index each was assigned.
	revertedTxs []*types.Transaction
	revertedIdx []uint32
}

// getWorkReq represents a request for getting a new sealing work with provided parameters.
type getWorkReq struct {
	params *generateParams
	result chan *newPayloadResult // non-blocking channel
}

type bidFetcher interface {
	GetBestBid(parentHash common.Hash) *BidRuntime
	GetSimulatingBid(prevBlockHash common.Hash) *BidRuntime
	GetBestBidBlock(parentHash common.Hash) *buildertypes.DecodedBidBlock
}

// worker is the main object which takes care of submitting new work to consensus engine
// and gathering the sealing result.
type worker struct {
	bidFetcher  bidFetcher
	prefetcher  core.Prefetcher
	config      *minerconfig.Config
	chainConfig *params.ChainConfig
	engine      consensus.Engine
	eth         Backend
	permMgr     *BidBlockPermissionManager
	prio        []common.Address // A list of senders to prioritize
	chain       *core.BlockChain

	// Subscriptions
	mux            *event.TypeMux
	chainHeadCh    chan core.ChainHeadEvent
	chainHeadSub   event.Subscription
	badBidBlockCh  chan core.BadBidBlockEvent
	badBidBlockSub event.Subscription
	badBidBlocks   *badBidBlockTracker

	// Channels
	newWorkCh          chan *newWorkReq
	getWorkCh          chan *getWorkReq
	taskCh             chan *task
	resultCh           chan *types.Block
	startCh            chan struct{}
	exitCh             chan struct{}
	resubmitIntervalCh chan time.Duration

	wg sync.WaitGroup

	current *environment // An environment for current running cycle.

	confMu   sync.RWMutex // The lock used to protect the config fields: GasCeil, GasTip and Extradata
	coinbase common.Address
	extra    []byte
	tip      *uint256.Int // Minimum tip needed for non-local transaction to include them

	pendingMu    sync.RWMutex
	pendingTasks map[common.Hash]*task

	// atomic status counters
	running atomic.Bool // The indicator whether the consensus engine is running or not.
	syncing atomic.Bool // The indicator whether the node is still syncing.

	// recommit is the time interval to re-create sealing work or to re-build
	// payload in proof-of-stake stage.
	recommit          time.Duration
	recentMinedBlocks *lru.Cache[uint64, []common.Hash]

	// Test hooks
	newTaskHook  func(*task)                        // Method to call upon receiving a new sealing task.
	skipSealHook func(*task) bool                   // Method to decide whether skipping the sealing.
	fullTaskHook func()                             // Method to call before pushing the full sealing task.
	resubmitHook func(time.Duration, time.Duration) // Method to call upon updating resubmitting interval.
}

func newWorker(config *minerconfig.Config, engine consensus.Engine, eth Backend, mux *event.TypeMux, permMgr *BidBlockPermissionManager) *worker {
	if permMgr == nil {
		permMgr = NewBidBlockPermissionManager("")
	}
	chainConfig := eth.BlockChain().Config()
	prefetcher := core.NewStatePrefetcher(chainConfig, eth.BlockChain().HeadChain())
	if config.Mev.Enabled != nil && *config.Mev.Enabled {
		prefetcher.EnableMevMode()
	}
	worker := &worker{
		prefetcher:         prefetcher,
		config:             config,
		chainConfig:        chainConfig,
		engine:             engine,
		eth:                eth,
		permMgr:            permMgr,
		chain:              eth.BlockChain(),
		mux:                mux,
		coinbase:           config.Etherbase,
		extra:              config.ExtraData,
		tip:                uint256.MustFromBig(config.GasPrice),
		pendingTasks:       make(map[common.Hash]*task),
		chainHeadCh:        make(chan core.ChainHeadEvent, chainHeadChanSize),
		badBidBlockCh:      make(chan core.BadBidBlockEvent, badBidBlockChanSize),
		badBidBlocks:       newBadBidBlockTracker(),
		newWorkCh:          make(chan *newWorkReq),
		getWorkCh:          make(chan *getWorkReq),
		taskCh:             make(chan *task),
		resultCh:           make(chan *types.Block, resultQueueSize),
		startCh:            make(chan struct{}, 1),
		exitCh:             make(chan struct{}),
		resubmitIntervalCh: make(chan time.Duration),
		recentMinedBlocks:  lru.NewCache[uint64, []common.Hash](recentMinedCacheLimit),
	}
	// Subscribe events for blockchain
	worker.chainHeadSub = eth.BlockChain().SubscribeChainHeadEvent(worker.chainHeadCh)

	// Sanitize recommit interval if the user-specified one is too short.
	recommit := minRecommitInterval
	if worker.config.Recommit != nil && *worker.config.Recommit > minRecommitInterval {
		recommit = *worker.config.Recommit
	}
	worker.recommit = recommit

	worker.wg.Add(4)
	go worker.mainLoop()
	go worker.newWorkLoop(recommit)
	go worker.resultLoop()
	go worker.taskLoop()

	// Subscribed unconditionally: BidBlock acceptance depends on the Pasteur fork
	// being active, which it need not be when the worker is built.
	worker.badBidBlockSub = eth.BlockChain().SubscribeBadBidBlockEvent(worker.badBidBlockCh)
	worker.wg.Add(1)
	go worker.badBidBlockLoop()

	return worker
}

func (w *worker) setBestBidFetcher(fetcher bidFetcher) {
	w.bidFetcher = fetcher
}

func (w *worker) getPrefetcher() core.Prefetcher {
	return w.prefetcher
}

// setEtherbase sets the etherbase used to initialize the block coinbase field.
func (w *worker) setEtherbase(addr common.Address) {
	w.confMu.Lock()
	defer w.confMu.Unlock()
	w.coinbase = addr
}

// etherbase retrieves the configured etherbase address.
func (w *worker) etherbase() common.Address {
	w.confMu.RLock()
	defer w.confMu.RUnlock()
	return w.coinbase
}

func (w *worker) setGasCeil(ceil uint64) {
	w.confMu.Lock()
	defer w.confMu.Unlock()
	w.config.GasCeil = ceil
}

func (w *worker) getGasCeil() uint64 {
	w.confMu.Lock()
	defer w.confMu.Unlock()
	return w.config.GasCeil
}

// setExtra sets the content used to initialize the block extra field.
func (w *worker) setExtra(extra []byte) {
	w.confMu.Lock()
	defer w.confMu.Unlock()
	w.extra = extra
}

// setGasTip sets the minimum miner tip needed to include a non-local transaction.
func (w *worker) setGasTip(tip *big.Int) {
	w.confMu.Lock()
	defer w.confMu.Unlock()
	w.tip = uint256.MustFromBig(tip)
}

// setRecommitInterval updates the interval for miner sealing work recommitting.
func (w *worker) setRecommitInterval(interval time.Duration) {
	select {
	case w.resubmitIntervalCh <- interval:
	case <-w.exitCh:
	}
}

// setPrioAddresses sets a list of addresses to prioritize for transaction inclusion.
func (w *worker) setPrioAddresses(prio []common.Address) {
	w.confMu.Lock()
	defer w.confMu.Unlock()
	w.prio = prio
}

// start sets the running status as 1 and triggers new work submitting.
func (w *worker) start() {
	w.running.Store(true)
	w.startCh <- struct{}{}
}

// stop sets the running status as 0.
func (w *worker) stop() {
	w.running.Store(false)
}

// isRunning returns an indicator whether worker is running or not.
func (w *worker) isRunning() bool {
	return w.running.Load()
}

// close terminates all background threads maintained by the worker.
// Note the worker does not support being closed multiple times.
func (w *worker) close() {
	w.running.Store(false)
	close(w.exitCh)
	w.wg.Wait()
}

// newWorkLoop is a standalone goroutine to submit new sealing work upon received events.
func (w *worker) newWorkLoop(recommit time.Duration) {
	defer w.wg.Done()
	var (
		interruptCh   chan int32
		minRecommit   = recommit // minimal resubmit interval specified by user.
		timestamp     int64      // timestamp for each round of sealing.
		imports       chan core.BlockImportStartedEvent
		earlyParent   *types.Header
		submitted     <-chan bool
		headSeen      bool
		cancelQueries context.CancelFunc
		importResult  <-chan error
		outcome       chan error
	)
	engine, _ := w.engine.(*parlia.Parlia)
	if w.config.BALParallelBuild && engine != nil {
		imports = make(chan core.BlockImportStartedEvent, 1)
		if sub := w.chain.SubscribeBlockImportStartedEvent(imports); sub != nil {
			defer sub.Unsubscribe()
		}
	}

	timer := time.NewTimer(0)
	defer timer.Stop()
	<-timer.C // discard the initial tick

	stopQueries := func() {
		if cancelQueries != nil {
			cancelQueries()
			cancelQueries = nil
		}
		importResult, outcome = nil, nil
	}
	defer stopQueries()
	interrupt := func(reason int32) {
		stopQueries()
		if interruptCh != nil {
			interruptCh <- reason
			close(interruptCh)
			interruptCh = nil
		}
		earlyParent, submitted, headSeen = nil, nil, false
	}
	commit := func(parent *parentContext) {
		interruptCh = make(chan int32, 1)
		if parent != nil {
			earlyParent, submitted = parent.header, parent.submitted
			timer.Stop()
		}
		req := &newWorkReq{interruptCh: interruptCh, timestamp: timestamp, parent: parent}
		select {
		case w.newWorkCh <- req:
			if parent == nil {
				timer.Reset(recommit)
			}
		case <-w.exitCh:
		}
	}
	// clearPending cleans the stale pending tasks.
	clearPending := func(number uint64) {
		w.pendingMu.Lock()
		for h, t := range w.pendingTasks {
			if t.block.NumberU64()+staleThreshold <= number {
				delete(w.pendingTasks, h)
			}
		}
		w.pendingMu.Unlock()
	}

	// A failed candidate and a normal head event use the same eligibility checks.
	buildOnHead := func(head *types.Header) {
		interrupt(commitInterruptNewHead)
		timestamp = time.Now().Unix()
		if engine != nil {
			recent, err := engine.SignRecently(w.chain, head)
			if err != nil || recent {
				timer.Reset(recommit)
				log.Debug("Not allowed to propose block", "recent", recent, "err", err)
				return
			}
		}
		commit(nil)
	}

	for {
		select {
		case <-w.startCh:
			clearPending(w.chain.CurrentBlock().Number.Uint64())
			timestamp = time.Now().Unix()
			interrupt(commitInterruptNewHead)
			commit(nil)

		case ev := <-imports:
			log.Debug("Received parent import event", "atNs", time.Now().UnixNano(), "parent", ev.Block.Hash(), "parentNumber", ev.Block.NumberU64())
			if !w.isRunning() || w.syncing.Load() || ev.Block.ParentHash() != w.chain.CurrentBlock().Hash() ||
				!w.chainConfig.IsBALEnabled(ev.Block.Number(), ev.Block.Time()) ||
				(earlyParent != nil && earlyParent.Hash() == ev.Block.Hash()) {
				continue
			}
			// A locally executed block already has a state to write. A signed
			// BidBlock, on the other hand, still needs independent execution.
			header := ev.Block.Header()
			w.pendingMu.RLock()
			local := w.pendingTasks[engine.SealHash(header)]
			w.pendingMu.RUnlock()
			if local != nil && local.state != nil {
				continue
			}
			view := core.NewUnimportedHeaderChain(w.chain, ev.Block)
			if next, err := engine.NextInTurnValidator(view, header); err != nil || next != w.etherbase() {
				continue
			}
			if recent, err := engine.SignRecently(view, header); err != nil || recent {
				continue
			}
			ctx, cancel := context.WithCancel(context.Background())
			parent, err := w.unimportedParent(ctx, ev)
			if err != nil || w.chain.CurrentBlock().Hash() != header.ParentHash {
				cancel()
				continue
			}
			select {
			case <-ev.Result:
				cancel()
				continue // Import finished while preparing the overlay.
			default:
			}
			interrupt(commitInterruptNewHead)
			// Only the scheduler reads Core's result. Forward the single error
			// to commitWork so cancellation cannot consume an import failure.
			cancelQueries = cancel
			importResult, outcome = ev.Result, make(chan error, 1)
			parent.importResult = outcome
			timestamp = time.Now().Unix()
			commit(parent)

		case err := <-importResult:
			importResult = nil
			if err != nil {
				cancelQueries()
				outcome <- err
			}
			close(outcome)

		case head := <-w.chainHeadCh:
			if !w.isRunning() {
				continue
			}
			clearPending(head.Header.Number.Uint64())
			if earlyParent != nil {
				if head.Header.Hash() == earlyParent.Hash() {
					// Import and packing can finish in either order. Keep the
					// matching work even if it has already reached taskLoop.
					headSeen = true
					continue
				}
				// The ancestor's head event may still be queued when the
				// next import starts on a separate subscription.
				if (!headSeen && head.Header.Hash() == earlyParent.ParentHash) || head.Header.Hash() != w.chain.CurrentBlock().Hash() {
					continue
				}
			}
			buildOnHead(head.Header)

		case ok := <-submitted:
			stopQueries()
			submitted = nil
			timer.Reset(recommit)
			if !ok {
				// If the head event hasn't arrived, it will start ordinary work.
				// Otherwise we suppressed it above and must replay it now.
				parent := earlyParent
				earlyParent = nil
				if headSeen && w.isRunning() && !w.syncing.Load() && w.chain.CurrentBlock().Hash() == parent.Hash() {
					buildOnHead(parent)
				}
			}

		case <-timer.C:
			// If sealing is running resubmit a new work cycle periodically to pull in
			// higher priced transactions. Disable this overhead for pending blocks.
			if w.isRunning() && ((w.chainConfig.Clique != nil &&
				w.chainConfig.Clique.Period > 0) || (w.chainConfig.IsInBSC())) {
				// Short circuit if no new transaction arrives.
				interrupt(commitInterruptResubmit)
				commit(nil)
			}

		case interval := <-w.resubmitIntervalCh:
			// Adjust resubmit interval explicitly by user.
			if interval < minRecommitInterval {
				log.Warn("Sanitizing miner recommit interval", "provided", interval, "updated", minRecommitInterval)
				interval = minRecommitInterval
			}
			log.Info("Miner recommit interval update", "from", minRecommit, "to", interval)
			minRecommit, recommit = interval, interval

			if w.resubmitHook != nil {
				w.resubmitHook(minRecommit, recommit)
			}

		case <-w.exitCh:
			return
		}
	}
}

// mainLoop is responsible for generating and submitting sealing work based on
// the received event. It can support two modes: automatically generate task and
// submit it or return task according to given parameters for various proposes.
func (w *worker) mainLoop() {
	defer w.wg.Done()
	defer w.chainHeadSub.Unsubscribe()
	defer func() {
		if w.current != nil && !w.current.fromBid {
			w.current.discard()
		}
	}()

	for {
		select {
		case req := <-w.newWorkCh:
			w.commitWork(req)

		case req := <-w.getWorkCh:
			req.result <- w.generateWork(req.params, false)

		// System stopped
		case <-w.exitCh:
			return
		case <-w.chainHeadSub.Err():
			return
		}
	}
}

// taskLoop is a standalone goroutine to fetch sealing task from the generator and
// push them to consensus engine.
func (w *worker) taskLoop() {
	defer w.wg.Done()
	var (
		stopCh chan struct{}
		prev   common.Hash
	)

	// interrupt aborts the in-flight sealing task.
	interrupt := func() {
		if stopCh != nil {
			close(stopCh)
			stopCh = nil
		}
	}
	for {
		select {
		case task := <-w.taskCh:
			if w.newTaskHook != nil {
				w.newTaskHook(task)
			}
			// Reject duplicate sealing work due to resubmitting.
			sealHash := w.engine.SealHash(task.block.Header())
			if sealHash == prev {
				continue
			}
			// Interrupt previous sealing operation
			interrupt()
			stopCh, prev = make(chan struct{}), sealHash

			if w.skipSealHook != nil && w.skipSealHook(task) {
				continue
			}
			w.pendingMu.Lock()
			w.pendingTasks[sealHash] = task
			w.pendingMu.Unlock()

			if err := w.engine.Seal(w.chain, task.block, w.resultCh, stopCh); err != nil {
				log.Warn("Block sealing failed", "err", err)
				w.pendingMu.Lock()
				delete(w.pendingTasks, sealHash)
				w.pendingMu.Unlock()
			}
		case <-w.exitCh:
			interrupt()
			return
		}
	}
}

// resultLoop is a standalone goroutine to handle sealing result submitting
// and flush relative data to the database.
func (w *worker) resultLoop() {
	defer w.wg.Done()
	for {
		select {
		case block := <-w.resultCh:
			// Short circuit when receiving empty result.
			if block == nil {
				continue
			}
			// Short circuit when receiving duplicate result caused by resubmitting.
			if w.chain.HasBlock(block.Hash(), block.NumberU64()) {
				continue
			}
			var (
				sealhash = w.engine.SealHash(block.Header())
				hash     = block.Hash()
			)
			w.pendingMu.RLock()
			task, exist := w.pendingTasks[sealhash]
			w.pendingMu.RUnlock()
			if !exist {
				log.Error("Block found but no relative pending task", "number", block.Number(), "sealhash", sealhash, "hash", hash)
				continue
			}

			if !w.recordMinedBlock(block) {
				continue
			}

			// BidBlock path: broadcast first, then InsertChain for async verification
			if task.bidBlockInfo != nil {
				w.handleBidBlockResult(block, task)
				continue
			}

			// Different block could share same sealhash, deep copy here to prevent write-write conflict.
			var (
				receipts = make([]*types.Receipt, len(task.receipts))
				logs     []*types.Log
			)
			for i, taskReceipt := range task.receipts {
				receipt := new(types.Receipt)
				receipts[i] = receipt
				*receipt = *taskReceipt

				// add block location fields
				receipt.BlockHash = hash
				receipt.BlockNumber = block.Number()
				receipt.TransactionIndex = uint(i)

				// Update the block hash in all logs since it is now available and not when the
				// receipt/log of individual transactions were created.
				receipt.Logs = make([]*types.Log, len(taskReceipt.Logs))
				for i, taskLog := range taskReceipt.Logs {
					log := new(types.Log)
					receipt.Logs[i] = log
					*log = *taskLog
					log.BlockHash = hash
				}
				logs = append(logs, receipt.Logs...)
			}

			// Commit block and state to database.
			start := time.Now()
			status, err := w.chain.WriteBlockAndSetHead(block, receipts, logs, task.state, w.mux)
			if status != core.CanonStatTy {
				if err != nil {
					log.Error("Failed writing block to chain", "err", err, "status", status)
				} else {
					log.Info("Written block as SideChain and avoid broadcasting", "status", status)
				}
				continue
			}
			writeBlockTimer.UpdateSince(start)
			stats := w.chain.GetBlockStats(block.Hash())
			stats.SendBlockTime.Store(time.Now().UnixMilli())
			stats.StartMiningTime.Store(task.miningStartAt.UnixMilli())
			log.Info("Successfully seal and write new block", "number", block.Number(), "hash", hash, "time", block.Header().MilliTimestamp(), "sealhash", sealhash,
				"block size", block.Size(), "elapsed", common.PrettyDuration(time.Since(task.createdAt)))
			w.mux.Post(core.NewMinedBlockEvent{Block: block})

		case <-w.exitCh:
			return
		}
	}
}

// recordMinedBlock records the mined parent for this height and rejects repeat signing.
func (w *worker) recordMinedBlock(block *types.Block) bool {
	if prev, ok := w.recentMinedBlocks.Get(block.NumberU64()); ok {
		if slices.Contains(prev, block.ParentHash()) {
			log.Error("Reject Double Sign!!", "block", block.NumberU64(),
				"hash", block.Hash(),
				"root", block.Root(),
				"ParentHash", block.ParentHash())
			return false
		}
		prevParents := append(prev, block.ParentHash())
		w.recentMinedBlocks.Add(block.NumberU64(), prevParents)
	} else {
		// Add() will call removeOldest internally to remove the oldest element
		// if the LRU Cache is full.
		w.recentMinedBlocks.Add(block.NumberU64(), []common.Hash{block.ParentHash()})
	}
	return true
}

// makeEnv creates a new environment for the sealing block.
func (w *worker) makeEnv(parent *parentContext, header *types.Header, coinbase common.Address,
	prevEnv *environment, witness bool) (*environment, error) {
	// TODO(BSC): Handle the MPT-to-UBT transition before enabling UBT.
	state, err := parent.openState()
	if err != nil {
		return nil, err
	}
	var bundle *stateless.Witness
	// The speculative state is an overlay on the grandparent's trie.
	if !parent.isUnimported() {
		if witness {
			bundle, err = stateless.NewWitness(header, parent.chain, false)
			if err != nil {
				return nil, err
			}
		}
		state.StartPrefetcher("miner", bundle)
	}
	lane, err := core.ResolveLaneState(w.chainConfig, w.engine, parent.header, header, state)
	if err != nil {
		state.StopPrefetcher()
		paymentLaneDeclineCounter.Inc(1)
		log.Error("Failed to mine due to payment lane unresolved", "number", header.Number,
			"time", header.Time, "gasLimit", header.GasLimit, "parent", parent.header.Hash(),
			"parentroot", parent.header.Root, "witness", bundle != nil, "err", err)
		return nil, err
	}
	// Parlia reserves gas for the system txs it applies in FinalizeAndAssemble,
	// so user txs must leave room for them. Initialise the gas pool at
	// GasLimit-gasReserved (rather than reserving via SubGas afterwards) so
	// GasPool.Used() stays equal to the real user-tx consumption; header.GasUsed
	// then matches the reservation-free gas pool used on block import
	// (core.StateProcessor) instead of being inflated by the reservation.
	var gasReserved uint64
	if p, ok := w.engine.(*parlia.Parlia); ok {
		gasReserved = p.EstimateGasReservedForSystemTxs(parent.chain, header)
		if gasReserved > header.GasLimit {
			gasReserved = header.GasLimit
		}
		log.Debug("makeEnv", "number", header.Number.Uint64(), "time", header.Time, "EstimateGasReservedForSystemTxs", gasReserved)
	}
	// Note the passed coinbase may be different with header.Coinbase.
	env := &environment{
		lane:     lane,
		signer:   types.MakeSigner(w.chainConfig, header.Number, header.Time),
		state:    state,
		size:     uint64(header.Size()),
		coinbase: coinbase,
		gasPool:  core.NewGasPool(header.GasLimit - gasReserved),
		header:   header,
		parent:   parent,
		bal:      bal.NewConstructionBlockAccessList(),
		witness:  state.Witness(),
		evm:      vm.NewEVM(core.NewEVMBlockContext(header, parent.chain, &coinbase), state, w.chainConfig, vm.Config{}),
	}
	// Keep track of transactions which return errors so they can be removed
	env.tcount = 0
	env.evm.SetJumpDestCache(w.chain.JumpDestCache())
	env.evm.SetPrecompileCache(w.chain.PrecompileCache())
	return env, nil
}

func (w *worker) commitTransaction(env *environment, tx *types.Transaction, receiptProcessors ...core.ReceiptProcessor) ([]*types.Log, error) {
	if tx.Type() == types.BlobTxType {
		return w.commitBlobTransaction(env, tx, receiptProcessors...)
	}

	receipt, err := w.applyTransaction(env, tx, receiptProcessors...)
	if err != nil {
		return nil, err
	}
	env.txs = append(env.txs, tx)
	env.receipts = append(env.receipts, receipt)
	env.size += tx.Size()
	env.tcount++
	return receipt.Logs, nil
}

func (w *worker) commitBlobTransaction(env *environment, tx *types.Transaction, receiptProcessors ...core.ReceiptProcessor) ([]*types.Log, error) {
	sc := types.NewBlobSidecarFromTx(tx)
	if sc == nil {
		panic("blob transaction without blobs in miner")
	}
	// Checking against blob gas limit: It's kind of ugly to perform this check here, but there
	// isn't really a better place right now. The blob gas limit is checked at block validation time
	// and not during execution. This means core.ApplyTransaction will not return an error if the
	// tx has too many blobs. So we have to explicitly check it here.
	maxBlobs := w.maxBlobsPerBlock(env.header.Time)
	if env.blobs+len(sc.Blobs) > maxBlobs {
		return nil, errors.New("max data blobs reached")
	}

	receipt, err := w.applyTransaction(env, tx, receiptProcessors...)
	if err != nil {
		return nil, err
	}
	sc.TxIndex = uint64(len(env.txs))
	txNoBlob := tx.WithoutBlobTxSidecar()
	env.txs = append(env.txs, txNoBlob)
	env.receipts = append(env.receipts, receipt)
	env.sidecars = append(env.sidecars, sc)
	env.blobs += len(sc.Blobs)
	env.size += txNoBlob.Size()
	env.tcount++
	*env.header.BlobGasUsed += receipt.BlobGasUsed
	return receipt.Logs, nil
}

// applyTransaction runs the transaction. If execution fails, state and gas pool are reverted.
func (w *worker) applyTransaction(env *environment, tx *types.Transaction, receiptProcessors ...core.ReceiptProcessor) (*types.Receipt, error) {
	laneType := env.lane.Classify(tx)
	var (
		snap = env.state.Snapshot()
		gp   = env.gasPool.Snapshot()
	)

	receipt, txBAL, err := core.ApplyTransaction(context.Background(), env.evm, env.gasPool, env.state, env.header, tx)
	if err != nil {
		env.state.RevertToSnapshot(snap)
		env.gasPool.Set(gp)
		env.revertedTxs = append(env.revertedTxs, tx.WithoutBlobTxSidecar())
		env.revertedIdx = append(env.revertedIdx, uint32(env.tcount))
	} else {
		env.bal.Merge(txBAL)
		for _, processor := range receiptProcessors {
			processor.Apply(receipt)
		}
	}
	env.header.GasUsed = env.gasPool.Used()
	env.lane.RecordUsedFrom(laneType, env.gasPool, gp)
	return receipt, err
}

func recordPaymentLaneMetrics(b paymentlane.Budget, amsterdam bool) {
	used, idle := b.PaymentLaneUsed, b.IdleLane()
	var executionUsed, stateUsed, executionIdle, stateIdle uint64
	if amsterdam {
		executionUsed, stateUsed = b.PaymentExecutionUsed, b.PaymentStateUsed
		executionIdle, stateIdle = b.IdleLaneAmsterdam()
		used, idle = max(executionUsed, stateUsed), max(executionIdle, stateIdle)
	}
	paymentLaneQuotaGauge.Update(int64(b.PaymentLaneQuota))
	paymentLaneGasUsedGauge.Update(int64(used))
	paymentLaneIdleGauge.Update(int64(idle))
	paymentLaneExecutionUsedGauge.Update(int64(executionUsed))
	paymentLaneStateUsedGauge.Update(int64(stateUsed))
	paymentLaneExecutionIdleGauge.Update(int64(executionIdle))
	paymentLaneStateIdleGauge.Update(int64(stateIdle))
}

func paymentLaneLogContext(b paymentlane.Budget, amsterdam bool) []any {
	attrs := []any{"paymentLaneQuota", b.PaymentLaneQuota}
	if !amsterdam {
		return append(attrs, "paymentGasUsed", b.PaymentLaneUsed, "paymentLaneIdle", b.IdleLane())
	}
	executionIdle, stateIdle := b.IdleLaneAmsterdam()
	return append(attrs,
		"paymentExecutionUsed", b.PaymentExecutionUsed, "paymentStateUsed", b.PaymentStateUsed,
		"paymentExecutionIdle", executionIdle, "paymentStateIdle", stateIdle)
}

func (w *worker) commitTransactions(env *environment, plainTxs, blobTxs *txorder.TransactionsByPriceAndNonce,
	interruptCh chan int32, stopTimer *time.Timer) error {
	isCancun := w.chainConfig.IsCancun(env.header.Number, env.header.Time)
	isAmsterdam := w.chainConfig.IsAmsterdam(env.header.Number, env.header.Time)
	minTxGas := params.TxGas
	if isAmsterdam {
		minTxGas = params.TxBaseCost2780
	}

	// initialize bloom processors
	processorCapacity := 100
	if plainTxs.CurrentSize() < processorCapacity {
		processorCapacity = plainTxs.CurrentSize()
	}
	bloomProcessors := core.NewAsyncReceiptBloomGenerator(processorCapacity)
	defer bloomProcessors.Close()

	stopPrefetchCh := make(chan struct{})
	defer close(stopPrefetchCh)
	// prefetchCurr marks the tx the main loop is on.
	var prefetchCurr atomic.Pointer[types.Transaction]
	// StateForPrefetch shares the trie reader but does not carry the BAL overlay.
	if !env.parent.isUnimported() {
		txsPrefetch := plainTxs.Copy()
		if prefetchHead := txsPrefetch.PeekWithUnwrap(); prefetchHead != nil {
			prefetchCurr.Store(prefetchHead)
			w.prefetcher.PrefetchMining(txsPrefetch, env.header, env.gasPool.Available(env.evm.GetRules().IsAmsterdam), env.state.StateForPrefetch(), w.chain.JumpDestCache(), w.chain.PrecompileCache().PrefetchView(), *w.chain.GetVMConfig(), stopPrefetchCh, &prefetchCurr)
		}
	}

	signal := commitInterruptNone
LOOP:
	for {
		// In the following three cases, we will interrupt the execution of the transaction.
		// (1) new head block event arrival, the reason is 1
		// (2) worker start or restart, the reason is 1
		// (3) worker recreate the sealing block with any newly arrived transactions, the reason is 2.
		// For the first two cases, the semi-finished work will be discarded.
		// For the third case, the semi-finished work will be submitted to the consensus engine.
		if interruptCh != nil {
			select {
			case signal, ok := <-interruptCh:
				if !ok {
					// should never be here, since interruptCh should not be read before
					log.Warn("commit transactions stopped unknown")
				}
				return signalToErr(signal)
			default:
			}
		}
		// If we don't have enough gas for any further transactions then we're done.
		if env.gasPool.Available(isAmsterdam) < minTxGas {
			log.Trace("Not enough gas for further transactions", "have", env.gasPool, "want", minTxGas)
			signal = commitInterruptOutOfGas
			break
		}
		if stopTimer != nil {
			select {
			case <-stopTimer.C:
				log.Info("Not enough time for further transactions", "txs", len(env.txs))
				stopTimer.Reset(0) // re-active the timer, in case it will be used later.
				signal = commitInterruptTimeout
				break LOOP
			default:
			}
		}

		// If we don't have enough blob space for any further blob transactions,
		// skip that list altogether
		if !blobTxs.Empty() && env.blobs >= w.maxBlobsPerBlock(env.header.Time) {
			log.Trace("Not enough blob space for further blob transactions")
			blobTxs.Clear()
			// Fall though to pick up any plain txs
		}
		// Retrieve the next transaction and abort if all done.
		var (
			ltx *txpool.LazyTransaction
			txs *txorder.TransactionsByPriceAndNonce
		)
		pltx, ptip := plainTxs.Peek()
		bltx, btip := blobTxs.Peek()

		switch {
		case pltx == nil:
			txs, ltx = blobTxs, bltx
		case bltx == nil:
			txs, ltx = plainTxs, pltx
		default:
			if ptip.Lt(btip) {
				txs, ltx = blobTxs, bltx
			} else {
				txs, ltx = plainTxs, pltx
			}
		}
		if ltx == nil {
			break
		}

		// If we don't have enough space for the next transaction, skip the account.
		if env.gasPool.Available(isAmsterdam) < ltx.Gas {
			log.Trace("Not enough gas left for transaction", "hash", ltx.Hash, "have", env.gasPool, "needed", ltx.Gas)
			txs.Pop()
			continue
		}

		// Most of the blob gas logic here is agnostic as to if the chain supports
		// blobs or not, however the max check panics when called on a chain without
		// a defined schedule, so we need to verify it's safe to call.
		if isCancun {
			left := w.maxBlobsPerBlock(env.header.Time) - env.blobs
			if left < int(ltx.BlobGas/params.BlobTxBlobGasPerBlob) {
				log.Trace("Not enough blob space left for transaction", "hash", ltx.Hash, "left", left, "needed", ltx.BlobGas/params.BlobTxBlobGasPerBlob)
				txs.Pop()
				continue
			}
		}

		// Transaction seems to fit, pull it up from the pool
		tx := ltx.Resolve()
		if tx == nil {
			log.Trace("Ignoring evicted transaction", "hash", ltx.Hash)
			txs.Pop()
			continue
		}
		prefetchCurr.Store(tx)

		laneType := env.lane.Classify(tx)
		if !env.lane.Admits(env.gasPool, laneType, tx.Gas()) {
			generalLaneYieldedCounter.Inc(1)
			env.generalLaneYielded++
			logContext := []any{"hash", ltx.Hash, "left", env.gasPool.Available(isAmsterdam)}
			logContext = append(logContext, paymentLaneLogContext(env.lane.Budget, isAmsterdam)...)
			log.Trace("Yielding idle payment lane", logContext...)
			txs.Pop()
			continue
		}

		// if inclusion of the transaction would put the block size over the
		// maximum we allow, don't add any more txs to the payload.
		if !env.txFitsSize(tx) {
			break
		}
		// Error may be ignored here. The error has already been checked
		// during transaction acceptance in the transaction pool.
		from, _ := types.Sender(env.signer, tx)

		// Check whether the tx is replay protected. If we're not in the EIP155 hf
		// phase, start ignoring the sender until we do.
		if tx.Protected() && !w.chainConfig.IsEIP155(env.header.Number) {
			log.Trace("Ignoring replay protected transaction", "hash", ltx.Hash, "eip155", w.chainConfig.EIP155Block)
			txs.Pop()
			continue
		}
		// Start executing the transaction
		env.state.SetTxContext(tx.Hash(), env.tcount, uint32(env.tcount+1))

		_, err := w.commitTransaction(env, tx, bloomProcessors)
		switch {
		case errors.Is(err, core.ErrNonceTooLow):
			// New head notification data race between the transaction pool and miner, shift
			log.Trace("Skipping transaction with low nonce", "hash", ltx.Hash, "sender", from, "nonce", tx.Nonce())
			txs.Shift()

		case errors.Is(err, nil):
			// Everything ok, shift in the next transaction from the same account
			txs.Shift()

		default:
			// Transaction is regarded as invalid, drop all consecutive transactions from
			// the same sender because of `nonce-too-high` clause.
			log.Debug("Transaction failed, account skipped", "hash", ltx.Hash, "err", err)
			txs.Pop()
		}
	}

	return signalToErr(signal)
}

// generateParams wraps various of settings for generating sealing task.
type generateParams struct {
	timestamp         uint64            // The timestamp for sealing task
	forceTime         bool              // Flag whether the given timestamp is immutable or not
	parent            *parentContext    // Parent already selected by the worker
	parentHash        common.Hash       // Imported parent hash when parent is nil, empty means the latest head
	coinbase          common.Address    // The fee recipient address for including transaction
	random            common.Hash       // The randomness generated by beacon chain, empty before the merge
	withdrawals       types.Withdrawals // List of withdrawals to include in block.
	prevWork          *environment
	beaconRoot        *common.Hash // The beacon root (cancun field).
	targetGasLimit    *uint64
	slotNum           *uint64 // The slot number (amsterdam field).
	noTxs             bool    // Flag whether an empty block without any transaction is expected
	forceOverrides    bool
	overrideExtraData []byte
	overrideTxs       []*types.Transaction
}

// prepareWork constructs the sealing task according to the given parameters,
// either based on the last chain head or specified parent. In this function
// the pending transactions are not filled yet, only the empty task returned.
func (w *worker) prepareWork(genParams *generateParams, witness bool) (*environment, error) {
	w.confMu.RLock()
	defer w.confMu.RUnlock()

	parentCtx := genParams.parent
	if parentCtx == nil {
		header := w.chain.CurrentBlock()
		if genParams.parentHash != (common.Hash{}) {
			block := w.chain.GetBlockByHash(genParams.parentHash)
			if block == nil {
				return nil, errors.New("missing parent")
			}
			header = block.Header()
		}
		parentCtx = w.importedParent(header)
	}
	parent := parentCtx.header
	// Sanity check the timestamp correctness, recap the timestamp
	// to parent+1 if the mutation is allowed.
	timestamp := genParams.timestamp
	if parent.Time >= timestamp {
		if genParams.forceTime {
			return nil, fmt.Errorf("invalid timestamp, parent %d given %d", parent.Time, timestamp)
		}
		timestamp = parent.Time + 1
	}
	// Construct the sealing block header.
	number := new(big.Int).Add(parent.Number, common.Big1)
	gasCeil := w.config.GasCeil
	if w.chainConfig.IsAmsterdam(number, timestamp) && genParams.targetGasLimit != nil {
		gasCeil = *genParams.targetGasLimit
	}
	header := &types.Header{
		ParentHash: parent.Hash(),
		Number:     new(big.Int).Add(parent.Number, common.Big1),
		GasLimit:   core.CalcGasLimit(parent.GasLimit, gasCeil),
		Time:       timestamp,
		Coinbase:   genParams.coinbase,
	}
	// Set the extra field.
	if len(w.extra) != 0 {
		header.Extra = w.extra
	}
	if genParams.forceOverrides {
		header.Extra = genParams.overrideExtraData
	}
	// Set the randomness field from the beacon chain if it's available.
	if genParams.random != (common.Hash{}) {
		header.MixDigest = genParams.random
	}
	// Set baseFee and GasLimit if we are on an EIP-1559 chain
	if w.chainConfig.IsLondon(header.Number) {
		header.BaseFee = eip1559.CalcBaseFee(w.chainConfig, parent)
		if w.chainConfig.IsNotInBSC() && !w.chainConfig.IsLondon(parent.Number) {
			parentGasLimit := parent.GasLimit * w.chainConfig.ElasticityMultiplier()
			header.GasLimit = core.CalcGasLimit(parentGasLimit, w.config.GasCeil)
		}
	}
	// Run the consensus preparation with the default or customized consensus engine.
	// Note that the `header.Time` may be changed.
	if err := w.engine.Prepare(parentCtx.chain, header); err != nil {
		log.Error("Failed to prepare header for sealing", "err", err)
		return nil, err
	}
	// Apply EIP-4844, EIP-4788.
	if w.chainConfig.IsCancun(header.Number, header.Time) {
		var excessBlobGas uint64
		if w.chainConfig.IsCancun(parent.Number, parent.Time) {
			excessBlobGas = eip4844.CalcExcessBlobGas(w.chainConfig, parent, header.Time)
		}
		header.BlobGasUsed = new(uint64)
		header.ExcessBlobGas = &excessBlobGas
		if w.chainConfig.IsNotInBSC() {
			header.ParentBeaconRoot = genParams.beaconRoot
		} else {
			header.WithdrawalsHash = &types.EmptyWithdrawalsHash
			if w.chainConfig.IsBohr(header.Number, header.Time) {
				header.ParentBeaconRoot = new(common.Hash)
			}
			if w.chainConfig.IsPrague(header.Number, header.Time) {
				header.RequestsHash = &types.EmptyRequestsHash
			}
		}
	}
	// Apply EIP-7843.
	if w.chainConfig.IsAmsterdam(header.Number, header.Time) {
		if w.chainConfig.IsInBSC() {
			// BSC uses block numbers instead of beacon slots.
			slot := header.Number.Uint64()
			header.SlotNumber = &slot
		} else {
			if genParams.slotNum == nil {
				return nil, errors.New("missing slot number")
			}
			header.SlotNumber = genParams.slotNum
		}
	}
	// Could potentially happen if starting to mine in an odd state.
	// Note genParams.coinbase can be different with header.Coinbase
	// since clique algorithm can modify the coinbase field in header.
	env, err := w.makeEnv(parentCtx, header, genParams.coinbase, genParams.prevWork, witness)
	if err != nil {
		log.Error("Failed to create sealing context", "err", err)
		return nil, err
	}

	env.bal.Merge(core.PreExecution(context.Background(), header.ParentBeaconRoot, parent, w.chainConfig, env.evm, header.Number, header.Time))
	return env, nil
}

// fillTransactions retrieves the pending transactions from the txpool and fills them
// into the given sealing block. The transaction selection and ordering strategy can
// be customized with the plugin in the future.
func (w *worker) fillTransactions(interruptCh chan int32, env *environment, stopTimer *time.Timer, bidTxs mapset.Set[common.Hash]) (err error) {
	w.confMu.RLock()
	tip := w.tip
	prio := w.prio
	w.confMu.RUnlock()

	// Retrieve the pending transactions pre-filtered by the 1559/4844 dynamic fees
	filter := txpool.PendingFilter{
		MinTip: tip,
	}
	if env.header.BaseFee != nil {
		filter.BaseFee = uint256.MustFromBig(env.header.BaseFee)
	}
	if env.header.ExcessBlobGas != nil {
		filter.BlobFee = uint256.MustFromBig(eip4844.CalcBlobFee(w.chainConfig, env.header))
	}

	if w.chainConfig.IsOsaka(env.header.Number, env.header.Time) && !w.chainConfig.IsAmsterdam(env.header.Number, env.header.Time) {
		filter.GasLimitCap = params.MaxTxGas
	}
	filter.BlobTxs = false
	plainTxsStart := time.Now()
	pendingPlainTxs, _ := w.eth.TxPool().Pending(filter)
	pendingPlainTxsTimer.UpdateSince(plainTxsStart)

	var pendingBlobTxs map[common.Address][]*txpool.LazyTransaction
	if w.chainConfig.IsNotInBSC() || env.header.Number.Uint64()%params.BlobEligibleBlockInterval == 0 {
		filter.BlobTxs = true
		filter.BlobVersion = types.BlobSidecarVersion0
		if w.chainConfig.IsNotInBSC() && w.chainConfig.IsOsaka(env.header.Number, env.header.Time) {
			filter.BlobVersion = types.BlobSidecarVersion1
		}

		blobTxsStart := time.Now()
		pendingBlobTxs, _ = w.eth.TxPool().Pending(filter)
		pendingBlobTxsTimer.UpdateSince(blobTxsStart)
	} else {
		pendingBlobTxs = make(map[common.Address][]*txpool.LazyTransaction)
	}

	if bidTxs != nil {
		filterBidTxs := func(commonTxs map[common.Address][]*txpool.LazyTransaction) {
			for acc, txs := range commonTxs {
				for i := len(txs) - 1; i >= 0; i-- {
					if bidTxs.Contains(txs[i].Hash) {
						if i == len(txs)-1 {
							delete(commonTxs, acc)
						} else {
							commonTxs[acc] = txs[i+1:]
						}
						break
					}
				}
			}
		}

		filterBidTxs(pendingPlainTxs)
		filterBidTxs(pendingBlobTxs)
	}

	// Split the pending transactions into locals and remotes.
	prioPlainTxs, normalPlainTxs := make(map[common.Address][]*txpool.LazyTransaction), pendingPlainTxs
	prioBlobTxs, normalBlobTxs := make(map[common.Address][]*txpool.LazyTransaction), pendingBlobTxs

	for _, account := range prio {
		if txs := normalPlainTxs[account]; len(txs) > 0 {
			delete(normalPlainTxs, account)
			prioPlainTxs[account] = txs
		}
		if txs := normalBlobTxs[account]; len(txs) > 0 {
			delete(normalBlobTxs, account)
			prioBlobTxs[account] = txs
		}
	}

	// Fill the block with all available pending transactions.
	if len(prioPlainTxs) > 0 || len(prioBlobTxs) > 0 {
		plainTxs := txorder.NewTransactionsByPriceAndNonce(env.signer, prioPlainTxs, env.header.BaseFee)
		blobTxs := txorder.NewTransactionsByPriceAndNonce(env.signer, prioBlobTxs, env.header.BaseFee)

		if err := w.commitTransactions(env, plainTxs, blobTxs, interruptCh, stopTimer); err != nil {
			return err
		}
	}
	if len(normalPlainTxs) > 0 || len(normalBlobTxs) > 0 {
		plainTxs := txorder.NewTransactionsByPriceAndNonce(env.signer, normalPlainTxs, env.header.BaseFee)
		blobTxs := txorder.NewTransactionsByPriceAndNonce(env.signer, normalBlobTxs, env.header.BaseFee)

		if err := w.commitTransactions(env, plainTxs, blobTxs, interruptCh, stopTimer); err != nil {
			return err
		}
	}

	return nil
}

// generateWork generates a sealing block based on the given parameters.
func (w *worker) generateWork(genParam *generateParams, witness bool) *newPayloadResult {
	work, err := w.prepareWork(genParam, witness)
	if err != nil {
		return &newPayloadResult{err: err}
	}
	defer work.discard()

	// Check withdrawals fit max block size.
	// Due to the cap on withdrawal count, this can actually never happen, but we still need to
	// check to ensure the CL notices there's a problem if the withdrawal cap is ever lifted.
	maxBlockSize := params.MaxBlockSize - maxBlockSizeBufferZone
	if genParam.withdrawals.Size() > maxBlockSize {
		return &newPayloadResult{err: errors.New("withdrawals exceed max block size")}
	}
	// Also add size of withdrawals to work block size.
	work.size += uint64(genParam.withdrawals.Size())

	if !genParam.noTxs {
		if genParam.forceOverrides && len(genParam.overrideTxs) > 0 {
			for _, tx := range genParam.overrideTxs {
				work.state.SetTxContext(tx.Hash(), work.tcount, uint32(work.tcount+1))
				if _, err := w.commitTransaction(work, tx); err != nil {
					return &newPayloadResult{err: err}
				}
			}
		} else {
			timer := time.NewTimer(*w.config.Recommit)
			defer timer.Stop()

			err := w.fillTransactions(nil, work, timer, nil)
			if errors.Is(err, errBlockInterruptedByTimeout) {
				log.Warn("Block building is interrupted", "allowance", common.PrettyDuration(w.recommit))
			}
		}
	}
	body := types.Body{Transactions: work.txs, Withdrawals: genParam.withdrawals}
	if w.chainConfig.IsNotInBSC() {
		if !w.chainConfig.IsShanghai(work.header.Number, work.header.Time) {
			if body.Withdrawals != nil {
				return &newPayloadResult{err: errors.New("unexpected withdrawals before shanghai")}
			}
		} else {
			if body.Withdrawals == nil {
				body.Withdrawals = make([]*types.Withdrawal, 0)
			}
		}
	}
	var requests [][]byte
	if w.chainConfig.IsNotInBSC() {
		var allLogs []*types.Log
		for _, receipt := range work.receipts {
			allLogs = append(allLogs, receipt.Logs...)
		}
		var postBAL *bal.ConstructionBlockAccessList
		requests, postBAL, err = core.PostExecution(context.Background(), w.chainConfig, work.header.Number, work.header.Time, allLogs, genParam.withdrawals, work.evm, uint32(work.tcount+1))
		if err != nil {
			return &newPayloadResult{err: err}
		}
		work.bal.Merge(postBAL)
		if requests != nil {
			reqHash := types.CalcRequestsHash(requests)
			work.header.RequestsHash = &reqHash
		}
	}

	fees := work.state.GetBalance(consensus.SystemAddress)
	block, receipts, err := core.AssembleBlock(w.engine, work.parent.chain, work.header, work.state, &body, work.receipts, work.bal)
	if err != nil {
		return &newPayloadResult{err: err}
	}
	if err := work.lane.Verify(block.GasUsed(), work.gasPool); err != nil {
		paymentLaneDeclineCounter.Inc(1)
		log.Error("Payment lane refused to seal", "number", block.Number(), "err", err)
		return &newPayloadResult{err: err}
	}

	if dbErr := work.state.Error(); dbErr != nil {
		return &newPayloadResult{err: fmt.Errorf("%w: %v", errStateReadFailure, dbErr)}
	}
	return &newPayloadResult{
		revertedTxs: work.revertedTxs,
		revertedIdx: work.revertedIdx,
		block:       block,
		fees:        fees.ToBig(),
		sidecars:    work.sidecars.BlobTxSidecarList(),
		stateDB:     work.state,
		receipts:    receipts,
		requests:    requests,
		witness:     work.witness,
	}
}

// delay returns the time budget for local block building.
// For the last block in a validator's turn it caps the budget to BlockInterval/4,
// giving the next validator enough lead time to avoid producing an empty block.
// (post-Fermi: 450ms interval, ~120ms one-way p2p delay)
func (w *worker) delay(chain consensus.ChainReader, header *types.Header, leftOver *time.Duration) *time.Duration {
	d := w.engine.Delay(chain, header, leftOver)
	if d == nil {
		return nil
	}
	if p, ok := w.engine.(*parlia.Parlia); ok && p.IsLastBlockInTurn(chain, header) {
		blockInterval, err := p.BlockInterval(chain, header)
		if err == nil {
			if cap := time.Duration(blockInterval) * time.Millisecond / 4; *d > cap {
				return &cap
			}
		}
	}
	return d
}

// commitWork packs several rounds on the same parent and submits the winning work.
// Work built on an unimported parent waits for import before bid comparison.
// The result tells newWorkLoop whether to retry on the imported head.
func (w *worker) commitWork(req *newWorkReq) (submitted bool) {
	parent := req.parent
	if parent != nil && parent.submitted != nil {
		defer func() { parent.submitted <- submitted }()
	}
	// Abort committing if node is still syncing
	if w.syncing.Load() {
		return false
	}
	start := time.Now()

	// Set the coinbase if the worker is running or it's required
	var coinbase common.Address
	if w.isRunning() {
		coinbase = w.etherbase()
		if coinbase == (common.Address{}) {
			log.Error("Refusing to mine without etherbase")
			return false
		}
	}

	stopTimer := time.NewTimer(0)
	defer stopTimer.Stop()
	<-stopTimer.C // discard the initial tick

	stopWaitTimer := time.NewTimer(0)
	defer stopWaitTimer.Stop()
	<-stopWaitTimer.C // discard the initial tick

	// validator can try several times to get the most profitable block,
	// as long as the timestamp is not reached.
	workList := make([]*environment, 0, 10)
	interruptCh := req.interruptCh
	if parent == nil {
		// Select the default parent after any wait on newWorkCh.
		parent = w.importedParent(w.chain.CurrentBlock())
	}
	parentHash := parent.header.Hash()
	var prevWork *environment
	// workList clean up
	defer func() {
		for _, wk := range workList {
			// only keep the best work, discard others.
			if wk == w.current {
				continue
			}
			wk.discard()
		}
	}()

LOOP:
	for {
		work, err := w.prepareWork(&generateParams{
			timestamp: uint64(req.timestamp),
			parent:    parent,
			coinbase:  coinbase,
			prevWork:  prevWork,
		}, false)
		if err != nil {
			return false
		}
		prevWork = work
		workList = append(workList, work)

		delay := w.delay(parent.chain, work.header, w.config.DelayLeftOver)
		if delay == nil {
			log.Warn("commitWork delay is nil, something is wrong")
			stopTimer = nil
		} else if *delay <= 0 {
			log.Debug("Not enough time for commitWork")
			break
		} else {
			if !w.inTurn(parent) && len(workList) == 1 {
				if parliaEngine, ok := w.engine.(*parlia.Parlia); ok {
					// When mining out of turn, continuous access to the txpool and trie database
					// may cause lock contention, slowing down transaction insertion and block importing.
					// Applying a backoff delay mitigates this issue and significantly reduces CPU usage.
					if blockInterval, err := parliaEngine.BlockInterval(parent.chain, parent.header); err == nil {
						beforeSealing := time.Until(time.UnixMilli(int64(work.header.MilliTimestamp())))
						if wait := beforeSealing - time.Duration(blockInterval)*time.Millisecond; wait > 0 {
							log.Debug("Applying backoff before mining", "block", work.header.Number, "waiting(ms)", wait.Milliseconds())
							select {
							case <-time.After(wait):
							case <-interruptCh:
								log.Debug("CommitWork interrupted: new block imported or resubmission triggered", "block", work.header.Number)
								return false
							}
						}
					}
				}
			}
			log.Debug("commitWork stopTimer", "block", work.header.Number,
				"header time", time.UnixMilli(int64(work.header.MilliTimestamp())),
				"commit delay", *delay, "DelayLeftOver", w.config.DelayLeftOver)
			stopTimer.Reset(*delay)
		}

		// Only multi-round builds wait for new transactions after filling.
		var sub event.Subscription
		var txsCh chan core.NewTxsEvent
		if interruptCh != nil && stopTimer != nil {
			txsCh = make(chan core.NewTxsEvent, txChanSize)
			sub = w.eth.TxPool().SubscribeTransactions(txsCh, true)
			if sub != nil {
				defer sub.Unsubscribe()
			}
		}

		// Fill pending transactions from the txpool into the block.
		fillStart := time.Now()
		err = w.fillTransactions(interruptCh, work, stopTimer, nil)
		fillDuration := time.Since(fillStart)
		if parent.isUnimported() && len(workList) == 1 {
			// Record the start of the first round without logging on the way into execution.
			log.Debug("Candidate first packing round", "startNs", fillStart.UnixNano(), "endNs", fillStart.Add(fillDuration).UnixNano(),
				"parent", parentHash, "number", work.header.Number, "txs", work.tcount, "err", err)
		}
		switch {
		case errors.Is(err, errBlockInterruptedByNewHead):
			// work.discard()
			log.Debug("commitWork abort", "err", err)
			return false
		case errors.Is(err, errBlockInterruptedByRecommit):
			fallthrough
		case errors.Is(err, errBlockInterruptedByTimeout):
			fallthrough
		case errors.Is(err, errBlockInterruptedByOutOfGas):
			// break the loop to get the best work
			log.Debug("commitWork finish", "reason", err)
			break LOOP
		}

		if interruptCh == nil || stopTimer == nil {
			// it is single commit work, no need to try several time.
			log.Info("commitWork interruptCh or stopTimer is nil")
			break
		}

		newTxsNum := 0
		// stopTimer was the maximum delay for each fillTransactions
		// but now it is used to wait until (head.Time - DelayLeftOver) is reached.
		stopTimer.Reset(time.Until(time.UnixMilli(int64(work.header.MilliTimestamp()))) - *w.config.DelayLeftOver)
	LOOP_WAIT:
		for {
			select {
			case <-stopTimer.C:
				log.Debug("commitWork stopTimer expired")
				break LOOP
			case <-interruptCh:
				log.Debug("commitWork interruptCh closed, new block imported or resubmit triggered")
				return false
			case ev := <-txsCh:
				delay := w.delay(parent.chain, work.header, w.config.DelayLeftOver)
				log.Debug("commitWork txsCh arrived", "fillDuration", fillDuration.String(),
					"delay", delay.String(), "work.tcount", work.tcount,
					"newTxsNum", newTxsNum, "len(ev.Txs)", len(ev.Txs))
				if *delay < fillDuration {
					// There may not have enough time for another fillTransactions.
					break LOOP
				} else if *delay < fillDuration*2 {
					// We can schedule another fillTransactions, but the time is limited,
					// probably it is the last chance, schedule it immediately.
					break LOOP_WAIT
				} else {
					// There is still plenty of time left.
					// We can wait a while to collect more transactions before
					// schedule another fillTransaction to reduce CPU cost.
					// There will be 2 cases to schedule another fillTransactions:
					//   1.newTxsNum >= work.tcount
					//   2.no much time left, have to schedule it immediately.
					newTxsNum = newTxsNum + len(ev.Txs)
					if newTxsNum >= work.tcount {
						break LOOP_WAIT
					}
					stopWaitTimer.Reset(*delay - fillDuration*2)
				}
			case <-stopWaitTimer.C:
				if newTxsNum > 0 {
					break LOOP_WAIT
				}
			}
		}
		// if sub's channel if full, it will block other NewTxsEvent subscribers,
		// so unsubscribe ASAP and Unsubscribe() is re-enterable, safe to call several time.
		if sub != nil {
			sub.Unsubscribe()
		}
	}
	// get the most profitable work
	bestWork := workList[0]
	bestReward := new(uint256.Int)
	for i, wk := range workList {
		balance := wk.state.GetBalance(consensus.SystemAddress)
		log.Debug("Get the most profitable work", "index", i, "balance", balance, "bestReward", bestReward)
		if balance.Cmp(bestReward) > 0 {
			bestWork = wk
			// Finalizing the local candidate can change its fee balance.
			bestReward.Set(balance)
		}
	}

	var localCandidate *task
	if parent.isUnimported() {
		candidate, candidateErr := w.commit(bestWork, nil, start)
		if candidate == nil && candidateErr == nil {
			return false
		}
		waitStart := time.Now()
		imported, err := w.awaitImportAndCheck(parent, interruptCh)
		log.Debug("Waited for parent import", "parent", parentHash, "elapsed", common.PrettyDuration(time.Since(waitStart)), "err", err)
		if err != nil {
			return false
		}
		if candidateErr == nil {
			candidateErr = w.completeCandidate(imported, parent.candidateState, candidate)
		}
		if candidateErr != nil {
			// An unusable local block must not outbid a valid Bid or BidBlock.
			log.Debug("Discarding local candidate", "parent", parentHash, "err", candidateErr)
			bestReward.Clear()
		} else {
			localCandidate = candidate
		}
	}

	// when out-turn, use bestWork to prevent bundle leakage.
	// when in-turn, compare with remote work.
	var bestBid *BidRuntime
	var bestBidBlock *buildertypes.DecodedBidBlock
	var bidBlockCommitted bool
	var bidBlockFallback bool
	var simBidBlockReward *uint256.Int
	var simBidValidatorReward *uint256.Int
	var localValidatorReward *uint256.Int
	// Cached builder bids must not replace the validator's Amsterdam activation block.
	if w.bidFetcher != nil && bestWork.header.Difficulty.Cmp(diffInTurn) == 0 &&
		!w.chainConfig.IsOnAmsterdam(bestWork.header.Number, parent.header.Time, bestWork.header.Time) {
		inturnBlocksGauge.Inc(1)
		localValidatorReward = new(uint256.Int).Mul(bestReward, uint256.NewInt(*w.config.Mev.ValidatorCommission))
		localValidatorReward.Div(localValidatorReward, uint256.NewInt(10000))

		// We want to start sealing the block as late as possible here if mev is enabled, so we could give builder the chance to send their final bid.
		// Time left till sealing the block.
		tillSealingTime := time.Until(time.UnixMilli(int64(bestWork.header.MilliTimestamp()))) - *w.config.DelayLeftOver
		if tillSealingTime > 0 {
			// Still some time left, wait for the best bid.
			// This happens during the peak time of the network, the local block building LOOP would break earlier than
			// the final sealing time by meeting the errBlockInterruptedByOutOfGas criteria.

			log.Info("commitWork local building finished, wait for the best bid", "tillSealingTime", common.PrettyDuration(tillSealingTime))
			stopTimer.Reset(tillSealingTime)
			select {
			case <-stopTimer.C:
			case <-interruptCh:
				log.Debug("commitWork interruptCh closed, new block imported or resubmit triggered")
				return false
			case <-w.exitCh:
				return false
			}
		}

		// Stage 1 candidate A — legacy SendBid (simBid).
		bestBid = w.bidFetcher.GetBestBid(bestWork.header.ParentHash)
		if bestBid != nil {
			bidExistGauge.Inc(1)
			bestBidGasUsedGauge.Update(int64(bestBid.bid.GasUsed) / 1_000_000)
			bestWorkGasUsedGauge.Update(int64(bestWork.header.GasUsed) / 1_000_000)
			simBidBlockReward = uint256.MustFromBig(bestBid.packedBlockReward)
			simBidValidatorReward = uint256.MustFromBig(bestBid.packedValidatorReward)
		}

		// Stage 1 candidate B — SendBidBlock.
		bestBidBlock = w.bidFetcher.GetBestBidBlock(parentHash)
		if bestBidBlock != nil {
			bidBlockExistGauge.Inc(1)
		}
	}

	if parent.isUnimported() {
		if !w.isRunning() || w.syncing.Load() {
			return false
		}
		if _, err := w.candidateParentHeader(parentHash, interruptCh); err != nil {
			log.Debug("Discarding candidate block", "parent", parentHash, "err", err)
			return false
		}
	}
	if bestBidBlock != nil && w.selectBidBlock(bestBidBlock, simBidBlockReward, simBidValidatorReward, bestReward) {
		bidBlockWinGauge.Inc(1)
		task, err := w.prepareBidBlockTask(bestBidBlock, start)
		if err != nil {
			log.Error("Failed to prepare bid block, fallback",
				"builder", bestBidBlock.Builder,
				"err", err)
			bidBlockFallback = true
		} else {
			systemTxCount := len(bestBidBlock.Txs) - bestBidBlock.SystemTxStart
			w.enqueueBidBlockTask(task, systemTxCount)
			bidBlockCommitted = true
			bidBlockCommitGauge.Inc(1)
			bidBlockGasUsedGauge.Update(int64(bestBidBlock.Header.GasUsed) / 1_000_000)
			bestWorkGasUsedGauge.Update(int64(bestWork.header.GasUsed) / 1_000_000)
		}
	}

	if bidBlockCommitted {
		if w.current != nil && !w.current.fromBid {
			w.current.discard()
		}
		w.current = nil
		return true
	}

	// simBid fallback. Re-runs the legacy dual-threshold gate against simBid
	// whenever no BidBlock is being committed.
	if bestBid != nil {
		if bestReward.Cmp(simBidBlockReward) < 0 &&
			localValidatorReward.Cmp(simBidValidatorReward) < 0 {
			bidWinGauge.Inc(1)
			if bestBid.greedyMerged {
				greedyMergeOnchainCounter.Inc(1)
			}
			bestWork = bestBid.env
			// Record MEV v1 (bid path) source and builder address.
			setBidMevInfo(bestWork.header, bestBid.bid.Builder, false)
			logMsg := "[BUILDER BLOCK]"
			if bidBlockFallback {
				logMsg = "[BUILDER BLOCK] (simBid fallback)"
			}
			log.Info(logMsg,
				"block", bestWork.header.Number.Uint64(),
				"builder", bestBid.bid.Builder,
				"blockReward", weiToEtherStringF6(simBidBlockReward.ToBig()),
				"validatorReward", weiToEtherStringF6(simBidValidatorReward.ToBig()),
				"bid", bestBid.bid.Hash().TerminalString(),
			)
		}
	}

	if bestWork.parent.isUnimported() {
		if localCandidate == nil {
			return false
		}
		if err := w.submitCandidate(localCandidate, interruptCh); err != nil {
			log.Debug("Discarding candidate block", "parent", parentHash, "err", err)
			return false
		}
	} else {
		if _, err := w.commit(bestWork, w.fullTaskHook, start); err != nil {
			return false
		}
	}

	// Swap out the old work with the new one, terminating any leftover
	// prefetcher processes in the mean time and starting a new one.
	if w.current != nil && !w.current.fromBid {
		w.current.discard()
	}
	w.current = bestWork
	return true
}

// awaitImportAndCheck waits for Core's import result and checks that the parent is still the canonical head.
func (w *worker) awaitImportAndCheck(parent *parentContext, interrupt <-chan int32) (*types.Header, error) {
	select {
	case err := <-parent.importResult:
		if err != nil {
			return nil, err
		}
	case <-interrupt:
		return nil, errBlockInterruptedByNewHead
	case <-w.exitCh:
		return nil, context.Canceled
	}
	return w.candidateParentHeader(parent.header.Hash(), interrupt)
}

// candidateParentHeader also checks for cancellation if import and interruption
// were both ready when the worker received the import result.
func (w *worker) candidateParentHeader(hash common.Hash, interrupt <-chan int32) (*types.Header, error) {
	select {
	case <-interrupt:
		return nil, errBlockInterruptedByNewHead
	case <-w.exitCh:
		return nil, context.Canceled
	default:
	}
	head := w.chain.CurrentBlock()
	if head.Hash() != hash {
		return nil, errBlockInterruptedByNewHead
	}
	return head, nil
}

// verifyCandidateParent checks the state used for speculative execution against
// the imported header. Hash a copy so the original overlay remains reusable.
func (w *worker) verifyCandidateParent(imported *types.Header, overlay *state.StateDB) error {
	parentState := overlay.Copy()
	root := parentState.IntermediateRoot(w.chainConfig.Rules(imported.Number, imported.Difficulty.Sign() == 0, imported.Time))
	if err := parentState.Error(); err != nil {
		return err
	}
	if root != imported.Root {
		return fmt.Errorf("candidate parent state root %s does not match imported root %s", root, imported.Root)
	}
	return nil
}

// completeCandidate rebuilds the child from the imported parent as soon as both
// the import and local assembly finish. Parent verification can overlap the
// rebuild and bid collection, even if a builder ultimately wins.
func (w *worker) completeCandidate(imported *types.Header, overlay *state.StateDB, work *task) error {
	check := make(chan error, 1) // The worker may discard this candidate without waiting.
	w.wg.Go(func() { check <- w.verifyCandidateParent(imported, overlay) })

	header := work.block.Header()
	statedb, err := w.chain.StateFromBAL(imported, header, work.block.AccessList())
	if err != nil {
		return err
	}
	header.Root = statedb.IntermediateRoot(w.chainConfig.Rules(header.Number, header.Difficulty.Sign() == 0, header.Time))
	if err := statedb.Error(); err != nil {
		return err
	}
	work.block = work.block.WithSeal(header)
	work.state = statedb
	work.parentCheck = check
	return nil
}

// submitCandidate releases a completed local winner only once, after its
// parent state has been verified and the parent is still the canonical head.
func (w *worker) submitCandidate(work *task, interrupt <-chan int32) error {
	if work.parentCheck == nil {
		return nil // The worker has already consumed this candidate.
	}
	select {
	case err := <-work.parentCheck:
		work.parentCheck = nil
		if err != nil {
			return err
		}
	case <-interrupt:
		return errBlockInterruptedByNewHead
	case <-w.exitCh:
		return context.Canceled
	}
	if w.fullTaskHook != nil {
		w.fullTaskHook()
	}
	if _, err := w.candidateParentHeader(work.block.ParentHash(), interrupt); err != nil {
		return err
	}
	select {
	case <-interrupt:
		return errBlockInterruptedByNewHead
	case <-w.exitCh:
		return context.Canceled
	case w.taskCh <- work:
		log.Info("Commit candidate sealing work", "number", work.block.Number(), "parent", work.block.ParentHash(),
			"root", work.block.Root(), "elapsed", common.PrettyDuration(time.Since(work.miningStartAt)))
		return nil
	}
}

// inTurn reports whether the worker is in turn to build on parent.
func (w *worker) inTurn(parent *parentContext) bool {
	validator, _ := w.engine.NextInTurnValidator(parent.chain, parent.header)
	return validator != common.Address{} && validator == w.etherbase()
}

// commit assembles the block after running post-transaction state changes.
// Work on an unimported parent is returned for completion after import.
func (w *worker) commit(env *environment, interval func(), start time.Time) (*task, error) {
	if w.isRunning() {
		if env.committed {
			log.Warn("Invalid work commit: already committed", "number", env.header.Number.Uint64())
			return nil, nil
		}
		if interval != nil {
			interval()
		}
		fees := env.state.GetBalance(consensus.SystemAddress).ToBig()
		feesInEther := new(big.Float).Quo(new(big.Float).SetInt(fees), big.NewFloat(params.Ether))
		// Withdrawals are set to nil here, because this is only called in PoW.
		finalizeStart := time.Now()
		body := types.Body{Transactions: env.txs}
		if env.header.EmptyWithdrawalsHash() {
			body.Withdrawals = make([]*types.Withdrawal, 0)
		}
		header := types.CopyHeader(env.header)
		var (
			block    *types.Block
			receipts []*types.Receipt
			err      error
		)
		if env.parent.isUnimported() {
			engine, ok := w.engine.(*parlia.Parlia)
			if !ok {
				return nil, errors.New("building on an unimported parent requires Parlia")
			}
			block, receipts, err = engine.FinalizeAndAssembleWithoutStateRoot(env.parent.chain, header,
				env.state, &body, env.receipts, nil, env.bal)
		} else {
			block, receipts, err = core.AssembleBlock(w.engine, env.parent.chain, header, env.state, &body, env.receipts, env.bal)
		}
		env.committed = true
		if err != nil {
			return nil, err
		}
		if dbErr := env.state.Error(); dbErr != nil {
			return nil, fmt.Errorf("%w: %v", errStateReadFailure, dbErr)
		}
		env.txs = body.Transactions
		env.receipts = receipts
		finalizeBlockTimer.UpdateSince(finalizeStart)

		if err := env.lane.Verify(block.GasUsed(), env.gasPool); err != nil {
			paymentLaneDeclineCounter.Inc(1)
			log.Error("Payment lane refused to seal", "number", block.Number(), "err", err)
			return nil, err
		}
		budget := env.lane.Budget
		if !env.lane.On() {
			budget = paymentlane.Budget{}
		}
		amsterdam := w.chainConfig.IsAmsterdam(env.header.Number, env.header.Time)
		recordPaymentLaneMetrics(budget, amsterdam)

		// If Cancun enabled, sidecars can't be nil then.
		if w.chainConfig.IsCancun(env.header.Number, env.header.Time) && env.sidecars == nil {
			env.sidecars = make(types.BlobSidecars, 0)
		}
		block = block.WithSidecars(env.sidecars)
		work := &task{receipts: receipts, block: block, createdAt: time.Now(), miningStartAt: start}
		if env.parent.isUnimported() {
			// Rebuild the writable post-state from the imported parent before sealing.
			return work, nil
		}
		work.state = env.state

		select {
		case w.taskCh <- work:
			logContext := []any{"number", block.Number(), "sealhash", w.engine.SealHash(block.Header()),
				"txs", len(env.txs), "blobs", env.blobs, "gas", block.GasUsed(), "generalLaneYielded", env.generalLaneYielded,
				"fees", feesInEther, "elapsed", common.PrettyDuration(time.Since(start))}
			logContext = append(logContext, paymentLaneLogContext(budget, amsterdam)...)
			log.Info("Commit new sealing work", logContext...)

		case <-w.exitCh:
			log.Info("Worker has exited")
		}
	}
	return nil, nil
}

// getSealingBlock generates the sealing block based on the given parameters.
// The generation result will be passed back via the given channel no matter
// the generation itself succeeds or not.
func (w *worker) getSealingBlock(params *generateParams) *newPayloadResult {
	req := &getWorkReq{
		params: params,
		result: make(chan *newPayloadResult, 1),
	}
	select {
	case w.getWorkCh <- req:
		return <-req.result
	case <-w.exitCh:
		return &newPayloadResult{err: errors.New("miner closed")}
	}
}

func (w *worker) tryWaitProposalDoneWhenStopping() {
	parlia, ok := w.engine.(*parlia.Parlia)
	// if the consensus is not parlia, just skip waiting
	if !ok {
		return
	}

	currentHeader := w.chain.CurrentBlock()
	currentBlock := currentHeader.Number.Uint64()
	startBlock, endBlock, err := parlia.NextProposalBlock(w.chain, currentHeader, w.coinbase)
	if err != nil {
		log.Warn("Failed to get next proposal block, skip waiting", "err", err)
		return
	}

	log.Info("Checking miner's next proposal block", "current", currentBlock,
		"proposalStart", startBlock, "proposalEnd", endBlock, "maxWait", *w.config.MaxWaitProposalInSecs)
	if endBlock <= currentBlock {
		log.Warn("next proposal end block has passed, ignore")
		return
	}
	blockInterval, err := parlia.BlockInterval(w.chain, currentHeader)
	if err != nil {
		log.Debug("failed to get BlockInterval when tryWaitProposalDoneWhenStopping")
	}
	if startBlock > currentBlock && ((startBlock-currentBlock)*blockInterval/1000) > *w.config.MaxWaitProposalInSecs {
		log.Warn("the next proposal start block is too far, just skip waiting")
		return
	}

	// wait one more block for safety
	waitSecs := (endBlock - currentBlock + 1) * blockInterval / 1000
	log.Info("The miner will propose in later, waiting for the proposal to be done",
		"currentBlock", currentBlock, "nextProposalStart", startBlock, "nextProposalEnd", endBlock, "waitTime", waitSecs)
	time.Sleep(time.Duration(waitSecs) * time.Second)
}

// signalToErr converts the interruption signal to a concrete error type for return.
// The given signal must be a valid interruption signal.
func signalToErr(signal int32) error {
	switch signal {
	case commitInterruptNone:
		return nil
	case commitInterruptNewHead:
		return errBlockInterruptedByNewHead
	case commitInterruptResubmit:
		return errBlockInterruptedByRecommit
	case commitInterruptTimeout:
		return errBlockInterruptedByTimeout
	case commitInterruptOutOfGas:
		return errBlockInterruptedByOutOfGas
	case commitInterruptBetterBid:
		return errBlockInterruptedByBetterBid
	default:
		panic(fmt.Errorf("undefined signal %d", signal))
	}
}
