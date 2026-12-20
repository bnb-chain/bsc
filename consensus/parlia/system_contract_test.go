package parlia

import (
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

type queryBackend struct {
	ethapi.Backend
	engine   *Parlia
	header   *types.Header
	imported *state.StateDB
	lookups  int
}

func (b *queryBackend) ChainConfig() *params.ChainConfig { return b.engine.chainConfig }
func (b *queryBackend) Engine() consensus.Engine         { return b.engine }
func (b *queryBackend) RPCGasCap() uint64                { return 10_000_000 }
func (b *queryBackend) RPCEVMTimeout() time.Duration     { return time.Second }

func (b *queryBackend) StateAndHeaderByNumberOrHash(_ context.Context, block rpc.BlockNumberOrHash) (*state.StateDB, *types.Header, error) {
	b.lookups++
	if hash, ok := block.Hash(); !ok || hash != b.header.Hash() || b.imported == nil {
		return nil, nil, errors.New("unknown parent")
	}
	return b.imported.Copy(), b.header, nil
}

func (b *queryBackend) GetEVM(_ context.Context, db *state.StateDB, _ *types.Header, cfg *vm.Config, block *vm.BlockContext) *vm.EVM {
	return vm.NewEVM(*block, db, b.ChainConfig(), *cfg)
}

func TestSystemContractQueriesOnParentPostState(t *testing.T) {
	parent := &types.Header{Number: big.NewInt(7), Time: 100, Difficulty: big.NewInt(2), BaseFee: common.Big0, GasLimit: 30_000_000}
	backend := &queryBackend{header: parent}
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
		read(queryParent{header: parent, postState: candidate})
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
}
