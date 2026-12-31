package parlia

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/stateless"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth/tracers"
	_ "github.com/ethereum/go-ethereum/eth/tracers/native"
	"github.com/ethereum/go-ethereum/internal/ethapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

const quietModeTestABI = `[
{"type":"function","name":"updateParam","inputs":[{"type":"string"},{"type":"bytes"}]},
{"type":"function","name":"invalidateApprovals","inputs":[]},
{"type":"function","name":"setAuthorization","inputs":[{"type":"bool"}]},
{"type":"function","name":"activate","inputs":[{"type":"uint256"},{"type":"uint256"}]},
{"type":"function","name":"renew","inputs":[{"type":"uint256"},{"type":"uint256"},{"type":"uint256"}]},
{"type":"function","name":"execTransaction","inputs":[{"type":"address"},{"type":"uint256"},{"type":"bytes"},{"type":"uint8"},{"type":"uint256"},{"type":"uint256"},{"type":"uint256"},{"type":"address"},{"type":"address"},{"type":"bytes"}]}
]`

func quietSafeCall(t *testing.T, contractABI abi.ABI, inner []byte) []byte {
	t.Helper()
	data, err := contractABI.Pack("execTransaction", systemcontracts.QuietModeControllerAddr, common.Big0, inner,
		uint8(0), big.NewInt(500_000), common.Big0, common.Big0, common.Address{}, common.Address{}, []byte{1})
	require.NoError(t, err)
	return data
}

func TestQuietModeCalldata(t *testing.T) {
	contractABI, err := abi.JSON(strings.NewReader(quietModeTestABI))
	require.NoError(t, err)
	wallet := common.HexToAddress("0x6000")
	valid := func(data []byte) bool {
		tx := types.MustSignNewTx(testKey, types.NewEIP155Signer(common.Big1), &types.LegacyTx{To: &wallet, Data: data})
		return systemcontracts.IsCouncilExecution(tx, wallet)
	}
	inner, err := contractABI.Pack("renew", common.Big1, common.Big1, common.Big1)
	require.NoError(t, err)
	data := quietSafeCall(t, contractABI, inner)
	require.True(t, valid(data))
	// The executor can choose the outer type independently of the Safe signature.
	for _, envelope := range []types.TxData{
		&types.AccessListTx{To: &wallet, Data: data},
		&types.BlobTx{To: wallet, Data: data},
		&types.SetCodeTx{To: wallet, Data: data},
	} {
		require.False(t, systemcontracts.IsCouncilExecution(types.NewTx(envelope), wallet))
	}
	for _, size := range []int{0, 3, 4, 4 + 10*32 - 1} {
		require.False(t, valid(data[:size]), "truncated to %d bytes", size)
	}
	// Change both ends of each checked word, including address and enum padding.
	for _, i := range []int{0, 1, 3, 6} {
		for _, offset := range []int{4 + 32*i, 4 + 32*i + 31} {
			bad := bytes.Clone(data)
			bad[offset] ^= 1
			require.False(t, valid(bad), "changed word %d at byte %d", i, offset)
		}
	}
	data[0] ^= 1
	require.False(t, valid(data))
}

type quietModeFailingReader struct {
	state.Reader
	account common.Address
	slot    *common.Hash
	err     error
}

func (r quietModeFailingReader) Account(addr common.Address) (*types.StateAccount, error) {
	if addr == r.account && r.slot == nil {
		return nil, r.err
	}
	return r.Reader.Account(addr)
}

func (r quietModeFailingReader) Storage(addr common.Address, slot common.Hash) (common.Hash, error) {
	if addr == r.account && r.slot != nil && slot == *r.slot {
		return common.Hash{}, r.err
	}
	return r.Reader.Storage(addr, slot)
}

func TestQuietModeParliaBlocks(t *testing.T) {
	t.Run("beforeAmsterdam", func(t *testing.T) { testQuietModeBlocks(t, false) })
	t.Run("Amsterdam", func(t *testing.T) { testQuietModeBlocks(t, true) })
}

