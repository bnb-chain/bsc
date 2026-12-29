package miner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
)

// unimportedParentBuild is owned by newWorkLoop. Its zero value disables both select cases.
type unimportedParentBuild struct {
	work         *parentContext
	parent       *types.Header
	headSeen     bool
	submitted    <-chan bool
	importResult <-chan error
	outcome      chan error
	cancel       context.CancelFunc
}

// prepareUnimportedParentBuild leaves the current work running until a replacement is ready.
func (w *worker) prepareUnimportedParentBuild(engine *parlia.Parlia, ev core.BlockImportStartedEvent, activeParent *types.Header) unimportedParentBuild {
	log.Debug("Received parent import event", "atNs", time.Now().UnixNano(), "parent", ev.Block.Hash(), "parentNumber", ev.Block.NumberU64())
	if !w.isRunning() || w.syncing.Load() || ev.Block.ParentHash() != w.chain.CurrentBlock().Hash() ||
		!w.chainConfig.IsBALEnabled(ev.Block.Number(), ev.Block.Time()) ||
		(activeParent != nil && activeParent.Hash() == ev.Block.Hash()) {
		return unimportedParentBuild{}
	}
	// A locally executed block already has a state to write. A signed
	// BidBlock, on the other hand, still needs independent execution.
	header := ev.Block.Header()
	w.pendingMu.RLock()
	local := w.pendingTasks[engine.SealHash(header)]
	w.pendingMu.RUnlock()
	if local != nil && local.state != nil {
		return unimportedParentBuild{}
	}
	view := core.NewUnimportedParentView(w.chain, ev.Block)
	if next, err := engine.NextInTurnValidator(view, header); err != nil || next != w.etherbase() {
		return unimportedParentBuild{}
	}
	if recent, err := engine.SignRecently(view, header); err != nil || recent {
		return unimportedParentBuild{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	parent, err := w.unimportedParent(ctx, ev)
	if err != nil || w.chain.CurrentBlock().Hash() != header.ParentHash {
		cancel()
		return unimportedParentBuild{}
	}
	select {
	case <-ev.Result:
		cancel()
		return unimportedParentBuild{} // Import finished while preparing the overlay.
	default:
	}
	// Only the scheduler reads Core's result. Forward the single error to
	// commitWork so cancellation cannot consume an import failure.
	outcome := make(chan error, 1)
	parent.importResult = outcome
	return unimportedParentBuild{
		work:   parent,
		parent: parent.header, submitted: parent.submitted, cancel: cancel,
		importResult: ev.Result, outcome: outcome,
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
		chain:          core.NewUnimportedParentView(w.chain, block).WithParentState(ctx, statedb),
		candidateState: statedb,
		importResult:   ev.Result,
		submitted:      make(chan bool, 1), // A superseded build must not block reporting its result.
		openState: func() (*state.StateDB, error) {
			return statedb.Copy(), nil
		},
	}, nil
}

func (b *unimportedParentBuild) finishImport(err error) {
	b.importResult = nil
	if err != nil {
		b.cancel()
		b.outcome <- err
	}
	close(b.outcome)
}

func (b *unimportedParentBuild) reset() {
	if b.cancel != nil {
		b.cancel()
	}
	*b = unimportedParentBuild{}
}

// handlesHead preserves work on the expected parent, even if submission
// finished first. The separate head subscription can still deliver its ancestor.
func (b *unimportedParentBuild) handlesHead(head *types.Header, chain *core.BlockChain) bool {
	if b.parent == nil {
		return false
	}
	hash := head.Hash()
	if hash == b.parent.Hash() {
		b.headSeen = true
		return true
	}
	return (!b.headSeen && hash == b.parent.ParentHash) || hash != chain.CurrentBlock().Hash()
}

// finish returns the suppressed head for ordinary building on failure.
// If the head event hasn't arrived yet, it will trigger ordinary work itself.
func (b *unimportedParentBuild) finish(submitted bool) *types.Header {
	parent, seen := b.parent, b.headSeen
	b.reset()
	if submitted {
		b.parent, b.headSeen = parent, seen
	} else if seen {
		return parent
	}
	return nil
}

func (w *worker) assembleBlock(env *environment, body *types.Body) (*types.Block, []*types.Receipt, error) {
	header := types.CopyHeader(env.header)
	if !env.parent.isUnimported() {
		return core.AssembleBlock(w.engine, env.parent.chain, header, env.state, body, env.receipts, env.bal)
	}
	engine, ok := w.engine.(*parlia.Parlia)
	if !ok {
		return nil, nil, errors.New("building on an unimported parent requires Parlia")
	}
	return engine.FinalizeAndAssembleWithoutStateRoot(env.parent.chain, header, env.state, body, env.receipts, nil, env.bal)
}

// prepareCandidate reports whether bid comparison can proceed. A failed
// local assembly still allows builder bids once the parent is canonical.
func (w *worker) prepareCandidate(env *environment, start time.Time, interrupt <-chan int32) (*task, bool) {
	if !w.canBuildTask(env) {
		return nil, false
	}
	candidate, candidateErr := w.buildTask(env, start)
	waitStart := time.Now()
	imported, err := w.awaitImportAndCheck(env.parent, interrupt)
	log.Debug("Waited for parent import", "parent", env.header.ParentHash, "elapsed", common.PrettyDuration(time.Since(waitStart)), "err", err)
	if err != nil {
		return nil, false
	}
	if candidateErr == nil {
		candidateErr = w.completeCandidate(imported, env.parent, candidate)
	}
	if candidateErr != nil {
		log.Debug("Discarding local candidate", "parent", env.header.ParentHash, "err", candidateErr)
		return nil, true
	}
	return candidate, true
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
func (w *worker) completeCandidate(imported *types.Header, parent *parentContext, work *task) error {
	check := make(chan error, 1) // The worker may discard this candidate without waiting.
	w.wg.Go(func() { check <- w.verifyCandidateParent(imported, parent.candidateState) })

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
	parent.parentRootCheck = check
	return nil
}

// submitCandidate releases a completed local winner only once, after its
// parent state has been verified and the parent is still the canonical head.
func (w *worker) submitCandidate(parent *parentContext, work *task, interrupt <-chan int32) error {
	if parent.parentRootCheck == nil {
		return nil // The worker has already consumed this candidate.
	}
	select {
	case err := <-parent.parentRootCheck:
		parent.parentRootCheck = nil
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
	if err := w.queueTask(work, interrupt); err != nil {
		return err
	}
	log.Info("Commit candidate sealing work", "number", work.block.Number(), "parent", work.block.ParentHash(),
		"root", work.block.Root(), "elapsed", common.PrettyDuration(time.Since(work.miningStartAt)))
	return nil
}
