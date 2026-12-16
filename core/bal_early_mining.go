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

// EarlyMiningRequest lets the miner build a child while Parent is being imported.
// The child can only be reused after Parent becomes canonical.
type EarlyMiningRequest struct {
	Parent   *types.Block
	active   atomic.Bool
	imported chan struct{}
	canceled chan struct{}
	once     sync.Once
}

// NewChildState starts building on the parent once the miner has accepted it.
func (r *EarlyMiningRequest) NewChildState(pre *state.StateDB) (*state.StateDB, error) {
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

// StopBuilding restores the default limit for subsequent import pools.
func (r *EarlyMiningRequest) StopBuilding() { r.active.Store(false) }

// Each import pool samples the budget at startup, without waiting for the miner.
func importWorkers(ctx context.Context) int {
	workers := runtime.GOMAXPROCS(0)
	if req, ok := ctx.Value(earlyMiningKey{}).(*EarlyMiningRequest); ok && req.active.Load() {
		return max(1, workers/3)
	}
	return workers
}

// EnableBALEarlyMining registers the miner before imports start offering work.
func (bc *BlockChain) EnableBALEarlyMining() <-chan *EarlyMiningRequest {
	if !bc.chainmu.TryLock() {
		return nil
	}
	defer bc.chainmu.Unlock()
	if bc.earlyMiningCh == nil {
		bc.earlyMiningCh = make(chan *EarlyMiningRequest)
	}
	return bc.earlyMiningCh
}

func (bc *BlockChain) requestEarlyMining(ctx context.Context, parent *types.Header, block *types.Block, cfg ExecuteConfig) (context.Context, *EarlyMiningRequest) {
	if !bc.useBALExecution(block, bc.overrideTracerActivation(cfg.EnableTracer), cfg.MakeWitness || cfg.StatelessSelfValidation) {
		return ctx, nil
	}
	if bc.NoTries() || bc.chainConfig.IsUBT(block.Number(), block.Time()) || bc.CurrentBlock().Hash() != block.ParentHash() {
		return ctx, nil
	}
	if bc.chainConfig.LatestFork(parent.Time) != forks.Ptolemy || bc.chainConfig.LatestFork(block.Time()) != forks.Ptolemy {
		return ctx, nil
	}
	r := &EarlyMiningRequest{
		Parent:   block,
		imported: make(chan struct{}),
		canceled: make(chan struct{}),
	}
	select {
	case bc.earlyMiningCh <- r:
		return context.WithValue(ctx, earlyMiningKey{}, r), r
	default:
		return ctx, nil
	}
}

// ParentImported signals successful canonical import, independent of candidate cancellation.
func (r *EarlyMiningRequest) ParentImported() <-chan struct{} { return r.imported }
func (r *EarlyMiningRequest) Canceled() <-chan struct{}       { return r.canceled }

// Cancel stops early mining without interrupting the parent import.
func (r *EarlyMiningRequest) Cancel() { r.once.Do(func() { close(r.canceled) }) }

func (r *EarlyMiningRequest) finish(canonical bool) {
	if canonical {
		close(r.imported)
	} else {
		r.Cancel()
	}
}
