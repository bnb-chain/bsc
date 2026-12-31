package parlia

import (
	"context"
	"errors"
	"math/big"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/internal/ethapi"
)

// ErrParentNotImported asks the miner to retry after the parent is imported.
var ErrParentNotImported = errors.New("block requires imported parent state")

var errCandidateViewInFinalize = errors.New("cannot use a candidate parent view for block import")

// Bound each query against unverified BAL state even when RPC limits are disabled.
const (
	candidateQueryTimeout  = 100 * time.Millisecond
	candidateQueryGasLimit = 20_000_000
)

func (p *Parlia) callCandidateSystemContract(parent queryParent, to common.Address, data hexutil.Bytes) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent.reader.ParentQueryContext(), candidateQueryTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	statedb, ok := parent.reader.CandidateParentState(parent.header.Hash())
	if !ok {
		return nil, ErrParentNotImported
	}
	gas := hexutil.Uint64(candidateQueryGasLimit)
	args := ethapi.TransactionArgs{Gas: &gas, To: &to, Data: &data}
	result, err := ethapi.CallWithState(ctx, p.ethAPI, args, parent.header, statedb)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return result, err
}

// The pre-Luban validator query only supports imported state.
func (parent queryParent) checkPreLubanQuery() error {
	if parent.reader != nil {
		return ErrParentNotImported
	}
	return nil
}

// Candidate results come from unverified state. Check them before indexing
// vote addresses or converting the election limit to a slice length.
func (parent queryParent) checkCandidateValidatorCounts(validators, votes int) error {
	if parent.reader != nil && validators != votes {
		return errors.New("mismatched validator and vote address counts")
	}
	return nil
}

func (parent queryParent) checkCandidateElectionLimit(limit *big.Int) error {
	if parent.reader != nil && limit.BitLen() >= strconv.IntSize {
		return errors.New("invalid maxElectedValidators in candidate parent state")
	}
	return nil
}

// FinalizeAndAssembleWithoutStateRoot assembles a child on an unimported parent view.
// The miner fills the child's root from its BAL after the parent is imported.
func (p *Parlia) FinalizeAndAssembleWithoutStateRoot(chain consensus.ChainHeaderReader, header *types.Header, state *state.StateDB,
	body *types.Body, receipts []*types.Receipt, tracer *tracing.Hooks, blockAccessLists ...*bal.ConstructionBlockAccessList) (*types.Block, []*types.Receipt, error) {
	if header == nil || header.Number == nil || header.Number.Sign() <= 0 {
		return nil, nil, errUnknownBlock
	}
	if !p.chainConfig.IsBALEnabled(header.Number, header.Time) {
		return nil, nil, errors.New("deferred state root requires BAL")
	}
	if _, ok := chain.(consensus.ParentStateReader); !ok {
		return nil, nil, ErrParentNotImported
	}
	if chain.GetHeader(header.ParentHash, header.Number.Uint64()-1) == nil {
		return nil, nil, consensus.ErrUnknownAncestor
	}
	return p.finalizeAndAssemble(chain, header, state, body, receipts, tracer, systemTxMining, true, blockAccessLists...)
}
