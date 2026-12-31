package miner

import (
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/legacypool"
	"github.com/ethereum/go-ethereum/core/types"
	buildertypes "github.com/ethereum/go-ethereum/core/types/builder"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

// Keep Parlia's proposed timestamps independent of the host clock.
const quietModeStart = 4_000_000_000
const quietModeExpiry = quietModeStart + 900

var (
	quietModeSafe     = common.HexToAddress("0x6000")
	quietModeFunds    = new(big.Int).Mul(big.NewInt(10), big.NewInt(params.Ether))
	quietModeGasPrice = big.NewInt(params.GWei)
)

func newQuietModeWorker(t *testing.T, amsterdam bool) *worker {
	t.Helper()
	config := *params.ParliaTestChainConfig
	config.HaberTime, config.HaberFixTime, config.BohrTime = new(uint64), new(uint64), new(uint64)
	config.PascalTime, config.PragueTime, config.LorentzTime = new(uint64), new(uint64), new(uint64)
	config.MaxwellTime, config.FermiTime, config.OsakaTime = new(uint64), new(uint64), new(uint64)
	config.MendelTime, config.PasteurTime, config.PtolemyTime = new(uint64), new(uint64), new(uint64)
	config.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	if amsterdam {
		config.AmsterdamTime = new(uint64)
	}
	// Model a Safe that increments its nonce and returns the inner call result
	// without reverting on failure. Forward the 100-byte renewal at offset 356
	// only if the proposer and block zero's EIP-2935 history entry are correct.
	code := program.New().
		Push(0).Op(vm.SLOAD).Push(1).Op(vm.ADD).Push(0).Op(vm.SSTORE).
		StaticCall(nil, params.HistoryStorageAddress, 0, 32, 0, 32).
		Push(0).Op(vm.MLOAD, vm.ISZERO, vm.ISZERO, vm.AND).
		Push(testBankAddress).Op(vm.COINBASE, vm.EQ, vm.AND).
		Push(100).Op(vm.MUL).Push(356).Push(0).Op(vm.CALLDATACOPY).
		Call(nil, systemcontracts.QuietModeControllerAddr, 0, 0, 100, 0, 0).
		Push(0).Op(vm.MSTORE).Return(0, 32).Bytes()
	// Genesis validator count, address, vote key, turn length and seal.
	extra := append(make([]byte, 32), 1)
	extra = append(extra, testBankAddress[:]...)
	extra = append(extra, make([]byte, len(types.BLSPublicKey{}))...)
	extra = append(extra, 1)
	extra = append(extra, make([]byte, crypto.SignatureLength)...)
	g := &core.Genesis{Config: &config, GasLimit: 55_000_000, Timestamp: quietModeStart, ExtraData: extra, Alloc: types.GenesisAlloc{
		quietModeSafe:                {Code: code, Nonce: 1},
		testUserAddress:              {Balance: quietModeFunds},
		testBankAddress:              {Balance: quietModeFunds},
		params.HistoryStorageAddress: {Code: params.HistoryStorageCode, Nonce: 1},
		systemcontracts.QuietModeControllerAddr: {Code: systemcontracts.QuietModeControllerCode(), Nonce: 1, Storage: map[common.Hash]common.Hash{
			{}: common.BytesToHash(quietModeSafe.Bytes()),
			systemcontracts.QuietModeApprovalEpochSlot: common.BigToHash(common.Big1),
			systemcontracts.QuietModeSessionSlot:       common.BigToHash(common.Big1),
			systemcontracts.QuietModeExpirySlot:        common.BigToHash(big.NewInt(quietModeExpiry)),
		}},
	}}
	db := rawdb.NewMemoryDatabase()
	t.Cleanup(func() { db.Close() })
	engine := parlia.New(&config, db, nil, g.ToBlock().Hash())
	t.Cleanup(func() { engine.Close() })
	engine.Authorize(testBankAddress, nil, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
		return types.SignTx(tx, types.LatestSigner(&config), testBankKey)
	})
	chain, err := core.NewBlockChain(db, g, engine, core.DefaultConfig())
	require.NoError(t, err)
	t.Cleanup(chain.Stop)
	return &worker{chain: chain, chainConfig: &config, engine: engine, config: testConfig, coinbase: testBankAddress}
}

