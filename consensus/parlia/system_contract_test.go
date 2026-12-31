package parlia

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/internal/ethapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
)

type testBuildView struct {
	consensus.ChainHeaderReader
	ctx       context.Context
	candidate *state.StateDB
}

func (v testBuildView) ParentQueryContext() context.Context { return v.ctx }

func (v testBuildView) CandidateParentState(common.Hash) (*state.StateDB, bool) {
	return v.candidate.Copy(), true
}

type queryBackend struct {
	ethapi.Backend
	engine   *Parlia
	header   *types.Header
	imported *state.StateDB
	lookups  int
	gasCap   uint64
	timeout  time.Duration
	onCall   func(context.Context)
}

func (b *queryBackend) ChainConfig() *params.ChainConfig { return b.engine.chainConfig }
func (b *queryBackend) Engine() consensus.Engine         { return b.engine }
func (b *queryBackend) RPCGasCap() uint64                { return b.gasCap }
func (b *queryBackend) RPCEVMTimeout() time.Duration     { return b.timeout }

func (b *queryBackend) StateAndHeaderByNumberOrHash(_ context.Context, block rpc.BlockNumberOrHash) (*state.StateDB, *types.Header, error) {
	b.lookups++
	if hash, ok := block.Hash(); !ok || hash != b.header.Hash() || b.imported == nil {
		return nil, nil, errors.New("unknown parent")
	}
	return b.imported.Copy(), b.header, nil
}

func (b *queryBackend) GetEVM(ctx context.Context, db *state.StateDB, _ *types.Header, cfg *vm.Config, block *vm.BlockContext) *vm.EVM {
	if b.onCall != nil {
		b.onCall(ctx)
	}
	return vm.NewEVM(*block, db, b.ChainConfig(), *cfg)
}

