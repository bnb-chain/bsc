package miner

import (
	"errors"
	"runtime/debug"
	"time"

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

type miningChain interface {
	consensus.ChainReader
	Engine() consensus.Engine
}

// Each import can produce one early candidate.
type earlyWork struct {
	*core.EarlyMiningRequest
	chain      *parlia.BALEarlyMiningChain
	generation uint64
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

// A miner restart or signer change also invalidates work already handed to the sealer.
func (w *worker) resetEarlyMining() {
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

// balEarlyMiningLoop handles one request at a time. Imports never queue behind it.
func (w *worker) balEarlyMiningLoop(p *parlia.Parlia, requests <-chan *core.EarlyMiningRequest) {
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

func (w *worker) buildEarlyWork(p *parlia.Parlia, req *core.EarlyMiningRequest) {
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
	chain := p.NewBALEarlyMiningChain(w.chain, parent, signer)
	if chain == nil {
		return
	}
	remaining := time.Until(time.UnixMilli(int64(parent.MilliTimestamp())).Add(chain.BlockInterval()))
	if remaining <= 0 {
		return
	}
	timeout := time.AfterFunc(remaining, req.Cancel)
	defer timeout.Stop()
	e := &earlyWork{EarlyMiningRequest: req, chain: chain, generation: generation, result: make(chan earlyResult)}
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
	delay := chain.Engine().Delay(chain, env.header, w.config.DelayLeftOver)
	const handoffBudget = time.Millisecond
	if delay == nil || *delay <= handoffBudget || env.state.Error() != nil {
		return
	}
	timer := time.NewTimer(*delay - handoffBudget)
	defer timer.Stop()

	// The turn-end budget starts after import, just as it does for normal mining.
	imported := req.ParentImported()
	env.guard = func() bool {
		if imported != nil && isClosed(imported) {
			imported = nil
			if left := w.delay(chain, env.header, w.config.DelayLeftOver); left != nil {
				timer.Reset(*left - handoffBudget)
			}
		}
		return !isClosed(req.Canceled())
	}
	input := env.input()
	if isClosed(req.ParentImported()) || isClosed(req.Canceled()) {
		return
	}
	env.parentBAL = req.Parent.AccessList()
	err = w.fillTransactions(nil, env, timer, nil)
	env.parentBAL = nil
	if err != nil && !errors.Is(err, errBlockInterruptedByTimeout) && !errors.Is(err, errBlockInterruptedByOutOfGas) {
		return
	}
	if len(env.txs) == 0 || chain.MissingAncestor() || env.state.Error() != nil {
		return
	}

	// Wait for canonical import before handing the candidate to the worker.
	select {
	case <-req.ParentImported():
	case <-req.Canceled():
		return
	}
	if w.chain.CurrentBlock().Hash() != req.Parent.Hash() || env.state.UseCommittedReader() != nil {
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

func (w *worker) prepareEarlyHeader(chain miningChain, parent *types.Header, coinbase common.Address) (*types.Header, error) {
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

func (w *worker) takeEarlyWork(e *earlyWork, input workInput) *environment {
	select {
	case result := <-e.result:
		return w.checkEarlyWork(e, result, input)
	default:
		e.Cancel()
		return nil
	}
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
			p.IsMiningSigner(signer) && time.Now().Before(expires) && w.chain.CurrentBlock().Hash() == parentHash
	}
	if isClosed(e.Canceled()) || result.input != input || env.header.ParentHash != parentHash ||
		!time.Now().Before(slot) || !env.guard() {
		env.discard()
		return nil
	}
	return env
}

func (w *worker) sealTask(task *task, stop <-chan struct{}) error {
	if task.guard == nil {
		return w.engine.Seal(w.chain, task.block, w.resultCh, stop)
	}
	return w.engine.(*parlia.Parlia).SealWithGuard(w.chain, task.block, w.resultCh, stop, func() bool {
		return !isClosed(stop) && task.guard()
	})
}