func quietModeRenewal(t *testing.T, previousExpiry int64) []byte {
	t.Helper()
	pack := func(names []string, values ...any) []byte {
		t.Helper()
		var args abi.Arguments
		for _, name := range names {
			typ, err := abi.NewType(name, "", nil)
			require.NoError(t, err)
			args = append(args, abi.Argument{Type: typ})
		}
		data, err := args.Pack(values...)
		require.NoError(t, err)
		return data
	}
	selector := crypto.Keccak256([]byte("renew(uint256,uint256,uint256)"))[:4]
	renewal := append(selector, pack([]string{"uint256", "uint256", "uint256"}, common.Big1, common.Big1, big.NewInt(previousExpiry))...)
	args := pack([]string{"address", "uint256", "bytes", "uint8", "uint256", "uint256", "uint256", "address", "address", "bytes"},
		systemcontracts.QuietModeControllerAddr, common.Big0, renewal, uint8(0), big.NewInt(300_000), common.Big0, common.Big0, common.Address{}, common.Address{}, []byte{1})
	return append(systemcontracts.SafeExecID[:], args...)
}

// quietModeTx signs an ordinary, EIP-155 protected legacy transaction that
// pays for gas from the funded sender.
func quietModeTx(t *testing.T, w *worker, nonce uint64, to common.Address, value *big.Int, data []byte) *types.Transaction {
	t.Helper()
	tx := types.MustSignNewTx(testUserKey, types.NewEIP155Signer(w.chainConfig.ChainID), &types.LegacyTx{
		Nonce: nonce, To: &to, Value: value, Gas: 1_000_000, GasPrice: quietModeGasPrice, Data: data,
	})
	require.Equal(t, uint8(types.LegacyTxType), tx.Type())
	require.True(t, tx.Protected())
	return tx
}

func quietModeCommit(w *worker, env *environment, tx *types.Transaction) error {
	env.state.SetTxContext(tx.Hash(), env.tcount, uint32(env.tcount+1))
	_, err := w.commitTransaction(env, tx)
	return err
}

func quietModeExpirySlot(env *environment) common.Hash {
	return env.state.GetState(systemcontracts.QuietModeControllerAddr, systemcontracts.QuietModeExpirySlot)
}

