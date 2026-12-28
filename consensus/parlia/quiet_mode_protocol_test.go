package parlia

import (
	"context"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/systemcontracts/lorentz"
	"github.com/ethereum/go-ethereum/core/systemcontracts/pascal"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/internal/ethapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
)

func TestQuietModePtolemyBoundary(t *testing.T) {
	fork := uint64(100)
	cfg := *params.ParliaTestChainConfig
	cfg.PtolemyTime = &fork
	engine := New(&cfg, nil, nil, common.Hash{})
	defer engine.Close()
	controller := systemcontracts.QuietModeControllerAddr
	statedb, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	// Before Ptolemy, even a prefilled expiry slot must not affect production.
	statedb.SetState(controller, systemcontracts.QuietModeExpirySlot, common.BigToHash(big.NewInt(101)))
	for _, now := range []uint64{fork - 1, fork, fork + 1} {
		header := &types.Header{Number: big.NewInt(42), Time: now, Coinbase: testAddr}
		quiet, _, err := engine.QuietModeBlock(nil, header, statedb, nil)
		require.NoError(t, err)
		require.Equal(t, now == fork, quiet)
		for _, selector := range [][4]byte{systemcontracts.QuietModeActivateID, systemcontracts.QuietModeRenewID} {
			tx := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{
				To: &controller, Gas: quietModeTxGas, Data: selector[:],
			})
			system, err := engine.IsSystemTransaction(tx, header)
			require.NoError(t, err)
			require.Equal(t, now >= fork, system)
		}
	}

	// A matching selector alone cannot make an ordinary transaction privileged.
	header := &types.Header{Number: big.NewInt(42), Time: fork, Coinbase: testAddr}
	data := systemcontracts.QuietModeActivateID[:]
	sign := func(tx types.TxData) *types.Transaction { return types.MustSignNewTx(testKey, engine.signer, tx) }
	valid := &types.LegacyTx{To: &controller, Gas: quietModeTxGas, Data: data}
	other, err := crypto.GenerateKey()
	require.NoError(t, err)
	for name, tx := range map[string]*types.Transaction{
		"lower gas":    sign(&types.LegacyTx{To: &controller, Gas: quietModeTxGas - 1, Data: data}),
		"higher gas":   sign(&types.LegacyTx{To: &controller, Gas: quietModeTxGas + 1, Data: data}),
		"typed":        sign(&types.DynamicFeeTx{ChainID: cfg.ChainID, To: &controller, Gas: quietModeTxGas, Data: data}),
		"unprotected":  types.MustSignNewTx(testKey, types.HomesteadSigner{}, valid),
		"value":        sign(&types.LegacyTx{To: &controller, Gas: quietModeTxGas, Data: data, Value: common.Big1}),
		"gas price":    sign(&types.LegacyTx{To: &controller, Gas: quietModeTxGas, Data: data, GasPrice: common.Big1}),
		"other sender": types.MustSignNewTx(other, engine.signer, valid),
	} {
		system, err := engine.IsSystemTransaction(tx, header)
		require.NoError(t, err, name)
		require.False(t, system, name)
	}
}

