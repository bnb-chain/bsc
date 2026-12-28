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
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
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
	// The ERC-1271 stub checks the local proposer, block zero's EIP-2935
	// history entry and a leading signature byte of 1 (offset 100).
	wallet := common.HexToAddress("0x6000")
	code := program.New().
		StaticCall(nil, params.HistoryStorageAddress, 0, 32, 0, 32).
		Push(0).Op(vm.MLOAD, vm.ISZERO, vm.ISZERO, vm.AND).
		Push(testBankAddress).Op(vm.COINBASE, vm.EQ, vm.AND).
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
	// Valid at the head, but expired at the candidate's actual timestamp.
	require.Greater(t, env.header.Time, w.chain.CurrentBlock().Time)
	expiring := quietModeRenewal(t, quietModeStart, int64(env.header.Time), 1)
	require.ErrorContains(t, m.SubmitQuietModeRequest(expiring), "Expired")
	// Clearing the queue cannot cancel an already selected request.
	require.Equal(t, quietModeRenewal(t, quietModeStart, quietModeExpiry, 1), env.quietModeRequest)
	block, _, err := w.assembleBlock(env, env.header, &types.Body{})
	require.NoError(t, err)
	require.True(t, systemcontracts.IsQuietModeRequestTx(block.Transactions()[0]))
	require.Equal(t, common.BigToHash(big.NewInt(quietModeExpiry+7200)), env.state.GetState(systemcontracts.QuietModeControllerAddr, systemcontracts.QuietModeExpirySlot))
}

type quietModeReadFailure struct {
	state.Reader
	cause error
}

func (r quietModeReadFailure) Account(common.Address) (*types.StateAccount, error) {
	return nil, r.cause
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
		// A failed read before or during assembly must not trigger a fallback.
		cause := errors.New("account unavailable")
		reader := quietModeReadFailure{env.state.Reader(), cause}
		checkReadFailure := func(prior bool, request []byte, body types.Body) {
			t.Helper()
			broken, err := state.NewWithReader(w.chain.CurrentBlock().Root, env.state.Database(), reader)
			require.NoError(t, err)
			if prior {
				broken.GetBalance(testBankAddress)
			}
			failed := &environment{
				state: broken, header: types.CopyHeader(env.header),
				bal: bal.NewConstructionBlockAccessList(), quietModeRequest: request,
			}
			_, _, err = w.assembleBlock(failed, failed.header, &body)
			require.ErrorIs(t, err, errStateReadFailure)
			require.ErrorIs(t, err, cause)
			require.Equal(t, !prior, errors.Is(err, core.ErrQuietModeStateUnavailable))
			require.Same(t, broken, failed.state)
		}
		checkReadFailure(true, nil, types.Body{})
		// The existing read error takes precedence over an invalid request block.
		checkReadFailure(true, env.quietModeRequest, types.Body{Transactions: []*types.Transaction{types.NewTx(&types.LegacyTx{})}})
		// This chain has no pending upgrades. The first read is of the controller.
		checkReadFailure(false, env.quietModeRequest, types.Body{})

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
	require.ErrorIs(t, result.err, core.ErrQuietModeOrdinaryTx)
	env, err := w.prepareWork(&generateParams{coinbase: testBankAddress}, false)
	require.NoError(t, err)
	defer env.discard()
	bid := &buildertypes.DecodedBidBlock{Header: types.CopyHeader(env.header)}
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.ErrorIs(t, err, errQuietModeUpgrade)
	simulated, err := w.prepareWork(&generateParams{coinbase: testBankAddress, forBid: true}, false)
	require.ErrorIs(t, err, errQuietModeUpgrade)
	require.Nil(t, simulated)
	request := &types.LegacyTx{
		To: &systemcontracts.QuietModeControllerAddr, Gas: 1_000_000, Data: quietModeRenewal(t, quietModeStart, quietModeExpiry, 1),
	}
	signer := types.LatestSigner(w.chainConfig)
	tx := types.MustSignNewTx(testBankKey, signer, request)
	_, err = w.commitTransaction(env, tx)
	require.ErrorIs(t, err, errQuietModeSystemTx)
	r := &BidRuntime{env: env}
	require.ErrorIs(t, r.commitTransaction(w.chain, w.chainConfig, tx, false), errQuietModeSystemTx)

	// Build on the installation block so that only the session gates bids.
	block, receipts, err := w.assembleBlock(env, env.header, &types.Body{Withdrawals: types.Withdrawals{}})
	require.NoError(t, err)
	_, err = w.chain.WriteBlockAndSetHead(block, receipts, nil, env.state, nil)
	require.NoError(t, err)
	bid.Header.ParentHash, bid.Header.Number = block.Hash(), big.NewInt(2)
	bid.Header.Time = quietModeExpiry - 1
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.ErrorIs(t, err, core.ErrQuietModeOrdinaryTx)

	// At expiry only privileged requests and those awaiting a signature are excluded.
	bid.Header.Time = quietModeExpiry
	bid.Txs = types.Transactions{types.NewTx(request)}
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.ErrorIs(t, err, errQuietModeSystemTx)
	bid.Txs[0], bid.SystemTxStart = tx, 1
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.ErrorIs(t, err, errQuietModeSystemTx)
	request.GasPrice = common.Big1
	bid.Txs[0] = types.MustSignNewTx(testBankKey, signer, request)
	_, err = w.prepareBidBlockTask(bid, time.Now())
	require.NoError(t, err)
}
