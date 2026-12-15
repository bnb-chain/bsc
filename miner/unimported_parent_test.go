package miner

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestUnimportedParentStateIsIsolatedAcrossBuilds(t *testing.T) {
	w, _, ancestor, parentHeader, _ := laneMinerChain(t, false)
	account := common.Address{0xaa}
	blockBAL := bal.NewConstructionBlockAccessList()
	blockBAL.BalanceChange(1, account, uint256.NewInt(7))
	list := blockBAL.ToEncodingObj()
	hash := list.Hash()
	parentHeader.BlockAccessListHash = &hash
	parent := types.NewBlockWithHeader(parentHeader).WithAccessList(list)

	ctx, err := w.unimportedParent(core.BlockImportStartedEvent{Block: parent, Ancestor: ancestor})
	require.NoError(t, err)
	require.Nil(t, w.chain.GetBlock(parent.Hash(), parent.NumberU64()))
	require.Same(t, parent, ctx.chain.GetBlock(parent.Hash(), parent.NumberU64()))

	child := &types.Header{
		ParentHash: parent.Hash(),
		Number:     new(big.Int).Add(parent.Number(), common.Big1),
		Time:       parent.Time() + 1,
		GasLimit:   parent.GasLimit(),
		Difficulty: common.Big1,
		BaseFee:    common.Big0,
	}
	first, err := w.makeEnv(ctx, child, common.Address{}, nil, false)
	require.NoError(t, err)
	defer first.discard()
	require.Equal(t, uint64(7), first.state.GetBalance(account).Uint64())
	first.state.SetBalance(account, uint256.NewInt(9), tracing.BalanceChangeUnspecified)
	require.Equal(t, ancestor.Hash(), first.evm.Context.GetHash(ancestor.Number.Uint64()))

	second, err := w.makeEnv(ctx, child, common.Address{}, nil, false)
	require.NoError(t, err)
	defer second.discard()
	require.Equal(t, uint64(7), second.state.GetBalance(account).Uint64())
	require.Equal(t, uint64(7), ctx.candidateState.GetBalance(account).Uint64())
}