func TestQuietModeWorkerTransactions(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		w := newQuietModeWorker(t, amsterdam)
		env, err := w.prepareWork(&generateParams{coinbase: testBankAddress}, false)
		require.NoError(t, err)
		defer env.discard()
		require.NotNil(t, env.quietMode)
		require.True(t, env.quietMode.Active())
		require.True(t, env.quietActive())

		recipient := common.Address{0x77}
		requireRolledBack := func(tx *types.Transaction, err error, nonce uint64, balance *big.Int, gasUsed uint64, txs int, expiry common.Hash) {
			t.Helper()
			require.Error(t, err)
			require.NotErrorIs(t, err, errStateReadFailure)
			require.Equal(t, nonce, env.state.GetNonce(testUserAddress))
			require.Equal(t, balance, env.state.GetBalance(testUserAddress).ToBig())
			require.Equal(t, gasUsed, env.gasPool.Used())
			require.Equal(t, gasUsed, env.header.GasUsed)
			require.Len(t, env.txs, txs)
			require.Len(t, env.receipts, txs)
			require.Equal(t, txs, env.tcount)
			require.Equal(t, expiry, quietModeExpirySlot(env))
			require.Zero(t, env.state.GetBalance(recipient).Sign())
			require.NotEmpty(t, env.revertedTxs)
			require.Equal(t, tx.Hash(), env.revertedTxs[len(env.revertedTxs)-1].Hash())
		}

		startBalance := env.state.GetBalance(testUserAddress).ToBig()
		require.Equal(t, quietModeFunds, startBalance)
		startExpiry := quietModeExpirySlot(env)
		require.Equal(t, common.BigToHash(big.NewInt(quietModeExpiry)), startExpiry)

		// Ordinary traffic is excluded and leaves no trace.
		transfer := quietModeTx(t, w, 0, recipient, common.Big1, nil)
		err = quietModeCommit(w, env, transfer)
		require.ErrorIs(t, err, core.ErrQuietModeOrdinaryTx)
		requireRolledBack(transfer, err, 0, startBalance, 0, 0, startExpiry)

		// A stale expiry produces a successful outer call with no renewal event.
		// Roll back both the Safe nonce and the sender's nonce and gas payment.
		rejected := quietModeTx(t, w, 0, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry-1))
		require.True(t, systemcontracts.IsCouncilExecution(rejected, quietModeSafe))
		err = quietModeCommit(w, env, rejected)
		require.ErrorIs(t, err, core.ErrQuietModeOrdinaryTx)
		require.Equal(t, common.Hash{}, env.state.GetState(quietModeSafe, common.Hash{}))
		requireRolledBack(rejected, err, 0, startBalance, 0, 0, startExpiry)

		// A successful renewal consumes both nonces.
		renewal := quietModeTx(t, w, 0, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry))
		require.NoError(t, quietModeCommit(w, env, renewal))
		require.Equal(t, common.Hash{31: 1}, env.state.GetState(quietModeSafe, common.Hash{}))
		require.Len(t, env.txs, 1)
		require.Equal(t, renewal.Hash(), env.txs[0].Hash())
		receipt := env.receipts[0]
		require.Equal(t, types.ReceiptStatusSuccessful, receipt.Status)
		require.Equal(t, uint64(1), env.state.GetNonce(testUserAddress))
		require.Equal(t, common.BigToHash(big.NewInt(quietModeExpiry+7200)), quietModeExpirySlot(env))
		require.Positive(t, env.gasPool.Used())
		require.Equal(t, env.gasPool.Used(), env.header.GasUsed)
		balance := env.state.GetBalance(testUserAddress).ToBig()
		paid := new(big.Int).Sub(startBalance, balance)
		require.Positive(t, paid.Sign())
		require.Zero(t, new(big.Int).Mod(paid, quietModeGasPrice).Sign())
		require.LessOrEqual(t, new(big.Int).Div(paid, quietModeGasPrice).Uint64(), renewal.Gas())
		if !amsterdam {
			require.Equal(t, new(big.Int).Mul(new(big.Int).SetUint64(receipt.GasUsed), quietModeGasPrice), paid)
			require.Equal(t, receipt.GasUsed, env.gasPool.Used())
		}
		gasUsed := env.gasPool.Used()
		expiry := quietModeExpirySlot(env)

		// No second transaction joins the quiet block, renewal or otherwise.
		second := quietModeTx(t, w, 1, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry+7200))
		err = quietModeCommit(w, env, second)
		requireRolledBack(second, err, 1, balance, gasUsed, 1, expiry)
		late := quietModeTx(t, w, 1, recipient, common.Big1, nil)
		err = quietModeCommit(w, env, late)
		require.ErrorIs(t, err, core.ErrQuietModeOrdinaryTx)
		requireRolledBack(late, err, 1, balance, gasUsed, 1, expiry)
	}
}

func TestQuietModeForcedTransactions(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		w := newQuietModeWorker(t, amsterdam)
		w.running.Store(true)
		build := func(txs ...*types.Transaction) *newPayloadResult {
			return w.generateWork(&generateParams{coinbase: testBankAddress, forceOverrides: true, overrideTxs: txs}, false)
		}
		transfer := quietModeTx(t, w, 0, common.Address{0x77}, common.Big1, nil)
		rejected := quietModeTx(t, w, 0, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry-1))
		renewal := quietModeTx(t, w, 0, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry))
		second := quietModeTx(t, w, 1, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry+7200))
		ordinary := quietModeTx(t, w, 1, common.Address{0x77}, common.Big1, nil)

		require.ErrorIs(t, build(transfer).err, core.ErrQuietModeOrdinaryTx)
		require.Error(t, build(rejected).err)
		require.Error(t, build(renewal, second).err)
		require.ErrorIs(t, build(renewal, ordinary).err, core.ErrQuietModeOrdinaryTx)
		require.Error(t, build(transfer, renewal).err)

		result := build(renewal)
		require.NoError(t, result.err)
		require.NotEmpty(t, result.block.Transactions())
		require.Equal(t, renewal.Hash(), result.block.Transactions()[0].Hash())
		for _, tx := range result.block.Transactions()[1:] {
			require.NotEqual(t, testUserAddress, mustSender(t, w, tx))
		}
	}
}