// With three validators and a one-block turn, the new validator set announced
// at the epoch checkpoint takes effect after its first child is signed.
func TestQuietModeValidatorRotation(t *testing.T) {
	cfg := *params.ParliaTestChainConfig
	cfg.PtolemyTime, cfg.BohrTime = new(uint64), new(uint64)
	p := New(&cfg, nil, nil, common.Hash{})
	defer p.Close()
	old := []common.Address{testAddr, common.HexToAddress("0x6002"), common.HexToAddress("0x6003")}
	roster := []common.Address{old[2], common.HexToAddress("0x6004"), testAddr}
	extra := append(make([]byte, extraVanity), byte(len(roster)))
	for _, addr := range roster {
		extra = append(extra, addr[:]...)
		extra = append(extra, make([]byte, types.BLSPublicKeyLength)...)
	}
	extra = append(extra, defaultTurnLength)
	checkpoint := &types.Header{
		Number: new(big.Int).SetUint64(defaultEpochLength), Time: 100, Extra: append(extra, make([]byte, extraSeal)...),
	}
	p.recentSnaps.Add(checkpoint.Hash(), newSnapshot(cfg.Parlia, p.signatures, defaultEpochLength, checkpoint.Hash(), old, nil, nil))
	child := &types.Header{
		Number: new(big.Int).Add(checkpoint.Number, common.Big1), ParentHash: checkpoint.Hash(), Time: 101,
		Coinbase: testAddr, Difficulty: diffInTurn, Extra: make([]byte, extraVanity+extraSeal),
	}
	sig, err := crypto.Sign(types.SealHash(child, cfg.ChainID).Bytes(), testKey)
	require.NoError(t, err)
	copy(child.Extra[extraVanity:], sig)
	chain := &finalizedHeaderChain{
		cfg: &cfg, current: child, byHash: map[common.Hash]*types.Header{checkpoint.Hash(): checkpoint, child.Hash(): child},
	}
	s, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	controller := systemcontracts.QuietModeControllerAddr
	s.SetCode(controller, systemcontracts.QuietModeControllerCode(), tracing.CodeChangeSystemContractUpgrade)
	for _, addr := range old[:2] {
		s.SetState(controller, systemcontracts.QuietModeAuthorizationSlot(addr), common.Hash{31: 1})
	}
	eligible := func(parent *types.Header) bool {
		t.Helper()
		ok, err := p.quietModeRequestEligible(chain, parent.Time+1, parent, s, systemcontracts.QuietModeActivateID[:])
		require.NoError(t, err)
		return ok
	}
	require.True(t, eligible(checkpoint))
	require.False(t, eligible(child))
	s.SetState(controller, systemcontracts.QuietModeAuthorizationSlot(roster[1]), common.Hash{31: 1})
	require.True(t, eligible(child))
}

// The Breathe block reads the election result by eth_call at the parent.
type quietElectionBackend struct {
	ethapi.Backend
	p      *Parlia
	parent *types.Header
	state  *state.StateDB
}

func (b *quietElectionBackend) Engine() consensus.Engine         { return b.p }
func (b *quietElectionBackend) ChainConfig() *params.ChainConfig { return b.p.chainConfig }
func (b *quietElectionBackend) RPCEVMTimeout() time.Duration     { return 0 }
func (b *quietElectionBackend) RPCGasCap() uint64                { return 30_000_000 }

func (b *quietElectionBackend) StateAndHeaderByNumberOrHash(_ context.Context, id rpc.BlockNumberOrHash) (*state.StateDB, *types.Header, error) {
	if hash, ok := id.Hash(); !ok || hash != b.parent.Hash() {
		return nil, nil, consensus.ErrUnknownAncestor
	}
	return b.state.Copy(), b.parent, nil
}

func (b *quietElectionBackend) GetEVM(_ context.Context, s *state.StateDB, _ *types.Header, cfg *vm.Config, ctx *vm.BlockContext) *vm.EVM {
	return vm.NewEVM(*ctx, s, b.p.chainConfig, *cfg)
}

