package miner

import (
	"errors"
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
	// The ERC-1271 stub approves only after EIP-2935 has stored block zero's
	// hash. It also requires a leading signature byte of 1 (offset 100).
	wallet := common.HexToAddress("0x6000")
	code := program.New().
		StaticCall(nil, params.HistoryStorageAddress, 0, 32, 0, 32).
		Push(0).Op(vm.MLOAD, vm.ISZERO, vm.ISZERO, vm.AND).
		Push(100).Op(vm.CALLDATALOAD).Push(0).Op(vm.BYTE, vm.MUL).
		Push(common.Hash{0x16, 0x26, 0xba, 0x7e}).Op(vm.MUL).
		Push(0).Op(vm.MSTORE).Return(0, 32).Bytes()
	// Genesis validator count, address, vote key, turn length and seal.
	extra := append(make([]byte, 32), 1)
	extra = append(extra, testBankAddress[:]...)
	extra = append(extra, make([]byte, len(types.BLSPublicKey{}))...)
	extra = append(extra, 1)
	extra = append(extra, make([]byte, crypto.SignatureLength)...)
	g := &core.Genesis{Config: &config, GasLimit: 55_000_000, Timestamp: quietModeStart, ExtraData: extra, Alloc: types.GenesisAlloc{
		wallet:                       {Code: code, Nonce: 1},
		params.HistoryStorageAddress: {Code: params.HistoryStorageCode, Nonce: 1},
		systemcontracts.QuietModeControllerAddr: {Code: systemcontracts.QuietModeControllerCode(), Nonce: 1, Storage: map[common.Hash]common.Hash{
			{}:                                       common.BytesToHash(wallet.Bytes()),
			systemcontracts.QuietModeAppointmentSlot: common.BigToHash(common.Big1),
			systemcontracts.QuietModeSessionSlot:     common.BigToHash(common.Big1),
			systemcontracts.QuietModeExpirySlot:      common.BigToHash(big.NewInt(quietModeExpiry)),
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

func quietModeRenewal(t *testing.T, validAfter, deadline int64, signature byte) []byte {
	t.Helper()
	word, err := abi.NewType("uint256", "", nil)
	require.NoError(t, err)
	sigs, err := abi.NewType("bytes", "", nil)
	require.NoError(t, err)
	args := abi.Arguments{{Type: word}, {Type: word}, {Type: word}, {Type: word}, {Type: word}, {Type: sigs}}
	data, err := args.Pack(common.Big1, common.Big1, big.NewInt(quietModeExpiry), big.NewInt(validAfter), big.NewInt(deadline), []byte{signature})
	require.NoError(t, err)
	return append(systemcontracts.QuietModeRenewID[:], data...)
}

func TestQuietModeRequestQueue(t *testing.T) {
	w := newQuietModeWorker(t, false)
	m := &Miner{worker: w, engine: w.engine}
	check := func(want parlia.QuietModeStatus) {
		t.Helper()
		status, err := m.QuietModeRequestStatus()
		require.NoError(t, err)
		require.Equal(t, want, status)
	}
	check(parlia.QuietEmpty)
	require.Error(t, m.SubmitQuietModeRequest([]byte{1}))
	require.ErrorContains(t, m.SubmitQuietModeRequest(quietModeRenewal(t, quietModeStart-1, quietModeStart, 1)), "Expired")
	require.ErrorContains(t, m.SubmitQuietModeRequest(quietModeRenewal(t, quietModeStart, quietModeStart+1801, 1)), "InvalidApproval")
	require.ErrorContains(t, m.SubmitQuietModeRequest(quietModeRenewal(t, quietModeStart+60, quietModeExpiry, 0)), "InvalidApproval")
	check(parlia.QuietEmpty)
	future := quietModeRenewal(t, quietModeStart+60, quietModeExpiry, 1)
	require.NoError(t, m.SubmitQuietModeRequest(future))
	check(parlia.QuietNotYetValid)
	request := quietModeRenewal(t, quietModeStart, quietModeExpiry, 1)
	require.ErrorContains(t, m.SubmitQuietModeRequest(request), "already queued")
	require.NoError(t, m.SubmitQuietModeRequest(nil))
	require.NoError(t, m.SubmitQuietModeRequest(request))
	require.NoError(t, m.SubmitQuietModeRequest(request))
	request[0] ^= 0xff
	check(parlia.QuietPending)
	env, err := w.prepareWork(&generateParams{coinbase: testBankAddress}, false)
	require.NoError(t, err)
	defer env.discard()
	require.True(t, env.quietMode)
	require.NoError(t, m.SubmitQuietModeRequest(nil))
	check(parlia.QuietEmpty)
	// Clearing the queue cannot cancel an already selected request.
	require.Equal(t, quietModeRenewal(t, quietModeStart, quietModeExpiry, 1), env.quietModeRequest)
	block, _, err := w.assembleBlock(env, env.header, &types.Body{})
	require.NoError(t, err)
	require.True(t, systemcontracts.IsQuietModeRequestTx(block.Transactions()[0]))
	require.Equal(t, common.BigToHash(big.NewInt(quietModeExpiry+7200)), env.state.GetState(systemcontracts.QuietModeControllerAddr, systemcontracts.QuietModeExpirySlot))
}

func TestQuietModeRejectedRequestFallback(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		w := newQuietModeWorker(t, amsterdam)
		m := &Miner{worker: w, engine: w.engine}
		params := &generateParams{coinbase: testBankAddress}
		clean, err := w.prepareWork(params, false)
		require.NoError(t, err)
		defer clean.discard()
		want, wantReceipts, err := w.assembleBlock(clean, clean.header, &types.Body{})
		require.NoError(t, err)
		require.NoError(t, m.SubmitQuietModeRequest(quietModeRenewal(t, quietModeStart, quietModeExpiry, 1)))
		env, err := w.prepareWork(params, false)
		require.NoError(t, err)
		defer env.discard()
		require.NotEmpty(t, env.quietModeRequest)
		// Force a rejected wallet approval after selection. The fallback must
		// match a block built without the request, even with Amsterdam's BAL.
		env.quietModeRequest = quietModeRenewal(t, quietModeStart, quietModeExpiry, 0)
		originalState := env.state
		got, receipts, err := w.assembleBlock(env, env.header, &types.Body{})
		require.NoError(t, err)
		require.NotSame(t, originalState, env.state)
		require.True(t, env.quietMode)
		require.Empty(t, env.quietModeRequest)
		require.Equal(t, want.Hash(), got.Hash())
		require.Equal(t, wantReceipts, receipts)
		require.Equal(t, common.BigToHash(big.NewInt(quietModeExpiry)), env.state.GetState(systemcontracts.QuietModeControllerAddr, systemcontracts.QuietModeExpirySlot))
	}
}

func TestQuietModeSigningErrorPropagates(t *testing.T) {
	w := newQuietModeWorker(t, false)
	m := &Miner{worker: w, engine: w.engine}
	require.NoError(t, m.SubmitQuietModeRequest(quietModeRenewal(t, quietModeStart, quietModeExpiry, 1)))
	env, err := w.prepareWork(&generateParams{coinbase: testBankAddress}, false)
	require.NoError(t, err)
	defer env.discard()
	signerErr := errors.New("signer unavailable")
	w.engine.(*parlia.Parlia).Authorize(testBankAddress, nil, func(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
		return nil, signerErr
	})
	_, _, err = w.assembleBlock(env, env.header, &types.Body{})
	require.ErrorIs(t, err, signerErr)
	require.NotEmpty(t, env.quietModeRequest)
}

func TestQuietModeWorkerTransactions(t *testing.T) {
	w := newQuietModeWorker(t, false)
	w.running.Store(true)
	result := w.generateWork(&generateParams{coinbase: testBankAddress, forceOverrides: true, overrideTxs: pendingTxs}, false)
	require.ErrorIs(t, result.err, errQuietModeOrdinaryTx)
	env, err := w.prepareWork(&generateParams{coinbase: testBankAddress}, false)
	require.NoError(t, err)
	defer env.discard()
	bid := &buildertypes.DecodedBidBlock{Header: types.CopyHeader(env.header)}
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.ErrorIs(t, err, errQuietModeUpgrade)
	tx := types.MustSignNewTx(testBankKey, types.LatestSigner(w.chainConfig), &types.LegacyTx{
		To: &systemcontracts.QuietModeControllerAddr, Gas: 1_000_000, Data: quietModeRenewal(t, quietModeStart, quietModeExpiry, 1),
	})
	_, err = w.commitTransaction(env, tx)
	require.ErrorIs(t, err, errQuietModeSystemTx)
	r := &BidRuntime{env: env}
	require.ErrorIs(t, r.commitTransaction(w.chain, w.chainConfig, tx, false), errQuietModeSystemTx)
}
