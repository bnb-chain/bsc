package core

import (
	"sync"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params/forks"
)

// EarlyMiningRequest lets the miner build a child while Parent is being imported.
// The child can only be reused after Parent becomes canonical.
type EarlyMiningRequest struct {
	Parent   *types.Block
	imported chan struct{}
	canceled chan struct{}
	once     sync.Once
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

func (bc *BlockChain) requestEarlyMining(parent *types.Header, block *types.Block, cfg ExecuteConfig) *EarlyMiningRequest {
	if !bc.useBALExecution(block, bc.overrideTracerActivation(cfg.EnableTracer), cfg.MakeWitness || cfg.StatelessSelfValidation) {
		return nil
	}
	if bc.NoTries() || bc.chainConfig.IsUBT(block.Number(), block.Time()) || bc.CurrentBlock().Hash() != block.ParentHash() {
		return nil
	}
	if bc.chainConfig.LatestFork(parent.Time) != forks.Ptolemy || bc.chainConfig.LatestFork(block.Time()) != forks.Ptolemy {
		return nil
	}
	r := &EarlyMiningRequest{
		Parent:   block,
		imported: make(chan struct{}),
		canceled: make(chan struct{}),
	}
	select {
	case bc.earlyMiningCh <- r:
		return r
	default:
		return nil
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
