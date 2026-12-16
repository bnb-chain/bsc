package miner

import (
	"errors"
	"runtime/debug"
	"time"

	mapset "github.com/deckarep/golang-set/v2"
	"github.com/holiman/uint256"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/paymentlane"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params/forks"
)

const (
	earlyHandoffBudget = time.Millisecond
	earlyRefillDelay   = 8 * time.Millisecond
)

type chainView interface {
	consensus.ChainReader
	Engine() consensus.Engine
}

// Use the worker's configured engine on the canonical chain.
func (w *worker) engineFor(chain chainView) consensus.Engine {
	if chain == w.chain {
		return w.engine
	}
	return chain.Engine()
}

// Each import can produce one early candidate.
type earlyWork struct {
	*core.BALEarlyMineContext
	chain      *parlia.BALEarlyMineView
	generation uint64
	finish     chan struct{} // Stop filling and hand off the candidate.
	result     chan earlyResult
}

type earlyResult struct {
	env   *environment
	input workInput
}

// Capture the execution inputs before filling changes GasUsed and BlobGasUsed.
type workInput struct {
	header      common.Hash
	coinbase    common.Address
	gas, quota  uint64
	laneEnabled bool
}

func (env *environment) input() workInput {
	return workInput{
		header:      env.header.Hash(),
		coinbase:    env.coinbase,
		gas:         env.gasPool.Available(false),
		quota:       env.lane.Budget.PaymentLaneQuota,
		laneEnabled: env.lane.On(),
	}
}

func (w *worker) startBALEarlyMine() {
	p, ok := w.engine.(*parlia.Parlia)
	if !ok || !w.config.BALEarlyMine || w.chainConfig.PtolemyTime == nil {
		return
	}
	if requests := w.chain.EnableBALEarlyMine(); requests != nil {
		w.wg.Add(1)
		go w.balEarlyMineLoop(p, requests)
	}
}

// balEarlyMineLoop handles one request at a time. Imports never queue behind it.
func (w *worker) balEarlyMineLoop(p *parlia.Parlia, requests <-chan *core.BALEarlyMineContext) {
	defer w.wg.Done()
	for {
		select {
		case <-w.exitCh:
			return
		case req := <-requests:
			w.buildEarlyWork(p, req)
		}
	}
}

func (w *worker) buildEarlyWork(p *parlia.Parlia, req *core.BALEarlyMineContext) {
	defer func() {
		if cause := recover(); cause != nil {
			log.Error("Early block construction failed", "panic", cause, "stack", string(debug.Stack()))
		}
	}()
	generation := w.earlyGeneration.Load()
	if !w.isRunning() || w.syncing.Load() {
		return
	}
	signer := w.etherbase()
	if signer == (common.Address{}) {
		return
	}
	parent := req.Parent.Header()
	chain := p.NewBALEarlyMineView(w.chain, parent, signer)
	if chain == nil {
		return
	}
	remaining := time.Until(time.UnixMilli(int64(parent.MilliTimestamp())).Add(chain.BlockInterval()))
	if remaining <= 0 {
		return
	}
	timeout := time.AfterFunc(remaining, req.Cancel)
	defer timeout.Stop()
	e := &earlyWork{
		BALEarlyMineContext: req,
		chain:               chain,
		generation:          generation,
		finish:              make(chan struct{}),
		result:              make(chan earlyResult),
	}
	defer close(e.result)
	w.earlyWork.Store(e)
	defer w.earlyWork.Store(nil)
	if generation != w.earlyGeneration.Load() || !w.isRunning() || isClosed(req.Canceled()) || isClosed(req.ParentImported()) {
		return
	}
	defer req.StopBuilding()
	env, err := w.makeEarlyEnv(e, signer)
	if err != nil {
		return
	}
	defer func() {
		if env != nil {
			env.discard()
		}
	}()
	input := env.input()
	err = w.fillEarlyTransactions(e, env)
	if err != nil && !errors.Is(err, errBlockInterruptedByTimeout) && !errors.Is(err, errBlockInterruptedByOutOfGas) {
		return
	}
	if isClosed(req.Canceled()) || len(env.txs) == 0 {
		return
	}
	if chain.MissingAncestor() {
		log.Debug("Discarding early work, missing ancestor", "parentNumber", req.Parent.NumberU64(), "parentHash", req.Parent.Hash())
		return
	}
	if env.state.Error() != nil {
		return
	}

	// Wait for canonical import before handing the candidate to the worker.
	select {
	case <-req.ParentImported():
	case <-req.Canceled():
		return
	}
	if w.chain.CurrentBlock().Hash() != req.Parent.Hash() {
		return
	}
	if err := env.state.UseCommittedReader(); err != nil {
		log.Debug("Discarding early work, state handoff failed", "parentNumber", req.Parent.NumberU64(), "parentHash", req.Parent.Hash(), "err", err)
		return
	}
	env.state.GetBalance(consensus.SystemAddress)
	if env.state.Error() != nil {
		return
	}
	select {
	case e.result <- earlyResult{env: env, input: input}:
		env = nil // ownership moves to commitWork
	case <-req.Canceled():
	}
}

