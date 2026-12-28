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
{"type":"function","name":"approvalDigest","inputs":[{"type":"uint256"},{"type":"uint256"},{"type":"uint8"},{"type":"uint256"},{"type":"uint256"},{"type":"uint256"}]},
{"type":"function","name":"activate","inputs":[{"type":"uint256"},{"type":"uint256"},{"type":"uint256"},{"type":"uint256"},{"type":"bytes"}]},
{"type":"function","name":"renew","inputs":[{"type":"uint256"},{"type":"uint256"},{"type":"uint256"},{"type":"uint256"},{"type":"uint256"},{"type":"bytes"}]}
]`

func TestValidateQuietModeRequest(t *testing.T) {
	contractABI, err := abi.JSON(strings.NewReader(quietModeTestABI))
	require.NoError(t, err)
	for _, method := range []string{"activate", "renew"} {
		t.Run(method, func(t *testing.T) {
			args := []any{common.Big1, common.Big1, common.Big1, common.Big1}
			if method == "renew" {
				args = append(args, common.Big1)
			}
			request := func(size int) []byte {
				t.Helper()
				data, err := contractABI.Pack(method, append(args, bytes.Repeat([]byte{0xff}, size))...)
				require.NoError(t, err)
				return data
			}
			for _, size := range []int{1, 31, 32, 33, 256, 4095, 4096} {
				require.NoError(t, ValidateQuietModeRequest(request(size)), "size %d", size)
			}
			require.Error(t, ValidateQuietModeRequest(request(0)))
			require.Error(t, ValidateQuietModeRequest(request(4097)))

			data := request(33)
			for i := range data {
				require.Error(t, ValidateQuietModeRequest(data[:i]), "truncated to %d bytes", i)
			}
			require.Error(t, ValidateQuietModeRequest(append(bytes.Clone(data), make([]byte, 32)...)))
			// Corrupt the selector, high and low bytes of both ABI words,
			// and both ends of the padding.
			offset := 4 + len(args)*32
			for _, i := range []int{0, offset, offset + 31, offset + 32, offset + 63, len(data) - 31, len(data) - 1} {
				bad := bytes.Clone(data)
				bad[i] ^= 1
				require.Error(t, ValidateQuietModeRequest(bad), "changed byte %d", i)
			}
		})
	}
}

type quietModeFailingReader struct {
	state.Reader
	account common.Address
	slot    common.Hash
	err     error
}

func (r quietModeFailingReader) Account(addr common.Address) (*types.StateAccount, error) {
	if addr == r.account && r.slot == (common.Hash{}) {
		return nil, r.err
	}
	return r.Reader.Account(addr)
}

func (r quietModeFailingReader) Storage(addr common.Address, slot common.Hash) (common.Hash, error) {
	if addr == r.account && slot == r.slot {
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
	burnAmount := new(big.Int).Mul(big.NewInt(100_000), big.NewInt(params.Ether))
	reserve := new(big.Int).Mul(burnAmount, big.NewInt(2))
	// This ERC-1271 stub accepts the 32-byte digest itself as the signature.
	// isValidSignature(bytes32,bytes) places the digest at byte 4, the length
	// at byte 68, and the signature at byte 100.
	wallet := common.HexToAddress("0x6000")
	walletCode := program.New().
		Push(4).Op(vm.CALLDATALOAD).Push(100).Op(vm.CALLDATALOAD, vm.EQ).
		Push(68).Op(vm.CALLDATALOAD).Push(32).Op(vm.EQ, vm.AND).
		Push(0x1626ba7e).Op(vm.MUL).Push(0).Op(vm.MSTORE).Return(28, 32).Bytes()
	gspec := &core.Genesis{Config: &config, Timestamp: 5, GasLimit: 30_000_000, Alloc: types.GenesisAlloc{
		wallet:                       {Code: walletCode, Nonce: 1},
		controller:                   {Code: systemcontracts.QuietModeControllerCode(), Balance: reserve, Nonce: 1},
		validatorSet:                 {Code: []byte{byte(vm.STOP)}, Nonce: 1},
		params.HistoryStorageAddress: {Code: params.HistoryStorageCode, Nonce: 1},
		consensus.SystemAddress:      {Balance: common.Big1},
	}}
	genesis := gspec.MustCommit(db, tdb)
	engine := New(&config, db, nil, genesis.Hash())
	defer engine.Close()
	chain, err := core.NewBlockChain(db, gspec, engine, core.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Stop()
	// Import with an independent database and engine. The follower has no
	// local signing key, request queue or access to the producer's state.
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
		if err != nil {
			t.Fatal(err)
		}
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
	if err != nil {
		t.Fatal(err)
	}
	pack := func(method string, args ...any) []byte {
		t.Helper()
		data, err := contractABI.Pack(method, args...)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	call := func(s *state.StateDB, h *types.Header, from common.Address, method string, args ...any) []byte {
		t.Helper()
		ret, _, err := runtime.Call(controller, pack(method, args...), &runtime.Config{ChainConfig: &config, State: s, Origin: from, BlockNumber: h.Number, Time: h.Time, GasLimit: 10_000_000})
		if err != nil {
			t.Fatalf("%s: %v (%x)", method, err, ret)
		}
		s.Finalise(config.Rules(h.Number, false, h.Time))
		return ret
	}
	initialize := func(s *state.StateDB) common.Hash {
		t.Helper()
		call(s, parent, common.HexToAddress(systemcontracts.GovHubContract), "updateParam", "quietModeCouncil", common.LeftPadBytes(wallet.Bytes(), 32))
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
	request := func(h *types.Header, session, previousExpiry, deadline uint64) []byte {
		t.Helper()
		operation := uint8(1)
		if previousExpiry != 0 {
			operation = 2
		}
		id := new(big.Int).SetUint64(session)
		previous := new(big.Int).SetUint64(previousExpiry)
		until := new(big.Int).SetUint64(deadline)
		after := new(big.Int).SetUint64(deadline - min(deadline, uint64(1800)))
		digest := call(open(h), h, common.Address{}, "approvalDigest", common.Big1, id, operation, previous, after, until)
		if operation == 2 {
			return pack("renew", common.Big1, id, previous, after, until, digest)
		}
		return pack("activate", common.Big1, id, after, until, digest)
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
	assemble := func(h *types.Header, timestamp uint64, request []byte, ordinary ...*types.Transaction) (*types.Block, error) {
		t.Helper()
		header := candidate(h, timestamp)
		s := open(h)
		evm := vm.NewEVM(core.NewEVMBlockContext(header, chain, nil), s, &config, vm.Config{})
		defer evm.Release()
		accessList := core.PreExecution(t.Context(), header.ParentBeaconRoot, h, &config, evm, header.Number, header.Time)
		pool := core.NewGasPool(header.GasLimit)
		var receipts []*types.Receipt
		for i, tx := range ordinary {
			s.SetTxContext(tx.Hash(), i, uint32(i+1))
			receipt, transactionBAL, err := core.ApplyTransaction(t.Context(), evm, pool, s, header, tx)
			if err != nil {
				t.Fatal(err)
			}
			accessList.Merge(transactionBAL)
			receipts = append(receipts, receipt)
		}
		header.GasUsed = pool.Used()
		body := &types.Body{Transactions: ordinary, Withdrawals: make([]*types.Withdrawal, 0)}
		block, _, err := engine.FinalizeAndAssembleQuietMode(chain, header, s, body, receipts, nil, request, accessList)
		return block, err
	}
	processor := core.NewStateProcessor(peer.HeaderChain())
	rejectOrdinary := func(h *types.Header, block *types.Block, tx *types.Transaction) {
		t.Helper()
		body := block.Body()
		body.Transactions = append([]*types.Transaction{tx}, body.Transactions...)
		invalid := block.WithBody(*body)
		for _, serial := range []bool{true, false} {
			s := open(h)
			nonce := s.GetNonce(testAddr)
			cfg := vm.Config{DisableParallelExecution: serial}
			if serial {
				cfg.Tracer = &tracing.Hooks{OnTxStart: func(*tracing.VMContext, *types.Transaction, common.Address) {
					t.Fatal("transaction executed before quiet block rejection")
				}}
			}
			_, err := processor.Process(t.Context(), invalid, s, nil, nil, cfg, nil)
			require.ErrorContains(t, err, "quiet mode")
			require.False(t, core.IsStateUnavailable(err))
			require.Equal(t, nonce, s.GetNonce(testAddr))
			require.Equal(t, open(h).GetBalance(burnAddr), s.GetBalance(burnAddr))
		}
	}
	importBlock := func(h *types.Header, block *types.Block) *types.Header {
		t.Helper()
		header := block.Header()
		for _, serial := range []bool{true, false} {
			node, database := chain, statedb
			if !serial {
				node, database = peer, peerState
			}
			s, err := state.New(h.Root, database)
			require.NoError(t, err)
			proc := core.NewStateProcessor(node.HeaderChain())
			result, err := proc.Process(t.Context(), block, s, nil, nil, vm.Config{DisableParallelExecution: serial}, nil)
			if err != nil {
				t.Fatalf("block %d replay, serial=%v: %v", block.NumberU64(), serial, err)
			}
			if err := core.NewBlockValidator(&config, node).ValidateState(block, s, result, false); err != nil {
				t.Fatalf("block %d validation, serial=%v: %v", block.NumberU64(), serial, err)
			}
			root, err := s.Commit(config.Rules(header.Number, false, header.Time), header.Number.Uint64())
			require.NoError(t, err)
			require.Equal(t, header.Root, root)
		}
		cacheHeader(header, validators)
		return header
	}

	const start, duration, window = 1000, 7200, 1800
	checkStatus := func(h *types.Header, timestamp uint64, data []byte, want QuietModeStatus) {
		t.Helper()
		header, s := candidate(h, timestamp), open(h)
		got, err := engine.QuietModeRequestStatus(chain, header, s, data)
		require.NoError(t, err)
		require.Equal(t, want, got)
		// The worker runs pre-execution before selection. RPC runs it on a copy.
		evm := vm.NewEVM(core.NewEVMBlockContext(header, chain, nil), s, &config, vm.Config{})
		core.PreExecution(t.Context(), header.ParentBeaconRoot, h, &config, evm, header.Number, header.Time)
		evm.Release()
		quiet, selected, err := engine.QuietModeBlock(chain, header, s, data)
		require.NoError(t, err)
		require.Equal(t, want == QuietPending || systemcontracts.InQuietSession(s, timestamp), quiet)
		if want == QuietPending {
			require.Equal(t, data, selected)
		} else {
			require.Empty(t, selected)
		}
	}
	// An approval may predate the validator majority. The effective roster
	// and standing grants at activation are decisive, including after reorgs.
	t.Run("standingAuthorization", func(t *testing.T) {
		grant := func(h *types.Header, timestamp uint64, enabled bool) *types.Header {
			tx := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{
				Nonce: open(h).GetNonce(testAddr), To: &controller, Gas: 150_000, Data: pack("setAuthorization", enabled),
			})
			block, err := assemble(h, timestamp, nil, tx)
			require.NoError(t, err)
			return importBlock(h, block)
		}
		revoked := grant(parent, start-3, false)
		signed := request(revoked, 1, 0, start+10)
		checkStatus(revoked, start, signed, QuietInsufficientAuthorization)
		_, err := assemble(revoked, start, signed)
		require.Error(t, err)
		granted := grant(revoked, start-2, true)
		checkStatus(granted, start, signed, QuietPending)
		activated, err := assemble(granted, start, signed)
		require.NoError(t, err)
		importBlock(granted, activated)
		checkStatus(grant(granted, start-1, false), start, signed, QuietInsufficientAuthorization)
	})
	activation := request(parent, 1, 0, start+10)
	t.Run("cancelQueuedApproval", func(t *testing.T) {
		// The Safe invalidates at the controller while ordinary transactions
		// are available. The producer must reconsider an already queued request.
		s := open(parent)
		header := candidate(parent, start)
		status, err := engine.QuietModeRequestStatus(chain, header, s, activation)
		require.NoError(t, err)
		require.Equal(t, QuietPending, status)
		call(s, parent, wallet, "invalidateApprovals")
		status, err = engine.QuietModeRequestStatus(chain, header, s, activation)
		require.NoError(t, err)
		require.Equal(t, QuietInvalidApproval, status)
		require.Equal(t, common.BigToHash(big.NewInt(2)), s.GetState(controller, systemcontracts.QuietModeAppointmentSlot))
		for _, v := range validators[:2] {
			require.Equal(t, common.BigToHash(common.Big1), s.GetState(controller, systemcontracts.QuietModeAuthorizationSlot(v)))
		}
		require.Equal(t, reserve, s.GetBalance(controller).ToBig())
	})
	checkStatus(parent, start, activation[:4], QuietInvalidRequest)
	checkStatus(parent, start, append(bytes.Clone(activation), 0), QuietInvalidRequest)
	checkStatus(parent, start+10, activation, QuietExpired)
	bad := bytes.Clone(activation)
	bad[len(bad)-1] ^= 1 // Corrupt the wallet approval.
	checkStatus(parent, start, bad, QuietInvalidApproval)
	_, err = assemble(parent, start, bad)
	require.ErrorContains(t, err, "quiet mode transition failed")
	short := open(parent)
	short.SetBalance(controller, uint256.NewInt(1), tracing.BalanceChangeUnspecified)
	got, err := engine.QuietModeRequestStatus(chain, candidate(parent, start), short, activation)
	require.NoError(t, err)
	require.Equal(t, QuietInsufficientReserve, got)
	got, err = engine.QuietModeRequestStatus(chain, candidate(parent, start), short, bad)
	require.NoError(t, err)
	require.Equal(t, QuietInvalidApproval, got)
	cacheHeader(parent, append(slices.Clone(validators), common.HexToAddress("0x6004")))
	checkStatus(parent, start, bad, QuietInvalidApproval)
	if _, err := assemble(parent, start, activation); err == nil {
		t.Fatal("activation succeeded with exactly half the validators authorized")
	}
	cacheHeader(parent, validators)
	checkStatus(parent, start, activation, QuietPending)
	activated, err := assemble(parent, start, activation)
	if err != nil {
		t.Fatal(err)
	}
	if txs := activated.Transactions(); len(txs) != 2 || !bytes.Equal(txs[0].Data(), activation) || *txs[1].To() != validatorSet {
		t.Fatalf("activation block system transactions: %v", txs)
	}
	t.Run("activationAfterPayout", func(t *testing.T) {
		// Use a valid payout and sign the next nonce so a nonce mismatch
		// cannot mask acceptance of a misplaced activation.
		payout, err := assemble(parent, start, nil)
		require.NoError(t, err)
		body := payout.Body()
		require.Len(t, body.Transactions, 1)
		body.Transactions = append(body.Transactions, types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{
			Nonce: body.Transactions[0].Nonce() + 1, To: &controller, Gas: quietModeTxGas, Data: activation,
		}))
		invalid := activated.WithBody(*body)
		for _, serial := range []bool{true, false} {
			_, err := processor.Process(t.Context(), invalid, open(parent), nil, nil, vm.Config{DisableParallelExecution: serial}, nil)
			require.ErrorContains(t, err, "length of systemTxs")
		}
	})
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
			// A failed BAL read must not poison the shared state. A direct read must.
			s, err = state.NewWithReader(parent.Root, statedb, reader)
			require.NoError(t, err)
			list := bal.NewConstructionBlockAccessList()
			list.BalanceChange(0, testAddr, uint256.NewInt(1))
			require.ErrorIs(t, s.ApplyBlockAccessList(list.ToEncodingObj()), cause)
			require.NoError(t, s.Error())
			s.GetBalance(testAddr)
		}
		// Assembly must stop on the original error before running the controller.
		require.ErrorIs(t, s.Error(), cause)
		_, _, err = engine.FinalizeAndAssemble(chain, candidate(parent, start), s, &types.Body{}, nil, nil, bal.NewConstructionBlockAccessList())
		require.ErrorIs(t, err, cause)
		require.NotErrorIs(t, err, core.ErrQuietModeStateUnavailable)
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
		// With no transactions the first controller read is the installation
		// itself, before finalization or any ordinary transaction checks.
		first := types.NewBlockWithHeader(candidate(genesis.Header(), 6))
		if amsterdam {
			first = first.WithAccessList(bal.NewConstructionBlockAccessList().ToEncodingObj())
		}
		for _, cfg := range []vm.Config{{}, {Tracer: &tracing.Hooks{}}} {
			reader := quietModeFailingReader{Reader: open(genesis.Header()).Reader(), account: controller, err: cause}
			s, err := state.NewWithReader(genesis.Root(), statedb, reader)
			require.NoError(t, err)
			_, err = processor.Process(t.Context(), first, s, nil, nil, cfg, nil)
			require.ErrorIs(t, err, cause)
			require.ErrorIs(t, err, core.ErrQuietModeStateUnavailable)
		}
		revoke := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{
			Nonce: open(parent).GetNonce(testAddr), To: &controller, Gas: 150_000, Data: pack("setAuthorization", false),
		})
		ordinary, err := assemble(parent, start, nil, revoke)
		require.NoError(t, err)
		for _, slot := range []common.Hash{systemcontracts.QuietModeExpirySlot, systemcontracts.QuietModeAuthorizationSlot(testAddr)} {
			reader := quietModeFailingReader{open(parent).Reader(), controller, slot, cause}
			faulty := func() *state.StateDB {
				s, err := state.NewWithReader(parent.Root, statedb, reader)
				require.NoError(t, err)
				return s
			}
			check := func(err error) {
				t.Helper()
				require.ErrorIs(t, err, cause)
				require.ErrorIs(t, err, core.ErrQuietModeStateUnavailable)
				require.True(t, core.IsStateUnavailable(err))
			}
			_, _, err := engine.QuietModeBlock(chain, activated.Header(), faulty(), activation)
			check(err)
			// Trace hooks and Amsterdam both wrap the underlying state.
			for _, cfg := range []vm.Config{{}, {Tracer: &tracing.Hooks{}}} {
				_, err := processor.Process(t.Context(), activated, faulty(), nil, nil, cfg, nil)
				check(err)
				// Also exercise an ordinary authorization change. The parallel
				// root worker reads the original slot while applying the BAL.
				s := faulty()
				_, err = processor.Process(t.Context(), ordinary, s, nil, nil, cfg, nil)
				check(err)
				if amsterdam && cfg.Tracer == nil && slot != systemcontracts.QuietModeExpirySlot {
					// The parallel transaction reads its own ephemeral state.
					require.NoError(t, s.Error())
				} else {
					require.ErrorIs(t, s.Error(), cause)
				}
			}
		}
		// A healthy read showing exactly half the grants must still reject
		// the block, even though the same approval was valid with three validators.
		cacheHeader(parent, append(slices.Clone(validators), common.HexToAddress("0x6004")))
		defer cacheHeader(parent, validators)
		_, err = processor.Process(t.Context(), activated, open(parent), nil, nil, vm.Config{}, nil)
		require.ErrorContains(t, err, "parent-state requirements")
		require.False(t, core.IsStateUnavailable(err))
	})
	ordinary := types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{To: &burnAddr, Gas: 21_000})
	_, err = assemble(parent, start, nil, activated.Transactions()[0])
	require.ErrorContains(t, err, "system transaction in ordinary")
	rejectOrdinary(parent, activated, ordinary)
	beforeActivation := parent
	parent = importBlock(parent, activated)
	checkStatus(parent, start+1, activation, QuietConsumed)
	checkStatus(beforeActivation, start+1, activation, QuietPending)
	t.Run("burnRPC", func(t *testing.T) {
		require.NoError(t, tdb.Commit(beforeActivation.Root, false))
		require.NoError(t, tdb.Commit(parent.Root, false))
		result, err := processor.Process(t.Context(), activated, open(beforeActivation), nil, nil, vm.Config{}, nil)
		require.NoError(t, err)
		t.Run("activationTrace", func(t *testing.T) {
			replay := open(beforeActivation)
			backend := &quietTraceBackend{chain: chain, parent: types.NewBlockWithHeader(beforeActivation), block: activated, state: replay}
			name := "callTracer"
			traces, err := tracers.NewAPI(backend).TraceBlockByNumber(t.Context(), rpc.BlockNumber(activated.NumberU64()), &tracers.TraceConfig{Tracer: &name})
			require.NoError(t, err)
			require.Len(t, traces, len(result.Receipts))
			require.Equal(t, activated.Transactions()[0].Hash(), traces[0].TxHash)
			require.Empty(t, traces[0].Error)
			var trace struct {
				From, To common.Address
				GasUsed  hexutil.Uint64
				Calls    []struct {
					From, To common.Address
					Value    *hexutil.Big
				}
			}
			require.NoError(t, json.Unmarshal(traces[0].Result.(json.RawMessage), &trace))
			require.Equal(t, params.SystemAddress, trace.From)
			require.Equal(t, controller, trace.To)
			require.Equal(t, result.Receipts[0].GasUsed, uint64(trace.GasUsed))
			require.NotEmpty(t, trace.Calls)
			burn := trace.Calls[len(trace.Calls)-1]
			require.Equal(t, controller, burn.From)
			require.Equal(t, burnAddr, burn.To)
			require.NotNil(t, burn.Value)
			require.Equal(t, burnAmount, burn.Value.ToInt())
			require.Equal(t, open(parent).GetNonce(testAddr), replay.GetNonce(testAddr))
			require.Equal(t, burnAmount, replay.GetBalance(burnAddr).ToBig())
		})
		api := ethapi.NewBlockChainAPI(&quietReplayBackend{
			chain: chain, parent: types.NewBlockWithHeader(beforeActivation), block: activated, receipts: result.Receipts,
		})
		n := rpc.BlockNumber(activated.NumberU64())
		for _, scope := range [][]common.Address{{burnAddr}, {controller, burnAddr}} {
			diff, err := api.GetDiffAccountsWithScope(t.Context(), n, scope)
			require.NoError(t, err)
			require.Len(t, diff.Transactions, 1)
			tx := diff.Transactions[0]
			require.Equal(t, activated.Transactions()[0].Hash(), tx.TxHash)
			require.Equal(t, burnAmount, tx.Accounts[burnAddr])
			if len(scope) == 2 {
				require.Equal(t, new(big.Int).Neg(burnAmount), tx.Accounts[controller])
			}
		}
		dirty, err := api.GetDiffAccounts(t.Context(), n)
		require.NoError(t, err)
		require.Contains(t, dirty, burnAddr)
		require.Contains(t, dirty, controller)
	})
	expiry := uint64(start + duration)
	checkStatus(parent, expiry-window-1, request(parent, 1, expiry, expiry-1), QuietWaitingForRenewal)
	checkStatus(parent, expiry-window-1, request(parent, 1, expiry, expiry), QuietNotYetValid)
	badRenewal := request(parent, 1, expiry, expiry)
	badRenewal[len(badRenewal)-1] ^= 1
	checkStatus(parent, expiry-window-1, badRenewal, QuietInvalidApproval)
	for i := 0; i < 3; i++ {
		// A roster change leaves only two of four grants. Both the producer
		// and the importing node must still accept a valid renewal.
		if i == 0 {
			cacheHeader(parent, append(slices.Clone(validators), common.HexToAddress("0x6004")))
		}
		renewal := request(parent, 1, expiry, expiry)
		checkStatus(parent, expiry-window, renewal, QuietPending)
		checkStatus(parent, expiry, renewal, QuietExpired)
		block, err := assemble(parent, expiry-window, renewal)
		require.NoError(t, err)
		parent = importBlock(parent, block)
		checkStatus(parent, expiry-window+1, renewal, QuietConsumed)
		expiry += duration
		if got := open(parent).GetState(controller, systemcontracts.QuietModeExpirySlot).Big().Uint64(); got != expiry {
			t.Fatalf("expiry %d, want %d", got, expiry)
		}
	}
	checkStatus(parent, expiry-window, request(parent, 1, expiry, expiry), QuietInvalidRequest)
	if _, err := assemble(parent, expiry-window, request(parent, 1, expiry, expiry)); err == nil {
		t.Fatal("fourth renewal was accepted")
	}
	if got := open(parent).GetBalance(burnAddr).ToBig(); got.Cmp(burnAmount) != 0 {
		t.Fatalf("amount burned %s, want %s", got, burnAmount)
	}
	ordinary = types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{To: &burnAddr, Gas: 21_000, Nonce: open(parent).GetNonce(testAddr)})
	lastQuiet, err := assemble(parent, expiry-1, nil)
	if err != nil {
		t.Fatal(err)
	}
	rejectOrdinary(parent, lastQuiet, ordinary)
	// The controller would allow the next session at expiry. Parlia must
	// first admit a block in which ordinary transactions are eligible.
	next := request(parent, 2, 0, expiry+10)
	checkStatus(parent, expiry, next, QuietInvalidRequest)
	_, err = assemble(parent, expiry, next)
	require.ErrorContains(t, err, "parent-state requirements")
	header := candidate(parent, expiry)
	systemTxs := []*types.Transaction{types.MustSignNewTx(testKey, engine.signer, &types.LegacyTx{
		Nonce: open(parent).GetNonce(testAddr), To: &controller, Gas: quietModeTxGas, Data: next,
	})}
	var receipts []*types.Receipt
	err = follower.Finalize(peer, header, open(parent), &types.Body{}, &receipts, &systemTxs, &header.GasUsed, nil)
	require.ErrorContains(t, err, "parent-state requirements")

	expired, err := assemble(parent, expiry, nil, ordinary)
	if err != nil {
		t.Fatal(err)
	}
	parent = importBlock(parent, expired)
	checkStatus(parent, expiry+1, next, QuietPending)
	restarted, err := assemble(parent, expiry+1, next)
	require.NoError(t, err)
	importBlock(parent, restarted)
}

type quietTraceBackend struct {
	tracers.Backend
	chain         *core.BlockChain
	parent, block *types.Block
	state         *state.StateDB
}

func (b *quietTraceBackend) Engine() consensus.Engine         { return b.chain.Engine() }
func (b *quietTraceBackend) ChainConfig() *params.ChainConfig { return b.chain.Config() }
func (b *quietTraceBackend) BlockByNumber(_ context.Context, number rpc.BlockNumber) (*types.Block, error) {
	if number == rpc.BlockNumber(b.parent.NumberU64()) {
		return b.parent, nil
	}
	return b.block, nil
}
func (b *quietTraceBackend) StateAtBlock(context.Context, *types.Block, *state.StateDB, bool, bool) (*state.StateDB, tracers.StateReleaseFunc, error) {
	return b.state, func() {}, nil
}

type quietReplayBackend struct {
	ethapi.Backend
	chain         *core.BlockChain
	parent, block *types.Block
	receipts      types.Receipts
}

func (b *quietReplayBackend) Engine() consensus.Engine         { return b.chain.Engine() }
func (b *quietReplayBackend) Chain() *core.BlockChain          { return b.chain }
func (b *quietReplayBackend) ChainConfig() *params.ChainConfig { return b.chain.Config() }
func (b *quietReplayBackend) BlockByHash(context.Context, common.Hash) (*types.Block, error) {
	return b.parent, nil
}
func (b *quietReplayBackend) BlockByNumber(context.Context, rpc.BlockNumber) (*types.Block, error) {
	return b.block, nil
}
func (b *quietReplayBackend) GetReceipts(context.Context, common.Hash) (types.Receipts, error) {
	return b.receipts, nil
}