func testQuietModeBlocks(t *testing.T, amsterdam bool) {
	config := *params.ParliaTestChainConfig
	config.Parlia = &params.ParliaConfig{}
	config.HaberTime, config.HaberFixTime, config.BohrTime, config.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.PragueTime, config.LorentzTime, config.MaxwellTime, config.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	config.OsakaTime, config.MendelTime, config.PasteurTime = new(uint64), new(uint64), new(uint64)
	config.PtolemyTime = new(uint64)
	if amsterdam {
		config.AmsterdamTime = new(uint64)
	}
	config.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	tdb := triedb.NewDatabase(db, nil)
	defer tdb.Close()
	statedb := state.NewDatabase(tdb, nil)
	controller := systemcontracts.QuietModeControllerAddr
	validatorSet := common.HexToAddress(systemcontracts.ValidatorContract)
	burnAddr := common.HexToAddress("0xdead")
	recipient := common.HexToAddress("0x7000")
	burnAmount := new(big.Int).Mul(big.NewInt(100_000), big.NewInt(params.Ether))
	reserve := new(big.Int).Mul(burnAmount, big.NewInt(2))
	// Forward execTransaction's bytes argument to the controller. Like a Safe
	// with nonzero safeTxGas, return false on an inner revert without reverting
	// the outer call. Consensus must check the controller event either way.
	wallet := common.HexToAddress("0x6000")
	nextWallet := common.HexToAddress("0x6001")
	govHub := common.HexToAddress(systemcontracts.GovHubContract)
	const innerLength = 4 + 10*32
	walletCode := program.New().
		Push(innerLength).Op(vm.CALLDATALOAD).Push(innerLength+32).Push(0).Op(vm.CALLDATACOPY).
		Push(0).Push(0).Push(innerLength).Op(vm.CALLDATALOAD).Push(0).Push(0).
		Push(controller).Op(vm.GAS, vm.CALL).Push(0).Op(vm.MSTORE).Return(0, 32).Bytes()
	gspec := &core.Genesis{Config: &config, Timestamp: 5, GasLimit: 30_000_000, Alloc: types.GenesisAlloc{
		wallet:                       {Code: walletCode, Nonce: 1},
		nextWallet:                   {Code: walletCode, Nonce: 1},
		govHub:                       {Code: walletCode, Nonce: 1}, // Reuse the forwarder for council rotation.
		controller:                   {Code: systemcontracts.QuietModeControllerCode(), Balance: reserve, Nonce: 1},
		validatorSet:                 {Code: []byte{byte(vm.STOP)}, Nonce: 1},
		params.HistoryStorageAddress: {Code: params.HistoryStorageCode, Nonce: 1},
		consensus.SystemAddress:      {Balance: common.Big1},
		testAddr:                     {Balance: big.NewInt(params.Ether)},
	}}
	genesis := gspec.MustCommit(db, tdb)
	engine := New(&config, db, nil, genesis.Hash())
	defer engine.Close()
	chain, err := core.NewBlockChain(db, gspec, engine, core.DefaultConfig())
	require.NoError(t, err)
	defer chain.Stop()
	// Import with an independent database and engine. The follower has no
	// local signing key or access to the producer's state.
	peerDB := rawdb.NewMemoryDatabase()
	defer peerDB.Close()
	peerTrie := triedb.NewDatabase(peerDB, nil)
	defer peerTrie.Close()
	peerState := state.NewDatabase(peerTrie, nil)
	require.Equal(t, genesis.Hash(), gspec.MustCommit(peerDB, peerTrie).Hash())
	follower := New(&config, peerDB, nil, genesis.Hash())
	defer follower.Close()
	peer, err := core.NewBlockChain(peerDB, gspec, follower, core.DefaultConfig())
	require.NoError(t, err)
	defer peer.Stop()
	engine.Authorize(testAddr, nil, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
		return types.SignTx(tx, engine.signer, testKey)
	})
	validators := []common.Address{testAddr, common.HexToAddress("0x6002"), common.HexToAddress("0x6003")}
	parent := genesis.Header()
	parent.Number, parent.Time = big.NewInt(1), 6
	parent.Coinbase, parent.Difficulty = testAddr, diffInTurn
	open := func(header *types.Header) *state.StateDB {
		t.Helper()
		state, err := state.New(header.Root, statedb)
		require.NoError(t, err)
		return state
	}
	cacheHeader := func(header *types.Header, roster []common.Address) {
		rawdb.WriteHeader(db, header)
		rawdb.WriteHeader(peerDB, header)
		for _, p := range []*Parlia{engine, follower} {
			p.recentSnaps.Add(header.Hash(), newSnapshot(config.Parlia, p.signatures, header.Number.Uint64(), header.Hash(), roster, nil, nil))
		}
	}
	contractABI, err := abi.JSON(strings.NewReader(quietModeTestABI))
	require.NoError(t, err)
	pack := func(method string, args ...any) []byte {
		t.Helper()
		data, err := contractABI.Pack(method, args...)
		require.NoError(t, err)
		return data
	}
	exec := func(s *state.StateDB, h *types.Header, from common.Address, data []byte) ([]byte, error) {
		ret, _, err := runtime.Call(controller, data, &runtime.Config{ChainConfig: &config, State: s, Origin: from, BlockNumber: h.Number, Time: h.Time, GasLimit: 10_000_000})
		s.Finalise(config.Rules(h.Number, false, h.Time))
		return ret, err
	}
	call := func(s *state.StateDB, h *types.Header, from common.Address, method string, args ...any) {
		t.Helper()
		ret, err := exec(s, h, from, pack(method, args...))
		require.NoErrorf(t, err, "%s returned %x", method, ret)
	}
	initialize := func(s *state.StateDB) common.Hash {
		t.Helper()
		call(s, parent, govHub, "updateParam", "quietModeCouncil", common.LeftPadBytes(wallet.Bytes(), 32))
		for _, validator := range validators[:2] {
			call(s, parent, validator, "setAuthorization", true)
		}
		root, err := s.Commit(config.Rules(parent.Number, false, parent.Time), parent.Number.Uint64())
		require.NoError(t, err)
		return root
	}
	peerSetup, err := state.New(parent.Root, peerState)
	require.NoError(t, err)
	peerRoot := initialize(peerSetup)
	root := initialize(open(parent))
	require.Equal(t, root, peerRoot)
	parent.Root = root
	cacheHeader(parent, validators)
	request := func(session, previousExpiry uint64) []byte {
		t.Helper()
		id := new(big.Int).SetUint64(session)
		if previousExpiry != 0 {
			return quietSafeCall(t, contractABI, pack("renew", common.Big1, id, new(big.Int).SetUint64(previousExpiry)))
		}
		return quietSafeCall(t, contractABI, pack("activate", common.Big1, id))
	}
	// testAddr sends every ordinary transaction and, as coinbase, every
	// system payout. Its parent-state nonce already accounts for payouts.
	const txGas = 1_000_000
	nonce := func(h *types.Header) uint64 { return open(h).GetNonce(testAddr) }
	sign := func(n uint64, to common.Address, data []byte) *types.Transaction {
		return types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{Nonce: n, To: &to, Gas: txGas, GasPrice: common.Big1, Data: data})
	}
	candidate := func(h *types.Header, timestamp uint64) *types.Header {
		slot := h.Number.Uint64() + 1
		header := &types.Header{Number: new(big.Int).Add(h.Number, common.Big1), ParentHash: h.Hash(), Time: timestamp,
			Difficulty: diffInTurn, Coinbase: testAddr, GasLimit: 30_000_000, BaseFee: common.Big0,
			ExcessBlobGas: new(uint64), BlobGasUsed: new(uint64), ParentBeaconRoot: new(common.Hash), RequestsHash: &types.EmptyRequestsHash, SlotNumber: &slot}
		if !amsterdam {
			header.SlotNumber = nil
		}
		return header
	}
	// build applies ordinary transactions without any quiet mode validation.
	// Unfinalized blocks are intentionally invalid and only used for rejection.
	build := func(h *types.Header, timestamp uint64, finalize bool, txs ...*types.Transaction) *types.Block {
		t.Helper()
		header := candidate(h, timestamp)
		s := open(h)
		evm := vm.NewEVM(core.NewEVMBlockContext(header, chain, nil), s, &config, vm.Config{})
		defer evm.Release()
		accessList := core.PreExecution(t.Context(), header.ParentBeaconRoot, h, &config, evm, header.Number, header.Time)
		pool := core.NewGasPool(header.GasLimit)
		var receipts []*types.Receipt
		for i, tx := range txs {
			s.SetTxContext(tx.Hash(), i, uint32(i+1))
			receipt, transactionBAL, err := core.ApplyTransaction(t.Context(), evm, pool, s, header, tx)
			require.NoError(t, err)
			accessList.Merge(transactionBAL)
			receipts = append(receipts, receipt)
		}
		header.GasUsed = pool.Used()
		body := &types.Body{Transactions: txs, Withdrawals: make([]*types.Withdrawal, 0)}
		if !finalize {
			block := types.NewBlock(header, body, receipts, trie.NewStackTrie(nil))
			if amsterdam {
				block = block.WithAccessList(accessList.ToEncodingObj())
			}
			return block
		}
		block, _, err := engine.FinalizeAndAssemble(chain, header, s, body, receipts, nil, accessList)
		require.NoError(t, err)
		return block
	}
	assemble := func(h *types.Header, timestamp uint64, txs ...*types.Transaction) *types.Block {
		t.Helper()
		return build(h, timestamp, true, txs...)
	}
	processor := peer.Processor()
	inQuiet := func(err error) { require.ErrorIs(t, err, core.ErrQuietModeOrdinaryTx) }
	inParent := func(err error) { require.ErrorIs(t, err, core.ErrQuietModeTransition) }
	reject := func(h *types.Header, timestamp uint64, check func(error), txs ...*types.Transaction) {
		t.Helper()
		block := build(h, timestamp, false, txs...)
		for _, serial := range []bool{true, false} {
			_, err := processor.Process(t.Context(), block, open(h), nil, nil, vm.Config{DisableParallelExecution: serial}, nil)
			check(err)
			require.False(t, core.IsStateUnavailable(err))
		}
	}
	importBlock := func(h *types.Header, block *types.Block) (*types.Header, *core.ProcessResult) {
		t.Helper()
		var result *core.ProcessResult
		header := block.Header()
		for _, serial := range []bool{true, false} {
			node, database := chain, statedb
			if !serial {
				node, database = peer, peerState
			}
			s, err := state.New(h.Root, database)
			require.NoError(t, err)
			result, err = node.Processor().Process(t.Context(), block, s, nil, nil, vm.Config{DisableParallelExecution: serial}, nil)
			require.NoErrorf(t, err, "block %d replay, serial=%v", block.NumberU64(), serial)
			err = node.Validator().ValidateState(block, s, result, false)
			require.NoErrorf(t, err, "block %d validation, serial=%v", block.NumberU64(), serial)
			root, err := s.Commit(config.Rules(header.Number, false, header.Time), header.Number.Uint64())
			require.NoError(t, err)
			require.Equal(t, header.Root, root)
		}
		require.Equal(t, nonce(h)+uint64(len(block.Transactions())), nonce(header), "ordinary and payout nonces")
		cacheHeader(header, validators)
		return header, result
	}
	expirySlot := func(h *types.Header) common.Hash {
		return open(h).GetState(controller, systemcontracts.QuietModeExpirySlot)
	}
	quiet := func(h *types.Header, timestamp uint64) bool { return timestamp < expirySlot(h).Big().Uint64() }

	const start, duration, window = 1000, 7200, 1800
	checkReadFailure := func(t *testing.T, h *types.Header, tx *types.Transaction, reader quietModeFailingReader, quiet bool) {
		t.Helper()
		block := build(h, start, false, tx)
		for _, serial := range []bool{true, false} {
			broken, err := state.NewWithReader(h.Root, statedb, reader)
			require.NoError(t, err)
			_, err = processor.Process(t.Context(), block, broken, nil, nil, vm.Config{DisableParallelExecution: serial}, nil)
			require.ErrorIs(t, err, reader.err)
			require.Equal(t, quiet, errors.Is(err, core.ErrQuietModeStateUnavailable))
		}
	}
	// An approval may predate the validator majority. Only the grants in the
	// parent state are decisive, not changes within the activation block.
	t.Run("standingAuthorization", func(t *testing.T) {
		setAuth := func(enabled bool) []byte { return pack("setAuthorization", enabled) }
		grant := func(h *types.Header, timestamp uint64, enabled bool) *types.Header {
			header, _ := importBlock(h, assemble(h, timestamp, sign(nonce(h), controller, setAuth(enabled))))
			return header
		}
		revoked := grant(parent, start-2, false)
		signed := request(1, 0)
		n := nonce(revoked)
		reject(revoked, start, inParent, sign(n, wallet, signed))
		reject(revoked, start, inParent, sign(n, controller, setAuth(true)), sign(n+1, wallet, signed))
		granted := grant(revoked, start-1, true)
		n = nonce(granted)
		header, result := importBlock(granted, assemble(granted, start, sign(n, controller, setAuth(false)), sign(n+1, wallet, signed)))
		require.Equal(t, types.ReceiptStatusSuccessful, result.Receipts[1].Status)
		require.Equal(t, common.Hash{}, open(header).GetState(controller, systemcontracts.QuietModeAuthorizationSlot(testAddr)))
		require.True(t, quiet(header, start+1))
	})
	activation := request(1, 0)
	bad := request(2, 0) // Wrong session. The wallet returns false.
	t.Run("councilRotation", func(t *testing.T) {
		change := quietSafeCall(t, contractABI, pack("updateParam", "quietModeCouncil", common.LeftPadBytes(nextWallet.Bytes(), 32)))
		activate := quietSafeCall(t, contractABI, pack("activate", big.NewInt(2), common.Big1))
		n := nonce(parent)
		// The first request triggers a positive majority check. A replacement
		// Safe still cannot activate until its address is in the parent state.
		reject(parent, start, inParent, sign(n, wallet, bad), sign(n+1, govHub, change), sign(n+2, nextWallet, activate))
		h, _ := importBlock(parent, assemble(parent, start, sign(n, govHub, change)))
		require.Equal(t, nextWallet, systemcontracts.QuietModeCouncil(open(h)))
		h, _ = importBlock(h, assemble(h, start+1, sign(nonce(h), nextWallet, activate)))
		require.True(t, quiet(h, start+2))
	})
	t.Run("delegatedSender", func(t *testing.T) {
		// A delegated sender can forward a valid Safe transaction. Even though
		// the controller successfully activates, this is not a top-level Safe call.
		s := open(parent)
		delegate := common.HexToAddress("0x7099")
		code := program.New().Mstore(activation, 0).Call(nil, wallet, 0, 0, len(activation), 0, 0).Bytes()
		s.SetCode(delegate, code, tracing.CodeChangeUnspecified)
		key, err := crypto.GenerateKey()
		require.NoError(t, err)
		sender := crypto.PubkeyToAddress(key.PublicKey)
		s.SetBalance(sender, uint256.NewInt(params.Ether), tracing.BalanceChangeUnspecified)
		s.SetCode(sender, types.AddressToDelegation(delegate), tracing.CodeChangeUnspecified)
		h := types.CopyHeader(parent)
		h.Root, err = s.Commit(config.Rules(h.Number, false, h.Time), h.Number.Uint64())
		require.NoError(t, err)
		cacheHeader(h, validators)
		tx := types.MustSignNewTx(key, engine.signer, &types.LegacyTx{To: &sender, Gas: txGas, GasPrice: common.Big1})
		reject(h, start, inParent, tx)

		// Reading sessionID in the nested controller call can fail even when
		// neither the Safe nor the controller is the top-level destination.
		reader := quietModeFailingReader{open(h).Reader(), controller, &systemcontracts.QuietModeSessionSlot, errors.New("missing session")}
		checkReadFailure(t, h, tx, reader, true)
	})
	t.Run("invalidateApprovals", func(t *testing.T) {
		s := open(parent)
		call(s, parent, wallet, "invalidateApprovals")
		_, err := exec(s, candidate(parent, start), wallet, pack("activate", common.Big1, common.Big1))
		require.Error(t, err)
		require.Equal(t, common.BigToHash(big.NewInt(2)), s.GetState(controller, systemcontracts.QuietModeApprovalEpochSlot))
		for _, v := range validators[:2] {
			require.Equal(t, common.BigToHash(common.Big1), s.GetState(controller, systemcontracts.QuietModeAuthorizationSlot(v)))
		}
		require.Equal(t, reserve, s.GetBalance(controller).ToBig())
	})
	// Exactly half of the validators is not a majority.
	cacheHeader(parent, append(slices.Clone(validators), common.HexToAddress("0x6004")))
	reject(parent, start, inParent, sign(nonce(parent), wallet, activation))
	cacheHeader(parent, validators)
	t.Run("failedActivation", func(t *testing.T) {
		header, result := importBlock(parent, assemble(parent, start, sign(nonce(parent), wallet, bad)))
		require.Equal(t, types.ReceiptStatusSuccessful, result.Receipts[0].Status)
		require.Empty(t, result.Receipts[0].Logs)
		require.Equal(t, common.Hash{}, expirySlot(header))
		require.Equal(t, reserve, open(header).GetBalance(controller).ToBig())
		importBlock(header, assemble(header, start+1, sign(nonce(header), recipient, nil)))
	})
	// The activation is not the first transaction, and an ordinary
	// transaction may follow it in the activation block.
	n := nonce(parent)
	activated := assemble(parent, start, sign(n, recipient, nil), sign(n+1, wallet, activation), sign(n+2, recipient, nil))
	// Even a successful activation is invalid if Safe would pay a refund.
	paid := bytes.Clone(activation)
	paid[4+6*32+31] = 1
	reject(parent, start, inParent, sign(n, wallet, bad), sign(n+1, wallet, paid))
	activationTx := activated.Transactions()[1]
	require.Equal(t, activation, activationTx.Data())
	isSystem, err := engine.IsSystemTransaction(activationTx, activated.Header())
	require.NoError(t, err)
	require.False(t, isSystem)
	t.Run("unrelatedReadFailure", func(t *testing.T) {
		// A missing sender account must not mask the intrinsic gas error.
		cause := errors.New("unavailable sender")
		reader := quietModeFailingReader{Reader: open(parent).Reader(), account: testAddr, err: cause}
		s, err := state.NewWithReader(parent.Root, statedb, reader)
		require.NoError(t, err)
		tx := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{To: &common.Address{}, Gas: 1})
		block := types.NewBlockWithHeader(candidate(parent, start)).WithBody(types.Body{Transactions: []*types.Transaction{tx}})
		if amsterdam {
			block = block.WithAccessList(bal.NewConstructionBlockAccessList().ToEncodingObj())
		}
		_, err = processor.Process(t.Context(), block, s, nil, nil, vm.Config{}, nil)
		require.ErrorIs(t, err, core.ErrIntrinsicGas)
		require.False(t, core.IsStateUnavailable(err))
		if amsterdam {
			// Parallel execution uses a separate state. Fail the assembly state too.
			require.NoError(t, s.Error())
			s.GetBalance(testAddr)
		}
		require.ErrorIs(t, s.Error(), cause)
		_, _, err = engine.FinalizeAndAssemble(chain, candidate(parent, start), s, &types.Body{}, nil, nil, bal.NewConstructionBlockAccessList())
		require.ErrorIs(t, err, cause)
		require.NotErrorIs(t, err, core.ErrQuietModeStateUnavailable)

		// A missing sender balance can make a valid Safe call look unaffordable.
		checkReadFailure(t, parent, sign(nonce(parent), wallet, activation), reader, true)
		// A failed recipient read during an unrelated transfer keeps its own error.
		reader.account = recipient
		checkReadFailure(t, parent, sign(nonce(parent), recipient, nil), reader, false)
	})
	t.Run("statelessActivation", func(t *testing.T) {
		for _, data := range [][]byte{bad, activation} {
			tx := sign(nonce(parent), wallet, data)
			block := assemble(parent, start, tx)
			witness, err := stateless.NewWitness(block.Header(), chain, false)
			require.NoError(t, err)
			s := open(parent)
			s.StartPrefetcher("quiet", witness)
			_, err = chain.Processor().Process(t.Context(), block, s, nil, nil, vm.Config{}, nil)
			require.NoError(t, err)
			require.Equal(t, block.Root(), s.IntermediateRoot(config.Rules(block.Number(), false, block.Time())))
			s.StopPrefetcher()

			// The stateless runner has no Parlia payouts or validator snapshot.
			// Replay just the request. Only a real activation needs a majority.
			request := build(parent, start, false, tx)
			header := request.Header()
			header.ReceiptHash = common.Hash{}
			_, receipts, err := core.ExecuteStateless(t.Context(), &config, vm.Config{DisableParallelExecution: true}, request.WithSeal(header), witness)
			if bytes.Equal(data, bad) {
				require.NoError(t, err)
				require.Equal(t, request.ReceiptHash(), receipts)
			} else {
				require.ErrorIs(t, err, core.ErrQuietModeTransition)
			}
		}
	})
	t.Run("incompleteWitness", func(t *testing.T) {
		// A witness containing just the root is missing the controller proof.
		require.NoError(t, tdb.Commit(parent.Root, false))
		witness := &stateless.Witness{Headers: []*types.Header{parent}, State: map[string]struct{}{string(rawdb.ReadLegacyTrieNode(db, parent.Root)): {}}}
		_, _, err := core.ExecuteStateless(t.Context(), &config, vm.Config{}, activated, witness)
		var missing *trie.MissingNodeError
		require.ErrorAs(t, err, &missing)
		require.NotEqual(t, parent.Root, missing.NodeHash)
		require.False(t, core.IsStateUnavailable(err))
	})
	t.Run("unavailableState", func(t *testing.T) {
		cause := errors.New("failed controller state read")
		for _, slot := range []common.Hash{{}, systemcontracts.QuietModeExpirySlot, systemcontracts.QuietModeAuthorizationSlot(testAddr)} {
			reader := quietModeFailingReader{open(parent).Reader(), controller, &slot, cause}
			for _, cfg := range []vm.Config{{}, {Tracer: &tracing.Hooks{}}} {
				s, err := state.NewWithReader(parent.Root, statedb, reader)
				require.NoError(t, err)
				_, err = processor.Process(t.Context(), activated, s, nil, nil, cfg, nil)
				require.ErrorIs(t, err, cause)
				require.ErrorIs(t, err, core.ErrQuietModeStateUnavailable)
				require.True(t, core.IsStateUnavailable(err))
			}
		}
	})
	beforeActivation := parent
	parent, result := importBlock(parent, activated)
	require.Equal(t, types.ReceiptStatusSuccessful, result.Receipts[1].Status)
	require.Equal(t, common.BigToHash(big.NewInt(start+duration)), expirySlot(parent))
	require.Equal(t, burnAmount, open(parent).GetBalance(burnAddr).ToBig())
	require.True(t, quiet(parent, start+1))
	t.Run("burnRPC", func(t *testing.T) {
		require.NoError(t, tdb.Commit(beforeActivation.Root, false))
		require.NoError(t, tdb.Commit(parent.Root, false))
		replay := open(beforeActivation)
		backend := &quietReplayBackend{
			chain: chain, parent: types.NewBlockWithHeader(beforeActivation), block: activated,
			state: replay, receipts: result.Receipts,
		}
		t.Run("activationTrace", func(t *testing.T) {
			name := "callTracer"
			traces, err := tracers.NewAPI(backend).TraceBlockByNumber(t.Context(), rpc.BlockNumber(activated.NumberU64()), &tracers.TraceConfig{Tracer: &name})
			require.NoError(t, err)
			require.Len(t, traces, len(result.Receipts))
			require.Equal(t, activationTx.Hash(), traces[1].TxHash)
			require.Empty(t, traces[1].Error)
			type callFrame struct {
				Type     string
				From, To common.Address
				GasUsed  hexutil.Uint64
				Value    *hexutil.Big
				Calls    []callFrame
			}
			var trace callFrame
			require.NoError(t, json.Unmarshal(traces[1].Result.(json.RawMessage), &trace))
			require.Equal(t, testAddr, trace.From)
			require.Equal(t, wallet, trace.To)
			require.Equal(t, result.Receipts[1].GasUsed, uint64(trace.GasUsed))
			require.Len(t, trace.Calls, 1)
			inner := trace.Calls[0]
			require.Equal(t, "CALL", inner.Type)
			require.Equal(t, wallet, inner.From)
			require.Equal(t, controller, inner.To)
			require.Len(t, inner.Calls, 1)
			burn := inner.Calls[0]
			require.Equal(t, controller, burn.From)
			require.Equal(t, burnAddr, burn.To)
			require.NotNil(t, burn.Value)
			require.Equal(t, burnAmount, burn.Value.ToInt())
			require.Equal(t, open(parent).GetNonce(testAddr), replay.GetNonce(testAddr))
			require.Equal(t, burnAmount, replay.GetBalance(burnAddr).ToBig())
		})
		api := ethapi.NewBlockChainAPI(backend)
		n := rpc.BlockNumber(activated.NumberU64())
		for _, scope := range [][]common.Address{{burnAddr}, {controller, burnAddr}, {wallet, controller, burnAddr}} {
			diff, err := api.GetDiffAccountsWithScope(t.Context(), n, scope)
			require.NoError(t, err)
			require.Len(t, diff.Transactions, 1)
			tx := diff.Transactions[0]
			require.Equal(t, activationTx.Hash(), tx.TxHash)
			require.Equal(t, burnAmount, tx.Accounts[burnAddr])
			if len(scope) >= 2 {
				require.Equal(t, new(big.Int).Neg(burnAmount), tx.Accounts[controller])
			}
		}
		dirty, err := api.GetDiffAccounts(t.Context(), n)
		require.NoError(t, err)
		require.Contains(t, dirty, burnAddr)
		require.Contains(t, dirty, controller)
	})
	// Quiet blocks admit no ordinary transaction except one successful renewal.
	n = nonce(parent)
	reject(parent, start+1, inQuiet, sign(n, recipient, nil))
	reject(parent, start+1, inQuiet, sign(n, wallet, request(2, 0)))
	expiry := uint64(start + duration)
	renewal := request(1, expiry)
	for name, tx := range map[string]*types.Transaction{
		"staleExpiry": sign(n, wallet, request(1, expiry-1)),
		"noRenewal":   sign(n, wallet, quietSafeCall(t, contractABI, pack("invalidateApprovals"))),
		"wrongWallet": sign(n, recipient, renewal),
		"value": types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{
			Nonce: n, To: &wallet, Value: common.Big1, Gas: txGas, GasPrice: common.Big1, Data: renewal,
		}),
		"unprotected": types.MustSignNewTx(testKey, types.HomesteadSigner{}, &types.LegacyTx{
			Nonce: n, To: &wallet, Gas: txGas, GasPrice: common.Big1, Data: renewal,
		}),
	} {
		t.Run(name, func(t *testing.T) { reject(parent, expiry-window, inQuiet, tx) })
	}
	reject(parent, expiry-window-1, inQuiet, sign(n, wallet, renewal))
	reject(parent, expiry-window, inQuiet, sign(n, wallet, renewal), sign(n+1, recipient, nil))
	reject(parent, expiry-window, inQuiet, sign(n, recipient, nil), sign(n+1, wallet, renewal))
	for i := 0; i < 3; i++ {
		// A roster change leaves only two of four grants. Renewals do not
		// recheck the validator threshold.
		var tx *types.Transaction
		if i == 0 {
			cacheHeader(parent, append(slices.Clone(validators), common.HexToAddress("0x6004")))
			tx = types.MustSignNewTx(testKey, engine.signer, &types.DynamicFeeTx{
				ChainID: config.ChainID, Nonce: nonce(parent), To: &wallet, Gas: txGas, GasTipCap: common.Big1, GasFeeCap: common.Big1, Data: request(1, expiry),
			})
		} else {
			tx = sign(nonce(parent), wallet, request(1, expiry))
		}
		parent, _ = importBlock(parent, assemble(parent, expiry-window, tx))
		expiry += duration
		require.Equal(t, common.BigToHash(new(big.Int).SetUint64(expiry)), expirySlot(parent))
	}
	require.Equal(t, uint64(start+4*duration), expiry)
	reject(parent, expiry-window, inQuiet, sign(nonce(parent), wallet, request(1, expiry)))
	require.Equal(t, burnAmount, open(parent).GetBalance(burnAddr).ToBig())
	reject(parent, expiry-1, inQuiet, sign(nonce(parent), recipient, nil))
	parent, _ = importBlock(parent, assemble(parent, expiry-1))
	// The controller would allow the next session at expiry. Parlia must
	// first admit a block in which ordinary transactions are eligible.
	next := request(2, 0)
	n = nonce(parent)
	reject(parent, expiry, inParent, sign(n, wallet, next))
	reject(parent, expiry, inParent, sign(n, recipient, nil), sign(n+1, wallet, next))
	// An obsolete activation returns false, leaving the session expired.
	parent, result = importBlock(parent, assemble(parent, expiry, sign(n, recipient, nil), sign(n+1, wallet, activation)))
	require.Equal(t, types.ReceiptStatusSuccessful, result.Receipts[1].Status)
	require.False(t, quiet(parent, expiry+1))
	parent, _ = importBlock(parent, assemble(parent, expiry+1, sign(nonce(parent), wallet, next)))
	require.Equal(t, common.BigToHash(new(big.Int).SetUint64(expiry+1+duration)), expirySlot(parent))
	require.Equal(t, reserve, open(parent).GetBalance(burnAddr).ToBig())
	require.Zero(t, open(parent).GetBalance(controller).Sign())
}