func TestSystemContractQueriesOnParentPostState(t *testing.T) {
	parent := &types.Header{Number: big.NewInt(7), Time: 100, Difficulty: big.NewInt(2), BaseFee: common.Big0, GasLimit: 30_000_000}
	parent.ExcessBlobGas, parent.BlobGasUsed = new(uint64), new(uint64)
	backend := &queryBackend{header: parent, gasCap: 10_000_000, timeout: time.Second}
	config := *params.ParliaTestChainConfig
	config.BohrTime, config.PtolemyTime = new(uint64), new(uint64)
	p := New(&config, nil, ethapi.NewBlockChainAPI(backend), common.Hash{})
	backend.engine = p

	// Run each read before the parent is available by hash, then repeat it
	// against the same code and storage on the ordinary imported-state path.
	check := func(contract string, code []byte, read func(queryParent)) {
		t.Helper()
		addr := common.HexToAddress(contract)
		slot, value := common.Hash{}, common.BigToHash(big.NewInt(1))
		candidate, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
		require.NoError(t, err)
		list := bal.NewConstructionBlockAccessList()
		list.CodeChange(addr, 1, code)
		list.StorageWrite(1, addr, slot, value)
		require.NoError(t, candidate.ApplyBlockAccessList(list.ToEncodingObj()))

		backend.imported, backend.lookups = nil, 0
		read(queryParent{header: parent, reader: testBuildView{ctx: t.Context(), candidate: candidate}})
		require.Zero(t, backend.lookups)
		require.Equal(t, value, candidate.GetState(addr, slot), "query wrote to the candidate")
		require.Zero(t, candidate.GetNonce(common.Address{}))
		require.Nil(t, candidate.Finalise(config.Rules(parent.Number, false, parent.Time)), "query leaked into BAL recording")

		backend.imported, err = state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
		require.NoError(t, err)
		backend.imported.SetCode(addr, code, tracing.CodeChangeUnspecified)
		backend.imported.SetState(addr, slot, value)
		read(queryParent{header: parent})
		require.Equal(t, 1, backend.lookups)
	}

	validator := common.Address{0x11}
	vote := types.BLSPublicKey{0x22}
	validators, err := p.validatorSetABI.Methods["getMiningValidators"].Outputs.Pack([]common.Address{validator}, [][]byte{vote[:]})
	require.NoError(t, err)
	check(systemcontracts.ValidatorContract, program.New().Sstore(0, 99).ReturnViaCodeCopy(validators).Bytes(), func(q queryParent) {
		addrs, votes, err := p.getCurrentValidators(q)
		require.NoError(t, err)
		require.Equal(t, []common.Address{validator}, addrs)
		require.Equal(t, &vote, votes[validator])
	})

	// An invalid candidate must not fall back to the imported state.
	invalid, err := p.validatorSetABI.Methods["getMiningValidators"].Outputs.Pack([]common.Address{validator}, [][]byte{})
	require.NoError(t, err)
	bad := backend.imported.Copy()
	bad.SetCode(common.HexToAddress(systemcontracts.ValidatorContract), program.New().ReturnViaCodeCopy(invalid).Bytes(), tracing.CodeChangeUnspecified)
	_, _, err = p.getCurrentValidators(queryParent{header: parent, reader: testBuildView{ctx: t.Context(), candidate: bad}})
	require.ErrorContains(t, err, "mismatched validator and vote address counts")

	power := big.NewInt(42)
	election, err := p.stakeHubABI.Methods["getValidatorElectionInfo"].Outputs.Pack([]common.Address{validator}, []*big.Int{power}, [][]byte{vote[:]}, common.Big1)
	require.NoError(t, err)
	check(systemcontracts.StakeHubContract, program.New().Sstore(0, 99).ReturnViaCodeCopy(election).Bytes(), func(q queryParent) {
		items, err := p.getValidatorElectionInfo(q)
		require.NoError(t, err)
		require.Equal(t, []ValidatorItem{{address: validator, votingPower: power, voteAddress: vote[:]}}, items)
	})

	// NUMBER + storage[0] checks both the parent header and its BAL-derived storage.
	code := program.New().Op(vm.NUMBER).Push(0).Op(vm.SLOAD, vm.ADD).Push(0).Op(vm.MSTORE).Sstore(0, 99).Return(0, 32).Bytes()
	check(systemcontracts.ValidatorContract, code, func(q queryParent) {
		length, err := p.getTurnLengthFromContract(q)
		require.NoError(t, err)
		require.Equal(t, big.NewInt(8), length)
	})
	check(systemcontracts.StakeHubContract, code, func(q queryParent) {
		maximum, err := p.getMaxElectedValidators(q)
		require.NoError(t, err)
		require.Equal(t, big.NewInt(8), maximum)
	})

	check(systemcontracts.StakeHubContract, program.New().Push(0).Push(0).Op(vm.REVERT).Bytes(), func(q queryParent) {
		_, err := p.getMaxElectedValidators(q)
		require.ErrorContains(t, err, vm.ErrExecutionReverted.Error())
	})

	// Only the speculative path rejects a limit that cannot fit in an int.
	oversized := new(big.Int).Lsh(big.NewInt(1), 63)
	check(systemcontracts.StakeHubContract, program.New().ReturnViaCodeCopy(oversized.FillBytes(make([]byte, 32))).Bytes(), func(q queryParent) {
		limit, err := p.getMaxElectedValidators(q)
		if q.reader != nil {
			require.ErrorContains(t, err, "invalid maxElectedValidators")
			return
		}
		require.NoError(t, err)
		require.Equal(t, oversized, limit)
	})

	t.Run("candidate query limits", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		candidate, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
		require.NoError(t, err)
		code := program.New().Op(vm.GAS).Push(0).Op(vm.MSTORE).Return(0, 32).Bytes()
		candidate.SetCode(common.HexToAddress(systemcontracts.StakeHubContract), code, tracing.CodeChangeUnspecified)
		q := queryParent{header: parent, reader: testBuildView{ctx: ctx, candidate: candidate}}
		backend.onCall = func(ctx context.Context) {
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			require.LessOrEqual(t, time.Until(deadline), candidateQueryTimeout)
		}
		// GAS reports the supplied gas less the same intrinsic and opcode costs.
		backend.gasCap, backend.timeout = 0, 0
		bounded, err := p.getMaxElectedValidators(q)
		require.NoError(t, err)
		backend.gasCap = 1_000_000
		tighter, err := p.getMaxElectedValidators(q)
		require.NoError(t, err)
		require.Equal(t, candidateQueryGasLimit-backend.gasCap, bounded.Uint64()-tighter.Uint64())

		backend.onCall = func(context.Context) { cancel() }
		_, err = p.getMaxElectedValidators(q)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func validatorParentState(t *testing.T, p *Parlia) (*state.StateDB, []byte) {
	t.Helper()
	list := bal.NewConstructionBlockAccessList()
	// Both contracts return a list for one selector and slot 0 for the scalar
	// query. Writes must persist only for the child's updateValidatorSetV2.
	addContract := func(addr string, selector, result []byte, value byte) {
		scalar := program.New().Push(0).Op(vm.SLOAD).Push(0).Op(vm.MSTORE).Sstore(0, 99).Return(0, 32)
		code := program.New().Push(0).Op(vm.CALLDATALOAD).Push(224).Op(vm.SHR).Push(selector).Op(vm.EQ)
		code.Push(code.Size() + 3 + scalar.Size()).Op(vm.JUMPI).Append(scalar.Bytes()) // PUSH1 + JUMPI
		code.Op(vm.JUMPDEST).Sstore(0, 99).ReturnViaCodeCopy(result)
		list.CodeChange(common.HexToAddress(addr), 1, code.Bytes())
		list.StorageWrite(1, common.HexToAddress(addr), common.Hash{}, common.Hash{31: value})
	}
	first, second := common.Address{1}, common.Address{2}
	key1, key2 := types.BLSPublicKey{1}, types.BLSPublicKey{2}
	mining := p.validatorSetABI.Methods["getMiningValidators"]
	validators, err := mining.Outputs.Pack([]common.Address{second, first}, [][]byte{key2[:], key1[:]})
	require.NoError(t, err)
	addContract(systemcontracts.ValidatorContract, mining.ID, validators, 3)
	election := p.stakeHubABI.Methods["getValidatorElectionInfo"]
	items, err := election.Outputs.Pack([]common.Address{first, second}, []*big.Int{big.NewInt(1e10), big.NewInt(2e10)}, [][]byte{key1[:], key2[:]}, big.NewInt(2))
	require.NoError(t, err)
	addContract(systemcontracts.StakeHubContract, election.ID, items, 1)

	candidate, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	require.NoError(t, candidate.ApplyBlockAccessList(list.ToEncodingObj()))
	// Count, sorted validator/key pairs and turn length from slot 0.
	return candidate, bytes.Join([][]byte{{2}, first[:], key1[:], second[:], key2[:], {3}}, nil)
}