func TestQuietModeProtocolTransactions(t *testing.T) {
	cfg := *params.ParliaTestChainConfig
	cfg.PtolemyTime = new(uint64)
	p := New(&cfg, nil, nil, common.Hash{})
	defer p.Close()
	p.Authorize(testAddr, nil, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
		return types.SignTx(tx, p.signer, testKey)
	})
	// Arrange a finality reward block that also crosses midnight UTC.
	chain := &finalizedHeaderChain{cfg: &cfg, byHash: make(map[common.Hash]*types.Header)}
	var parentHash common.Hash
	header := func(i uint64) *types.Header {
		return &types.Header{
			Number: new(big.Int).SetUint64(i), ParentHash: parentHash, Coinbase: testAddr, Difficulty: diffInTurn,
			Time: params.BreatheBlockInterval - finalityRewardInterval + i, GasLimit: 30_000_000,
			BaseFee: common.Big0, ExcessBlobGas: new(uint64), BlobGasUsed: new(uint64),
		}
	}
	for i := uint64(0); i < finalityRewardInterval; i++ {
		h := header(i)
		if i == finalityRewardInterval-1 {
			attestation, err := rlp.EncodeToBytes(&types.VoteAttestation{
				VoteAddressSet: 1, Data: &types.VoteData{TargetHash: parentHash, TargetNumber: i - 1},
			})
			require.NoError(t, err)
			h.Extra = append(append(make([]byte, extraVanity), attestation...), make([]byte, extraSeal)...)
		}
		parentHash = h.Hash()
		chain.byHash[parentHash], chain.current = h, h
		snap := newSnapshot(cfg.Parlia, p.signatures, i, parentHash, []common.Address{testAddr}, nil, nil)
		snap.EpochLength = maxwellEpochLength
		p.recentSnaps.Add(parentHash, snap)
	}
	s, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	expiry := common.BigToHash(new(big.Int).SetUint64(params.BreatheBlockInterval + 60))
	s.SetCode(systemcontracts.QuietModeControllerAddr, systemcontracts.QuietModeControllerCode(), tracing.CodeChangeSystemContractUpgrade)
	s.SetState(systemcontracts.QuietModeControllerAddr, systemcontracts.QuietModeExpirySlot, expiry)
	// Stub StakeHub's two view functions with a one-validator election.
	votes := [][]byte{make([]byte, types.BLSPublicKeyLength)}
	election, err := p.stakeHubABI.Methods["getValidatorElectionInfo"].Outputs.Pack(
		[]common.Address{testAddr}, []*big.Int{big.NewInt(params.Ether)}, votes, common.Big1)
	require.NoError(t, err)
	maxElected := program.New().ReturnData(common.BigToHash(common.Big1).Bytes())
	stakeHub := program.New().Push(4).Op(vm.CALLDATASIZE, vm.GT)
	// Calls with arguments skip PUSH1, JUMPI and the maxElectedValidators() return.
	stakeHub.Push(stakeHub.Size() + 3 + maxElected.Size()).Op(vm.JUMPI).Append(maxElected.Bytes())
	stakeHub.Op(vm.JUMPDEST).ReturnData(election)
	s.SetCode(common.HexToAddress(systemcontracts.StakeHubContract), stakeHub.Bytes(), tracing.CodeChangeSystemContractUpgrade)
	for addr, code := range map[string]string{
		systemcontracts.ValidatorContract: lorentz.MainnetValidatorContract,
		systemcontracts.SlashContract:     pascal.MainnetSlashContract,
	} {
		a := common.HexToAddress(addr)
		s.SetCode(a, common.FromHex(strings.TrimSpace(code)), tracing.CodeChangeSystemContractUpgrade)
		// Start with an empty validator array and apply the election below.
		s.SetState(a, common.Hash{}, common.Hash{31: 1}) // System.alreadyInit
	}
	p.ethAPI = ethapi.NewBlockChainAPI(&quietElectionBackend{p: p, parent: chain.current, state: s})
	h := header(finalityRewardInterval)
	require.True(t, systemcontracts.InQuietSession(s, h.Time))
	block, receipts, err := p.FinalizeAndAssemble(chain, h, s.Copy(), &types.Body{}, nil, nil)
	require.NoError(t, err)
	var txs []*types.Transaction = block.Transactions()
	require.Len(t, txs, 2)
	require.Len(t, receipts, 2)
	reward, err := p.validatorSetABI.Pack("distributeFinalityReward", []common.Address{testAddr}, []*big.Int{common.Big1})
	require.NoError(t, err)
	require.Equal(t, reward, txs[0].Data())
	update, err := p.validatorSetABI.Pack("updateValidatorSetV2", []common.Address{testAddr}, []uint64{100_000_000}, votes)
	require.NoError(t, err)
	require.Equal(t, update, txs[1].Data())
	require.Len(t, receipts[1].Logs, 1)
	require.Equal(t, crypto.Keccak256Hash([]byte("validatorSetUpdated()")), receipts[1].Logs[0].Topics[0])
	// Dropping either scheduled call must invalidate the quiet block.
	for _, tx := range txs {
		incomplete := []*types.Transaction{tx}
		var partial []*types.Receipt
		var gas uint64
		require.Error(t, p.Finalize(chain, h, s.Copy(), &types.Body{}, &partial, &incomplete, &gas, nil))
	}
	var imported []*types.Receipt
	var gas uint64
	require.NoError(t, p.Finalize(chain, h, s, &types.Body{}, &imported, &txs, &gas, nil))
	require.Equal(t, block.GasUsed(), gas)
	require.Equal(t, block.Root(), s.IntermediateRoot(cfg.Rules(h.Number, false, h.Time)))
	require.Equal(t, expiry, s.GetState(systemcontracts.QuietModeControllerAddr, systemcontracts.QuietModeExpirySlot))
}