func (w *worker) prepareEarlyHeader(chain chainView, parent *types.Header, coinbase common.Address) (*types.Header, error) {
	w.confMu.RLock()
	defer w.confMu.RUnlock()
	return w.prepareHeader(chain, parent, &generateParams{timestamp: uint64(time.Now().Unix()), coinbase: coinbase})
}

func (w *worker) makeEarlyEnv(early *earlyWork, coinbase common.Address) (*environment, error) {
	base := w.chain.CurrentBlock()
	if base.Hash() != early.Parent.ParentHash() {
		return nil, errBlockInterruptedByNewHead
	}
	parent := early.chain.CurrentHeader()
	header, err := w.prepareEarlyHeader(early.chain, parent, coinbase)
	if err != nil {
		return nil, err
	}
	if header.Coinbase != coinbase || header.Difficulty.Cmp(diffInTurn) != 0 || early.chain.IsBreatheBlock(header.Time) ||
		w.chainConfig.LatestFork(header.Time) != forks.Ptolemy || w.chainConfig.IsUBT(header.Number, header.Time) ||
		!canApplyEarlyBAL(early.Parent.AccessList()) {
		return nil, errors.New("block not eligible for early mining")
	}
	pre, err := w.chain.StateAt(base.Root, base.Number, base.Time)
	if err != nil {
		return nil, err
	}
	state, err := early.NewChildState(pre)
	if err != nil {
		return nil, err
	}
	lane := core.CachedLaneState(w.chainConfig, early.chain.Engine(), header, state)
	if lane == nil {
		return nil, errors.New("payment lane metadata unavailable")
	}
	return w.newEnvironment(early.chain, parent, header, coinbase, state, lane), nil
}