type quietRPCBackend interface {
	tracers.Backend
	ethapi.Backend
}

type quietReplayBackend struct {
	quietRPCBackend
	chain         *core.BlockChain
	parent, block *types.Block
	state         *state.StateDB
	receipts      types.Receipts
}

func (b *quietReplayBackend) Chain() *core.BlockChain          { return b.chain }
func (b *quietReplayBackend) Engine() consensus.Engine         { return b.chain.Engine() }
func (b *quietReplayBackend) ChainConfig() *params.ChainConfig { return b.chain.Config() }
func (b *quietReplayBackend) BlockByNumber(_ context.Context, number rpc.BlockNumber) (*types.Block, error) {
	if number == rpc.BlockNumber(b.parent.NumberU64()) {
		return b.parent, nil
	}
	return b.block, nil
}
func (b *quietReplayBackend) StateAtBlock(context.Context, *types.Block, *state.StateDB, bool, bool) (*state.StateDB, tracers.StateReleaseFunc, error) {
	return b.state, func() {}, nil
}

func (b *quietReplayBackend) BlockByHash(context.Context, common.Hash) (*types.Block, error) {
	return b.parent, nil
}
func (b *quietReplayBackend) GetReceipts(context.Context, common.Hash) (types.Receipts, error) {
	return b.receipts, nil
}