func TestSealCandidateAfterParentImport(t *testing.T) {
	importFailure := errors.New("parent verification failed")
	for _, tc := range []struct {
		name        string
		parentFirst bool
		wrongRoot   bool
		builderWins bool
		importErr   error
		interrupt   bool
		exit        bool
		wantErr     error
	}{
		{name: "parent finishes first", parentFirst: true},
		{name: "candidate finishes first"},
		{name: "candidate parent root mismatch", parentFirst: true, wrongRoot: true},
		{name: "builder wins", parentFirst: true, builderWins: true},
		{name: "parent import fails", importErr: importFailure, wantErr: importFailure},
		{name: "work is interrupted", interrupt: true, wantErr: errBlockInterruptedByNewHead},
		{name: "worker exits", exit: true, wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, config, ancestor, parentHeader, _ := laneMinerChain(t, false)
			t.Cleanup(w.wg.Wait)
			w.taskCh = make(chan *task, 2)
			w.exitCh = make(chan struct{})
			interrupt := make(chan int32, 1)
			result := make(chan error, 1)
			account := common.Address{0xaa}

			parentBAL := bal.NewConstructionBlockAccessList()
			parentBAL.BalanceChange(1, account, uint256.NewInt(7))
			parentList := parentBAL.ToEncodingObj()
			parentBALHash := parentList.Hash()
			parentHeader.BlockAccessListHash = &parentBALHash
			parentHeader.Difficulty = common.Big1
			parentState, err := w.chain.StateAtForkBoundary(ancestor, parentHeader)
			require.NoError(t, err)
			parentState.SetBalance(account, uint256.NewInt(7), tracing.BalanceChangeUnspecified)
			parentHeader.Root = parentState.IntermediateRoot(config.Rules(parentHeader.Number, false, parentHeader.Time))
			parent := types.NewBlockWithHeader(parentHeader).WithAccessList(parentList)

			ctx, err := w.unimportedParent(core.BlockImportStartedEvent{Block: parent, Ancestor: ancestor, Result: result})
			require.NoError(t, err)
			if tc.wrongRoot {
				ctx.candidateState.SetBalance(account, uint256.NewInt(8), tracing.BalanceChangeUnspecified)
			}
			finishImport := func() {
				if tc.importErr != nil {
					result <- tc.importErr
				} else {
					status, err := w.chain.WriteBlockAndSetHead(parent, nil, nil, parentState, nil)
					require.NoError(t, err)
					require.Equal(t, core.CanonStatTy, status)
				}
				close(result)
			}
			if tc.parentFirst {
				finishImport()
			}

			childBAL := bal.NewConstructionBlockAccessList()
			childBAL.BalanceChange(1, account, uint256.NewInt(11))
			childList := childBAL.ToEncodingObj()
			childBALHash := childList.Hash()
			childHeader := &types.Header{
				ParentHash:          parent.Hash(),
				Number:              new(big.Int).Add(parent.Number(), common.Big1),
				Time:                parent.Time() + 1,
				Difficulty:          common.Big1,
				BlockAccessListHash: &childBALHash,
			}
			work := &task{block: types.NewBlockWithHeader(childHeader).WithAccessList(childList), miningStartAt: time.Now()}
			done := make(chan error, 1)
			go func() {
				imported, err := w.awaitCandidateParent(ctx, interrupt)
				if err != nil {
					done <- err
					return
				}
				done <- w.completeCandidate(imported, ctx.candidateState, work)
			}()
			if !tc.parentFirst {
				select {
				case err := <-done:
					t.Fatalf("candidate finished before parent import result: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
				require.Empty(t, w.taskCh)
				switch {
				case tc.interrupt:
					interrupt <- commitInterruptNewHead
					close(interrupt)
				case tc.exit:
					close(w.exitCh)
				default:
					finishImport()
				}
			}
			select {
			case err := <-done:
				require.ErrorIs(t, err, tc.wantErr)
			case <-time.After(5 * time.Second):
				t.Fatal("candidate did not finish")
			}
			require.Empty(t, w.taskCh)
			if tc.wantErr != nil {
				require.Nil(t, work.state)
				return
			}

			// Before bid comparison the local task must already own the final
			// root and writable state, without having reached the sealing queue.
			expected, err := w.chain.StateAtForkBoundary(parentHeader, childHeader)
			require.NoError(t, err)
			expected.SetBalance(account, uint256.NewInt(11), tracing.BalanceChangeUnspecified)
			wantRoot := expected.IntermediateRoot(config.Rules(childHeader.Number, false, childHeader.Time))
			require.Equal(t, wantRoot, work.block.Root())
			require.NotNil(t, work.state)
			rebuilt := work.state
			if tc.builderWins {
				// No receiver consumes the check when the local task loses.
				w.wg.Wait()
				require.Len(t, work.parentCheck, 1)
				require.Empty(t, w.taskCh)
				return
			}
			if tc.wrongRoot {
				require.ErrorContains(t, w.submitCandidate(work, interrupt), "candidate parent state root")
				require.Empty(t, w.taskCh)
				return
			}
			require.NoError(t, w.submitCandidate(work, interrupt))
			require.Len(t, w.taskCh, 1)
			queued := <-w.taskCh
			require.Same(t, work, queued)
			require.Same(t, rebuilt, queued.state)
			require.Equal(t, wantRoot, queued.block.Root())
			require.Same(t, childList, queued.block.AccessList())
			require.Equal(t, uint64(11), queued.state.GetBalance(account).Uint64())
			// The same completed task must not reach the sealing queue again.
			require.NoError(t, w.submitCandidate(work, interrupt))
			require.Empty(t, w.taskCh)

			status, err := w.chain.WriteBlockAndSetHead(queued.block, queued.receipts, nil, queued.state, nil)
			require.NoError(t, err)
			require.Equal(t, core.CanonStatTy, status)
			stored, err := w.chain.StateAt(wantRoot, childHeader.Number, childHeader.Time)
			require.NoError(t, err)
			require.Equal(t, uint64(11), stored.GetBalance(account).Uint64())
		})
	}
}