// Bound speculative work before applying the BAL. The payment lane cache
// needs the committed storage root if its contract changed.
func canApplyEarlyBAL(list *bal.BlockAccessList) bool {
	const (
		maxAccounts  = 4096
		maxSlots     = 16384
		maxCodeBytes = 1 << 20
	)
	if list == nil {
		return false
	}
	var accounts, slots, codeBytes int
	for _, entry := range *list {
		if len(entry.StorageChanges) == 0 && len(entry.CodeChanges) == 0 &&
			len(entry.NonceChanges) == 0 && len(entry.BalanceChanges) == 0 {
			continue
		}
		if entry.Address == paymentlane.ContractAddress {
			return false
		}
		accounts++
		slots += len(entry.StorageChanges)
		if n := len(entry.CodeChanges); n != 0 {
			codeBytes += len(entry.CodeChanges[n-1].NewCode)
		}
		if accounts > maxAccounts || slots > maxSlots || codeBytes > maxCodeBytes {
			return false
		}
	}
	return true
}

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
			if w.chain.CurrentBlock().Hash() != env.header.ParentHash {
				return false
			}
			left := w.delay(env.header, w.config.DelayLeftOver)
			if left == nil {
				return false
			}
			if *left-earlyHandoffBudget < time.Until(deadline) {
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

// The pool can hold replacements with different hashes for the same nonce.
func skipConsumedNonces(pending map[common.Address][]*txpool.LazyTransaction, parent bal.BlockAccessList) {
	for i := range parent {
		acc := &parent[i]
		if len(acc.NonceChanges) == 0 {
			continue
		}
		nonce := acc.NonceChanges[len(acc.NonceChanges)-1].PostNonce
		txs := pending[acc.Address]
		for len(txs) > 0 && txs[0].Tx != nil && txs[0].Tx.Nonce() < nonce {
			txs = txs[1:]
		}
		if len(txs) == 0 {
			delete(pending, acc.Address)
		} else {
			pending[acc.Address] = txs
		}
	}
}

// Only the matching head event may claim this import, never a timer or RPC.
func (w *worker) earlyWorkForHead(head *types.Header) *earlyWork {
	e := w.earlyWork.Load()
	if e == nil {
		return nil
	}
	hash := head.Hash()
	if w.chain.CurrentBlock().Hash() != hash || e.Parent.ParentHash() == hash {
		return nil
	}
	if e.Parent.Hash() != hash {
		e.Cancel()
		return nil
	}
	if !isClosed(e.ParentImported()) {
		return nil
	}
	return e
}

// With normal mining disabled, only an interruption aborts the whole round.
func (w *worker) waitEarlyWork(e *earlyWork, input workInput, interruptCh <-chan int32) (candidate *environment, interrupted bool) {
	select {
	case result := <-e.result:
		return w.checkEarlyWork(e, result, input), false
	case <-e.Canceled():
		return nil, false
	case <-interruptCh:
		return nil, true
	case <-w.exitCh:
		return nil, true
	}
}

// Stop filling and collect the early candidate within the handoff budget.
func (w *worker) takeEarlyWork(e *earlyWork, input workInput, header *types.Header) *environment {
	select {
	case result := <-e.result:
		return w.checkEarlyWork(e, result, input)
	case <-e.Canceled():
		return nil
	default:
	}
	close(e.finish)
	// Never spend the time reserved for finalization waiting for early work.
	left := time.Until(time.UnixMilli(int64(header.MilliTimestamp()))) - *w.config.DelayLeftOver
	if left > 0 {
		select {
		case result := <-e.result:
			return w.checkEarlyWork(e, result, input)
		case <-e.Canceled():
		case <-time.After(min(left, earlyHandoffBudget)):
		}
	}
	e.Cancel()
	return nil
}

func (w *worker) checkEarlyWork(e *earlyWork, result earlyResult, input workInput) *environment {
	env := result.env
	if env == nil {
		return nil
	}
	parentHash := e.Parent.Hash()
	slot := time.UnixMilli(int64(env.header.MilliTimestamp()))
	p := w.engine.(*parlia.Parlia)
	signer, generation := input.coinbase, e.generation
	expires := slot.Add(e.chain.BlockInterval())
	env.guard = func() bool {
		return w.isRunning() && !w.syncing.Load() && w.earlyGeneration.Load() == generation &&
			p.IsCurrentSigner(signer) && time.Now().Before(expires) && w.chain.CurrentBlock().Hash() == parentHash
	}
	if isClosed(e.Canceled()) || result.input != input || env.header.ParentHash != parentHash ||
		!time.Now().Before(slot) || !env.guard() {
		env.discard()
		return nil
	}
	return env
}

// Prefer normal work on ties and keep it available if early assembly fails.
func pickBestLocalWork(workList []*environment, early *environment) (best, fallback *environment, reward *uint256.Int) {
	reward = new(uint256.Int)
	for i, work := range workList {
		if work == early {
			continue
		}
		balance := work.state.GetBalance(consensus.SystemAddress)
		log.Debug("Get the most profitable work", "index", i, "balance", balance, "bestReward", reward)
		if best == nil || balance.Cmp(reward) > 0 {
			best, reward = work, balance
		}
	}
	if early != nil {
		balance := early.state.GetBalance(consensus.SystemAddress)
		if best == nil || balance.Cmp(reward) > 0 {
			return early, best, balance
		}
	}
	return best, nil, reward
}

func (w *worker) commitEarlyWork(early, fallback *environment, interruptCh <-chan int32, start time.Time) *environment {
	err := w.commit(early, w.fullTaskHook, start)
	if err == nil {
		return early
	}
	if fallback == nil || errors.Is(err, errBlockInterruptedByNewHead) || !early.guard() ||
		time.Now().UnixMilli() >= int64(fallback.header.MilliTimestamp()) {
		return nil
	}
	select {
	case <-interruptCh:
		return nil
	default:
	}
	log.Warn("Early block assembly failed, using normal work", "err", err)
	if err := w.commit(fallback, nil, start); err != nil {
		return nil
	}
	return fallback
}

// A miner restart or signer change also invalidates work already handed to the sealer.
func (w *worker) resetBALEarlyMine() {
	w.earlyGeneration.Add(1)
	w.cancelEarlyWork()
}

func (w *worker) cancelEarlyWork() {
	if e := w.earlyWork.Load(); e != nil {
		e.Cancel()
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (w *worker) sealTask(task *task, stop <-chan struct{}) error {
	if task.guard == nil {
		return w.engine.Seal(w.chain, task.block, w.resultCh, stop)
	}
	return w.engine.(*parlia.Parlia).SealWithGuard(w.chain, task.block, w.resultCh, stop, func() bool {
		return !isClosed(stop) && task.guard()
	})
}
