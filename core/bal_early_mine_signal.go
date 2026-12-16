package core

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params/forks"
)

type earlyMiningKey struct{}

// BALEarlyMineContext lets the miner build a child while Parent is being imported.
// The child can only be reused after Parent becomes canonical.
type BALEarlyMineContext struct {
	Parent   *types.Block
	active   atomic.Bool
	imported chan struct{}
	canceled chan struct{}
	once     sync.Once
}

// NewChildState starts building on the parent once the miner has accepted it.
func (r *BALEarlyMineContext) NewChildState(pre *state.StateDB) (*state.StateDB, error) {
	select {
	case <-r.canceled:
		return nil, context.Canceled
	case <-r.imported:
		return nil, context.Canceled
	default:
	}
	r.active.Store(true)
	return pre.NewChildWithBAL(r.Parent, max(1, runtime.GOMAXPROCS(0)/2))
}

// StopBuilding signals that early mining is no longer active.
func (r *BALEarlyMineContext) StopBuilding() { r.active.Store(false) }

// EnableBALEarlyMining registers the miner before imports start offering work.
func (bc *BlockChain) EnableBALEarlyMining() <-chan *BALEarlyMineContext {
	if !bc.chainmu.TryLock() {
		return nil
	}
	defer bc.chainmu.Unlock()
	if bc.balEarlyMineCh == nil {
		bc.balEarlyMineCh = make(chan *BALEarlyMineContext)
	}
	return bc.balEarlyMineCh
}

func (bc *BlockChain) triggerBALEarlyMine(ctx context.Context, parent *types.Header, block *types.Block, cfg ExecuteConfig) (context.Context, *BALEarlyMineContext) {
	if !bc.useBALExecution(block, bc.overrideTracerActivation(cfg.EnableTracer), cfg.MakeWitness || cfg.StatelessSelfValidation) {
		return ctx, nil
	}
	if bc.NoTries() || bc.chainConfig.IsUBT(block.Number(), block.Time()) || bc.CurrentBlock().Hash() != block.ParentHash() {
		return ctx, nil
	}
	if bc.chainConfig.LatestFork(parent.Time) != forks.Ptolemy || bc.chainConfig.LatestFork(block.Time()) != forks.Ptolemy {
		return ctx, nil
	}
	r := &BALEarlyMineContext{
		Parent:   block,
		imported: make(chan struct{}),
		canceled: make(chan struct{}),
	}
	select {
	case bc.balEarlyMineCh <- r:
		return context.WithValue(ctx, earlyMiningKey{}, r), r
	default:
		return ctx, nil
	}
}

// ParentImported signals successful canonical import, independent of candidate cancellation.
func (r *BALEarlyMineContext) ParentImported() <-chan struct{} { return r.imported }
func (r *BALEarlyMineContext) Canceled() <-chan struct{}       { return r.canceled }

// Cancel stops early mining without interrupting the parent import.
func (r *BALEarlyMineContext) Cancel() { r.once.Do(func() { close(r.canceled) }) }

func (r *BALEarlyMineContext) finish(canonical bool) {
	if canonical {
		close(r.imported)
	} else {
		r.Cancel()
	}
}