func mustSender(t *testing.T, w *worker, tx *types.Transaction) common.Address {
	t.Helper()
	from, err := types.Sender(types.LatestSigner(w.chainConfig), tx)
	require.NoError(t, err)
	return from
}

func TestQuietModePendingRenewal(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		w := newQuietModeWorker(t, amsterdam)
		pool, err := txpool.New(testTxPoolConfig.PriceLimit, w.chain, []txpool.SubPool{legacypool.New(testTxPoolConfig, w.chain)})
		require.NoError(t, err)
		defer pool.Close()
		w.eth = &testWorkerBackend{chain: w.chain, txPool: pool}
		w.prefetcher = core.NewStatePrefetcher(w.chainConfig, w.chain.HeadChain())
		bad := types.MustSignNewTx(testBankKey, types.LatestSigner(w.chainConfig), &types.LegacyTx{
			To: &quietModeSafe, Gas: 500_000, GasPrice: big.NewInt(2 * params.GWei), Data: quietModeRenewal(t, quietModeExpiry-1),
		})
		good := quietModeTx(t, w, 0, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry))
		// A rejected higher-priced renewal must not leave fees, nonce or BAL entries.
		for _, tx := range []*types.Transaction{bad, good} {
			require.NoError(t, pool.Add([]*types.Transaction{tx}, true)[0])
			result := w.generateWork(&generateParams{coinbase: testBankAddress}, false)
			require.NoError(t, result.err)
			require.NotEmpty(t, result.revertedTxs)
			require.Equal(t, bad.Hash(), result.revertedTxs[0].Hash())
			if tx == bad {
				for _, included := range result.block.Transactions() {
					system, err := w.engine.(*parlia.Parlia).IsSystemTransaction(included, result.block.Header())
					require.NoError(t, err)
					require.True(t, system)
				}
			} else {
				require.NotEmpty(t, result.block.Transactions())
				require.Equal(t, good.Hash(), result.block.Transactions()[0].Hash())
			}
			s, err := w.chain.StateWithCacheAt(w.chain.CurrentBlock().Root)
			require.NoError(t, err)
			outcome, err := w.chain.Processor().Process(t.Context(), result.block, s, nil, nil, vm.Config{}, nil)
			require.NoError(t, err)
			require.NoError(t, w.chain.Validator().ValidateState(result.block, s, outcome, false))
		}
	}
}

func TestQuietModeRenewalFilter(t *testing.T) {
	w := newQuietModeWorker(t, false)
	renewal := quietModeTx(t, w, 0, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry))
	next := quietModeTx(t, w, 1, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry))
	transfer := quietModeTx(t, w, 0, common.Address{0x77}, common.Big1, nil)
	following := quietModeTx(t, w, 1, common.Address{0x77}, common.Big1, nil)
	require.True(t, systemcontracts.IsCouncilExecution(renewal, quietModeSafe))
	require.False(t, systemcontracts.IsCouncilExecution(transfer, quietModeSafe))
	lazy := func(tx *types.Transaction) *txpool.LazyTransaction {
		return &txpool.LazyTransaction{Hash: tx.Hash(), Tx: tx, Gas: tx.Gas()}
	}
	leading, behind, plain, empty := common.Address{0x1}, common.Address{0x2}, common.Address{0x3}, common.Address{0x4}
	pending := map[common.Address][]*txpool.LazyTransaction{
		leading: {lazy(renewal), lazy(following), lazy(next)},
		behind:  {lazy(transfer), lazy(next)},
		plain:   {lazy(transfer), lazy(following)},
		empty:   {},
	}
	env, err := w.prepareWork(&generateParams{coinbase: testBankAddress}, false)
	require.NoError(t, err)
	defer env.discard()
	filterQuietModeRenewals(pending, env.quietMode)
	require.Len(t, pending, 1)
	require.Len(t, pending[leading], 1)
	require.Equal(t, renewal.Hash(), pending[leading][0].Hash)
}

func TestQuietModeBids(t *testing.T) {
	w := newQuietModeWorker(t, false)
	w.running.Store(true)

	// The installation block excludes bids regardless of the session.
	simulated, err := w.prepareWork(&generateParams{coinbase: testBankAddress, forBid: true}, false)
	require.ErrorIs(t, err, errQuietModeUpgrade)
	require.Nil(t, simulated)

	// Build on the installation block so that only the session gates bids.
	result := w.generateWork(&generateParams{coinbase: testBankAddress, noTxs: true, withdrawals: types.Withdrawals{}}, false)
	require.NoError(t, result.err)
	header := result.block.Header()
	_, err = w.prepareBidBlockTask(&buildertypes.DecodedBidBlock{Header: header}, time.Now())
	require.ErrorIs(t, err, errQuietModeUpgrade)
	sig, err := crypto.Sign(types.SealHash(header, w.chainConfig.ChainID).Bytes(), testBankKey)
	require.NoError(t, err)
	copy(header.Extra[len(header.Extra)-crypto.SignatureLength:], sig)
	block := result.block.WithSeal(header)
	_, err = w.chain.WriteBlockAndSetHead(block, result.receipts, nil, result.stateDB, nil)
	require.NoError(t, err)

	simulated, err = w.prepareWork(&generateParams{coinbase: testBankAddress, forBid: true}, false)
	require.ErrorIs(t, err, core.ErrQuietModeOrdinaryTx)
	require.Nil(t, simulated)
	local, err := w.prepareWork(&generateParams{coinbase: testBankAddress}, false)
	require.NoError(t, err)
	require.True(t, local.quietActive())
	require.False(t, local.quietModeUpgrade)
	require.ErrorIs(t, local.quietModeBidError(), core.ErrQuietModeOrdinaryTx)
	local.discard()

	bid := &buildertypes.DecodedBidBlock{Header: types.CopyHeader(block.Header())}
	bid.Header.ParentHash, bid.Header.Number = block.Hash(), big.NewInt(2)
	bid.Header.Time = quietModeExpiry - 1
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.ErrorIs(t, err, core.ErrQuietModeOrdinaryTx)

	// At expiry the block is open, but a cached bid has not been executed.
	bid.Header.Time = quietModeExpiry
	bid.Txs, bid.SystemTxStart = types.Transactions{quietModeTx(t, w, 0, quietModeSafe, common.Big0, quietModeRenewal(t, quietModeExpiry))}, 1
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.ErrorContains(t, err, "quiet mode transition in unexecuted bid")

	// An unrelated transfer to the Safe should not suppress an open bid.
	bid.Txs = types.Transactions{quietModeTx(t, w, 0, quietModeSafe, common.Big1, nil)}
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.NoError(t, err)

	// A wrapper can forward a signed Safe call without targeting the Safe directly.
	bid.Txs = types.Transactions{quietModeTx(t, w, 0, common.Address{0x77}, common.Big1, nil)}
	for _, topic := range []common.Hash{systemcontracts.QuietModeActivatedTopic, systemcontracts.QuietModeRenewedTopic} {
		bid.Header.Bloom = types.CreateBloom(&types.Receipt{Logs: []*types.Log{{Address: systemcontracts.QuietModeControllerAddr, Topics: []common.Hash{topic}}}})
		_, err = w.prepareBidBlockTask(bid, time.Now())
		require.ErrorContains(t, err, "quiet mode transition in unexecuted bid")
	}

	// A topic without the controller address is insufficient to exclude a bid.
	bid.Header.Bloom = types.EmptyBloom
	bid.Header.Bloom.Add(systemcontracts.QuietModeActivatedTopic[:])
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.NoError(t, err)
}
