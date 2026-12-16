// Copyright 2026 The go-ethereum Authors
// This file is part of the go-ethereum library.

package miner

import (
	"context"
	"crypto/ecdsa"
	"encoding/binary"
	"encoding/hex"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/misc/eip4844"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/paymentlane"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/systemcontracts/jenner"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/types"
	buildertypes "github.com/ethereum/go-ethereum/core/types/builder"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/internal/ethapi"
	"github.com/ethereum/go-ethereum/miner/builderclient"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// Route both JSON-RPC methods through MevAPI and the actual miner. Neither
// admission nor the auction is replaced by the test backend.
type bidRPCBackend struct {
	ethapi.Backend
	miner *Miner
}

func (b *bidRPCBackend) CurrentBlock() *types.Header { return b.miner.worker.chain.CurrentBlock() }
func (b *bidRPCBackend) MevRunning() bool            { return b.miner.MevRunning() }
func (b *bidRPCBackend) MinerInTurn() bool           { return b.miner.InTurn() }
func (b *bidRPCBackend) SendBid(ctx context.Context, args *buildertypes.BidArgs) (common.Hash, error) {
	return b.miner.SendBid(ctx, args)
}
func (b *bidRPCBackend) SendBidBlock(ctx context.Context, args *buildertypes.BidBlockArgs) (common.Hash, error) {
	return b.miner.SendBidBlock(ctx, args)
}

// SendBid acknowledges queuing. The rejection reason is sent asynchronously
// via mev_reportIssue. Route that callback to the in-process RPC server too.
type bidIssues chan buildertypes.BidIssue

func (q bidIssues) ReportIssue(issue buildertypes.BidIssue) { q <- issue }

type bidIssueTransport struct{ http.Handler }

func (tr bidIssueTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	result := httptest.NewRecorder()
	tr.ServeHTTP(result, req)
	return result.Result(), nil
}

// TestFrameBidRoundTrip exercises real 450 ms deadlines. Opt in on a host
// with idle CPU. This isolated local chain does not require network access.
// The builder and payment signer run in-process. The validator contract
// accepts deposits with STOP, so this checks routing, not reward distribution.
func TestFrameBidRoundTrip(t *testing.T) {
	if os.Getenv("BSC_FRAME_BID_INTEGRATION") != "1" {
		t.Skip("set BSC_FRAME_BID_INTEGRATION=1 to exercise real Parlia deadlines")
	}
	key := func() *ecdsa.PrivateKey {
		k, err := crypto.GenerateKey()
		require.NoError(t, err)
		return k
	}
	validators := map[common.Address]*ecdsa.PrivateKey{}
	var addresses []common.Address
	for range 3 {
		k := key()
		val := crypto.PubkeyToAddress(k.PublicKey)
		addresses = append(addresses, val)
		validators[val] = k
	}
	slices.SortFunc(addresses, common.Address.Cmp)
	extra := append(make([]byte, 32), byte(len(addresses)))
	for _, addr := range addresses {
		extra = append(extra, addr[:]...)
		extra = append(extra, make([]byte, types.BLSPublicKeyLength)...)
	}
	extra = append(extra, 1) // rotate every block
	extra = append(extra, make([]byte, crypto.SignatureLength)...)
	user, builder, sentry := key(), key(), key()
	sender, producer, payer := crypto.PubkeyToAddress(user.PublicKey), crypto.PubkeyToAddress(builder.PublicKey), crypto.PubkeyToAddress(sentry.PublicKey)
	code, err := hex.DecodeString(strings.TrimSpace(jenner.RialtoPaymentLaneContract))
	require.NoError(t, err)
	cfg := *params.ParliaTestChainConfig
	cfg.HaberTime, cfg.HaberFixTime, cfg.BohrTime, cfg.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.PragueTime, cfg.LorentzTime, cfg.MaxwellTime, cfg.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.OsakaTime, cfg.MendelTime, cfg.PasteurTime = new(uint64), new(uint64), new(uint64)
	cfg.JennerTime, cfg.PtolemyTime = new(uint64), new(uint64)
	cfg.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	// Prepare KZG commitments outside the 450 ms auction window.
	blobKey := key()
	blobSender := crypto.PubkeyToAddress(blobKey.PublicKey)
	full, extraBlob := validBlobSidecar(params.BlobTxMaxBlobs), validBlobSidecar(1)
	// Slot 1 at T+150ms, 2 at +600, 3 at +1050, then 450ms per block.
	// Keep the auction clear of an unrelated daily validator rotation.
	first := uint64(time.Now().Unix() + 2)
	if first/params.BreatheBlockInterval != (first+5)/params.BreatheBlockInterval {
		first += 6
	}
	p, a := first+1, first+2
	cfg.PtolemyIITime, cfg.AmsterdamTime = &p, &a
	conf := minerconfig.DefaultConfig
	on, off := true, false
	conf.Mev.Enabled, conf.Mev.GreedyMergeTx = &on, &off
	conf.Mev.Builders = []minerconfig.BuilderConfig{{Address: producer}}
	genesis := &core.Genesis{Config: &cfg, GasLimit: conf.GasCeil, ExtraData: extra, Timestamp: first - 3, Mixhash: common.BigToHash(big.NewInt(150)), Difficulty: common.Big2, BaseFee: common.Big0, Alloc: types.GenesisAlloc{
		blobSender:                   {Balance: big.NewInt(params.Ether)},
		sender:                       {Balance: big.NewInt(params.Ether)},
		payer:                        {Balance: big.NewInt(params.Ether)},
		params.FrameTxExpiryVerifier: {Balance: big.NewInt(9)},
		paymentlane.ContractAddress:  {Code: code, Balance: common.Big0},
		common.HexToAddress(systemcontracts.ValidatorContract): {Code: common.FromHex("0x00"), Balance: common.Big0},
	}}
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	engine := parlia.New(&cfg, db, nil, genesis.ToBlock().Hash())
	defer engine.Close()
	var installed, systemSigns atomic.Int64
	options := core.DefaultConfig()
	options.VmConfig.Tracer = &tracing.Hooks{OnCodeChangeV2: func(addr common.Address, _ common.Hash, _ []byte, _ common.Hash, _ []byte, reason tracing.CodeChangeReason) {
		if addr == params.FrameTxExpiryVerifier && reason == tracing.CodeChangeSystemContractUpgrade {
			installed.Add(1)
		}
	}}
	chain, err := core.NewBlockChain(db, genesis, engine, options)
	require.NoError(t, err)
	defer chain.Stop()
	pool, err := txpool.New(0, chain, nil)
	require.NoError(t, err)
	defer pool.Close()
	backend := NewMockBackend(chain, pool)
	w := &worker{config: &conf, chain: chain, chainConfig: &cfg, engine: engine, eth: backend, permMgr: NewBidBlockPermissionManager(""), taskCh: make(chan *task, 1), tip: new(uint256.Int)}
	w.running.Store(true)
	sim := newBidSimulator(&conf.Mev, conf.DelayLeftOver, conf.GasPrice, backend, &cfg, engine, w)
	w.bidFetcher = sim
	sim.start()
	defer func() {
		sim.close()
		if w.current != nil && !w.current.fromBid {
			w.current.discard()
		}
		sim.simBidMu.Lock()
		defer sim.simBidMu.Unlock()
		for _, list := range sim.bidsToSim {
			for _, runtime := range list {
				if runtime.env != nil {
					runtime.env.discard()
				}
			}
		}
	}()
	m := &Miner{worker: w, bidSimulator: sim}
	server := rpc.NewServer()
	defer server.Stop()
	require.NoError(t, server.RegisterName("mev", ethapi.NewMevAPI(&bidRPCBackend{miner: m})))
	issues := make(bidIssues, 2)
	require.NoError(t, server.RegisterName("mev", issues))
	reporter, err := builderclient.DialOptions(t.Context(), "http://builder.invalid", rpc.WithHTTPClient(&http.Client{Transport: bidIssueTransport{server}}))
	require.NoError(t, err)
	// Give negative controls their own two bids per block.
	otherBuilder := key()
	sim.buildersMu.Lock()
	sim.builders[crypto.PubkeyToAddress(otherBuilder.PublicKey)] = reporter
	sim.buildersMu.Unlock()
	client := rpc.DialInProc(server)
	defer client.Close()
	var userNonce, payNonce uint64
	// #2 precedes P. P (#3) must fall back to simulation. #4 and #5
	// use the full bid. A (#6) excludes both. On #7 both resume and
	// the equal-reward tiebreaker selects simulation. #8–10 use full bids.
	for n := uint64(1); n <= 10; n++ {
		parent := chain.CurrentBlock()
		val, err := engine.NextInTurnValidator(chain, parent)
		require.NoError(t, err)
		require.Equal(t, addresses[n%3], val)
		vk := validators[val]
		engine.Authorize(val, func(_ accounts.Account, _ string, data []byte) ([]byte, error) {
			return crypto.Sign(crypto.Keccak256(data), vk)
		}, func(_ accounts.Account, tx *types.Transaction, id *big.Int) (*types.Transaction, error) {
			systemSigns.Add(1)
			return types.SignTx(tx, types.NewEIP155Signer(id), vk)
		})
		w.setEtherbase(val)
		require.True(t, m.InTurn())
		var reference *types.Block
		var prohibited, blob *types.Transaction
		var reward *big.Int
		var expected buildertypes.BlockMevInfoVersion
		if n >= 2 {
			build := func() *environment {
				env, err := w.prepareWork(&generateParams{parentHash: parent.Hash(), coinbase: val}, false)
				require.NoError(t, err)
				return env
			}
			env := build()
			header := env.header
			t.Logf("candidate #%d at %d parent=%d now=%d", n, header.MilliTimestamp(), parent.MilliTimestamp(), time.Now().UnixMilli())
			require.Equal(t, (first*1000)+150+(n-1)*450, header.MilliTimestamp())
			if n >= 3 {
				require.Equal(t, params.FrameTxExpiryVerifierCode, env.state.GetCode(params.FrameTxExpiryVerifier))
				require.Equal(t, uint64(1), env.state.GetNonce(params.FrameTxExpiryVerifier))
				require.Equal(t, uint64(9), env.state.GetBalance(params.FrameTxExpiryVerifier).Uint64())
			}
			signFrame := func(inner *types.FrameTx, key *ecdsa.PrivateKey) *types.Transaction {
				digest := env.signer.Hash(types.NewTx(inner))
				sig, err := crypto.Sign(digest[:], key)
				require.NoError(t, err)
				proof := inner.Frames[0].Data
				proof[64] = sig[64]
				copy(proof[65:], sig[:64])
				require.NoError(t, inner.ValidateStatic())
				return types.NewTx(inner)
			}
			var inner *types.FrameTx
			var tx *types.Transaction
			if n == 2 {
				tx = types.MustSignNewTx(user, env.signer, &types.LegacyTx{To: &sender, Gas: 50000, GasPrice: big.NewInt(params.GWei)})
			} else {
				proof := make([]byte, 129)
				copy(proof[12:32], sender[:])
				inner = &types.FrameTx{ChainID: uint256.MustFromBig(cfg.ChainID), Sender: sender, Nonce: userNonce, Fees: types.Fees{MaxFee: uint256.NewInt(1e15), MaxPriorityFeePerGas: uint256.NewInt(params.GWei)}, Frames: []types.Frame{
					{Mode: types.ModeProof, Target: &params.Secp256k1VerifierAddress, GasLimits: types.Limits{Execution: 4000}, Data: proof, Value: new(uint256.Int)},
					{Mode: types.ModeVerify, Target: &params.FrameTxExpiryVerifier, GasLimits: types.Limits{Execution: 10000}, Data: binary.BigEndian.AppendUint64(nil, header.Time), Value: new(uint256.Int)},
					{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 100}, Value: new(uint256.Int)},
					{Mode: types.ModeSender, Target: &payer, GasLimits: types.Limits{Execution: 10000}, Value: uint256.NewInt(1)},
				}}
				tx = signFrame(inner, user)
			}
			pay := types.MustSignNewTx(sentry, env.signer, &types.LegacyTx{To: &producer, Nonce: payNonce, Gas: params.PayBidTxGasLimit, GasPrice: common.Big0, Value: common.Big1})
			items := types.Transactions{tx, pay}
			if n == 5 || n == 10 {
				signBlob := func(nonce uint64, sc *types.BlobTxSidecar) *types.Transaction {
					return types.MustSignNewTx(blobKey, env.signer, &types.BlobTx{
						ChainID: uint256.MustFromBig(cfg.ChainID), Nonce: nonce, Gas: 50000, To: payer,
						GasTipCap: uint256.NewInt(params.GWei), GasFeeCap: uint256.NewInt(params.GWei),
						BlobFeeCap: uint256.NewInt(100), BlobHashes: sc.BlobHashes(), Sidecar: sc,
					})
				}
				nonce := env.state.GetNonce(blobSender)
				blob = signBlob(nonce, full)
				over := signBlob(nonce+1, extraBlob)
				items = types.Transactions{tx, blob, pay}
				// Simulate in reverse order. A full blob quota still permits the
				// frame, but both bid paths must reject the seventh blob.
				rt := &BidRuntime{env: build(), bid: new(buildertypes.Bid)}
				require.NoError(t, rt.commitTransaction(chain, &cfg, blob, true))
				require.NoError(t, rt.commitTransaction(chain, &cfg, tx, true))
				require.ErrorContains(t, rt.commitTransaction(chain, &cfg, over, false), "max data blobs reached")
				require.Equal(t, eip4844.MaxBlobGasPerBlock(&cfg, header.Time), *rt.env.header.BlobGasUsed)
				bid := &buildertypes.DecodedBidBlock{Header: header, Txs: rt.env.txs, Sidecars: rt.env.sidecars, SystemTxStart: 2}
				require.NoError(t, sim.validateBidBlockBlobSidecars(bid))
				sc := types.NewBlobSidecarFromTx(over)
				sc.TxIndex = 2
				bid.Txs = append(bid.Txs, over.WithoutBlobTxSidecar())
				bid.Sidecars = append(bid.Sidecars, sc)
				bid.SystemTxStart++
				require.ErrorContains(t, sim.validateBidBlockBlobSidecars(bid), "too many blobs in block")
				rt.env.discard()
			}
			local := build()
			for _, e := range []*environment{env, local} {
				for _, item := range items {
					e.state.SetTxContext(item.Hash(), e.tcount, uint32(e.tcount+1))
					_, err = w.commitTransaction(e, item)
					require.NoError(t, err)
					require.Equal(t, types.ReceiptStatusSuccessful, e.receipts[e.tcount-1].Status)
				}
				reward = e.state.GetBalance(consensus.SystemAddress).ToBig()
			}
			body := func(e *environment) *types.Body {
				return &types.Body{Transactions: e.txs, Withdrawals: types.Withdrawals{}}
			}
			unsigned, _, err := engine.FinalizeAndAssembleBidBlock(chain, env.header, env.state, body(env), env.receipts, nil, env.bal)
			require.NoError(t, err)
			reference, _, err = core.AssembleBlock(engine, chain, local.header, local.state, body(local), local.receipts, local.bal)
			require.NoError(t, err)
			env.discard()
			local.discard()
			require.Equal(t, reference.Root(), unsigned.Root())
			require.Equal(t, reference.ReceiptHash(), unsigned.ReceiptHash())
			for _, sc := range env.sidecars {
				sc.BlockNumber = header.Number
			}
			submit := func(txs types.Transactions) (*buildertypes.BidBlock, error) {
				bb := &buildertypes.BidBlock{Header: unsigned.Header(), Sidecars: env.sidecars}
				bb.Header.TxHash = types.DeriveSha(txs, trie.NewStackTrie(nil))
				for _, item := range txs {
					raw, err := item.MarshalBinary()
					require.NoError(t, err)
					bb.Transactions = append(bb.Transactions, raw)
				}
				if list := unsigned.AccessList(); list != nil {
					bb.BlockAccessList, err = rlp.EncodeToBytes(list)
					require.NoError(t, err)
				}
				sig, err := crypto.Sign(bb.Hash().Bytes(), builder)
				require.NoError(t, err)
				var returned common.Hash
				err = client.CallContext(t.Context(), &returned, "mev_sendBidBlock", &buildertypes.BidBlockArgs{BidBlock: bb, Signature: sig})
				if err == nil {
					require.Equal(t, bb.Hash(), returned)
				}
				return bb, err
			}
			// A structurally valid but prohibited envelope must not be cached or signed.
			if n == 4 || n == 5 || n == 10 {
				bad := *inner
				bad.Frames = types.CopyFrames(inner.Frames)
				want := core.ErrFrameTxBlacklisted
				if n == 4 {
					bad.Frames[3].Target = &types.NanoBlackList[0]
				} else {
					bad.BlobVersionedHashes = []common.Hash{{1}}
					want = types.ErrFrameTxBlobsNotSupported
				}
				invalid := slices.Clone(unsigned.Transactions())
				invalid[0] = signFrame(&bad, user)
				before := systemSigns.Load()
				_, err = submit(invalid)
				require.ErrorContains(t, err, want.Error())
				require.Nil(t, sim.GetBestBidBlock(parent.Hash()))
				if n != 4 {
					require.True(t, eip4844.IsBlobEligibleBlock(&cfg, n, header.Time))
					require.Equal(t, n == 10, cfg.IsAmsterdam(header.Number, header.Time))
					prohibited = invalid[0]
					check := build()
					_, err = w.commitTransaction(check, prohibited)
					require.ErrorIs(t, err, want)
					require.Empty(t, check.txs)
					check.discard()

					// Place the signed envelope in the bid itself and separately in
					// the appended payment. Both calls must reach simulation.
					for _, asPayment := range []bool{false, true} {
						first, last := prohibited, pay
						if asPayment {
							bad.Sender, bad.Nonce = payer, payNonce
							copy(bad.Frames[0].Data[12:32], payer[:])
							bad.Frames[3].Target = &producer
							first, last = tx, signFrame(&bad, sentry)
						}
						firstBytes, err := first.MarshalBinary()
						require.NoError(t, err)
						lastBytes, err := last.MarshalBinary()
						require.NoError(t, err)
						raw := &buildertypes.RawBid{BlockNumber: n, ParentHash: parent.Hash(), Txs: []hexutil.Bytes{firstBytes}, GasUsed: env.receipts[0].GasUsed, GasFee: reward, BuilderFee: common.Big1}
						sig, err := crypto.Sign(raw.Hash().Bytes(), otherBuilder)
						require.NoError(t, err)
						args := &buildertypes.BidArgs{RawBid: raw, Signature: sig, PayBidTx: lastBytes, PayBidTxGasUsed: env.receipts[len(items)-1].GasUsed}
						var got common.Hash
						require.NoError(t, client.CallContext(t.Context(), &got, "mev_sendBid", args))
						require.Equal(t, raw.Hash(), got)
						select {
						case issue := <-issues:
							require.Equal(t, got, issue.BidHash)
							require.Equal(t, want.Error(), issue.Message)
							t.Logf("slot #%d SendBid payment=%t rejected: %s", n, asPayment, issue.Message)
						case <-time.After(time.Second):
							t.Fatal("missing bid rejection")
						}
						require.Nil(t, sim.GetBestBid(parent.Hash()))
					}
				}
				require.Equal(t, before, systemSigns.Load())
			}
			bb, err := submit(unsigned.Transactions())
			if n == 3 || n == 6 {
				require.ErrorContains(t, err, "activation block")
				require.Nil(t, sim.GetBestBidBlock(parent.Hash()))
				sim.pendingMu.RLock()
				used := len(sim.pending[n][producer])
				sim.pendingMu.RUnlock()
				require.Zero(t, used)
				t.Logf("slot #%d full bid rejected before quota", n)
			} else {
				require.NoError(t, err)
				require.Equal(t, bb.Hash(), sim.GetBestBidBlock(parent.Hash()).Hash())
				t.Logf("slot #%d SendBidBlock accepted %v", n, bb.Hash())
				expected = buildertypes.BlockMevInfoVersionBidBlock
			}
			if n == 3 || n == 6 || n == 7 {
				raw := &buildertypes.RawBid{BlockNumber: n, ParentHash: parent.Hash(), Txs: bb.Transactions[:1], UnRevertible: []common.Hash{tx.Hash()}, GasUsed: env.receipts[0].GasUsed, GasFee: reward, BuilderFee: common.Big1}
				sig, err := crypto.Sign(raw.Hash().Bytes(), builder)
				require.NoError(t, err)
				args := &buildertypes.BidArgs{RawBid: raw, Signature: sig, PayBidTx: bb.Transactions[1], PayBidTxGasUsed: env.receipts[1].GasUsed}
				if n == 3 {
					require.Less(t, uint64(time.Now().Unix()), p)
					stale := types.CopyHeader(header)
					stale.Time = parent.Time
					require.NoError(t, sim.AddBidBlock(parent.Hash(), &buildertypes.DecodedBidBlock{Header: stale, GasFee: big.NewInt(params.Ether)}))
					require.Nil(t, w.cachedBidBlock(parent, header))
				}
				var got common.Hash
				require.NoError(t, client.CallContext(t.Context(), &got, "mev_sendBid", args))
				t.Logf("slot #%d SendBid queued %v", n, got)
				require.Equal(t, raw.Hash(), got)
				var simulated *BidRuntime
				require.Eventually(t, func() bool {
					sim.simBidMu.RLock()
					defer sim.simBidMu.RUnlock()
					if list := sim.bidsToSim[n]; len(list) > 0 {
						simulated = list[0]
						return true
					}
					return false
				}, time.Second, time.Millisecond)
				select {
				case <-simulated.finished:
				case <-time.After(time.Second):
					t.Fatal("simulation did not finish")
				}
				if n != 6 {
					require.Same(t, simulated, sim.GetBestBid(parent.Hash()))
					require.Equal(t, reward, simulated.packedBlockReward)
					require.Equal(t, pay.Hash(), simulated.env.txs[1].Hash())
					t.Logf("slot #%d simulation won, reward=%v payBid=%v", n, reward, pay.Hash())
					expected = buildertypes.BlockMevInfoVersionBid
				} else {
					require.Nil(t, sim.GetBestBid(parent.Hash()))
				}
			}
		}
		w.commitWork(nil, time.Now().Unix())
		var candidate *types.Block
		select {
		case work := <-w.taskCh:
			candidate = work.block
		default:
			t.Fatalf("no candidate for #%d", n)
		}
		source, signer, ok := buildertypes.DecodeBlockMevInfo(*candidate.Header().RequestsHash)
		require.Equal(t, expected, source)
		require.Equal(t, expected != 0, ok)
		if expected != 0 {
			require.Equal(t, producer, signer)
			require.Equal(t, reference.Root(), candidate.Root())
			require.Equal(t, reference.ReceiptHash(), candidate.ReceiptHash())
			require.Equal(t, reference.TxHash(), candidate.TxHash())
			require.Equal(t, reference.GasUsed(), candidate.GasUsed())
			require.Equal(t, reference.Header().BlockAccessListHash, candidate.Header().BlockAccessListHash)
			tailIndex := 2
			if blob != nil {
				tailIndex++
				require.Len(t, candidate.Sidecars(), 1)
				require.Equal(t, uint64(1), candidate.Sidecars()[0].TxIndex)
				require.Equal(t, blob.Hash(), candidate.Sidecars()[0].TxHash)
				require.Equal(t, eip4844.MaxBlobGasPerBlock(&cfg, candidate.Time()), *candidate.BlobGasUsed())
			}
			require.Len(t, candidate.Transactions(), tailIndex+1)
			tail := candidate.Transactions()[tailIndex]
			system, err := engine.IsSystemTransaction(tail, candidate.Header())
			require.NoError(t, err)
			require.True(t, system)
			require.Equal(t, reward, tail.Value())
			require.Equal(t, reference.Transactions()[tailIndex-1].Hash(), candidate.Transactions()[tailIndex-1].Hash())
			userNonce++
			payNonce++
		} else if n == 6 {
			require.Empty(t, candidate.Transactions())
		}
		// Check the unsealed header first, so an invalid signature cannot
		// mask a fork-specific error in the BAL or slot fields.
		switch n {
		case 5:
			h := candidate.Header()
			require.NoError(t, engine.VerifyUnsealedHeader(chain, h, nil))
			h.BlockAccessListHash = new(common.Hash)
			require.ErrorContains(t, engine.VerifyUnsealedHeader(chain, h, nil), "invalid BlockAccessListHash")
			h.BlockAccessListHash, h.SlotNumber = nil, &n
			require.ErrorContains(t, engine.VerifyUnsealedHeader(chain, h, nil), "invalid SlotNumber")
		case 6:
			h := candidate.Header()
			require.NoError(t, engine.VerifyUnsealedHeader(chain, h, nil))
			require.Equal(t, n, *h.SlotNumber)
			h.BlockAccessListHash = nil
			require.ErrorContains(t, engine.VerifyUnsealedHeader(chain, h, nil), "nil BlockAccessListHash")
			h.BlockAccessListHash, h.SlotNumber = candidate.Header().BlockAccessListHash, nil
			require.ErrorContains(t, engine.VerifyUnsealedHeader(chain, h, nil), "nil SlotNumber")
			h.SlotNumber = new(uint64)
			require.ErrorContains(t, engine.VerifyUnsealedHeader(chain, h, nil), "invalid SlotNumber")
		}
		result := make(chan *types.Block, 1)
		require.NoError(t, engine.Seal(chain, candidate, result, t.Context().Done()))
		var sealed *types.Block
		select {
		case sealed = <-result:
		case <-time.After(10 * time.Second):
			t.Fatal("seal timeout")
		}
		// Build an offline invalid sibling with a matching transaction root and
		// Parlia signature. Import must reject its frame before state execution.
		if prohibited != nil {
			body := sealed.Body()
			body.Transactions = slices.Clone(body.Transactions)
			body.Transactions[0] = prohibited
			h := sealed.Header()
			h.TxHash = types.DeriveSha(types.Transactions(body.Transactions), trie.NewStackTrie(nil))
			signature, err := crypto.Sign(crypto.Keccak256(parlia.ParliaRLP(h, cfg.ChainID)), vk)
			require.NoError(t, err)
			copy(h.Extra[len(h.Extra)-crypto.SignatureLength:], signature)
			// WithSeal writes the block identity into each sidecar.
			sc := *sealed.Sidecars()[0]
			sibling := sealed.WithBody(*body).WithSidecars(types.BlobSidecars{&sc}).WithSeal(h)
			_, err = chain.InsertChain(types.Blocks{sibling})
			require.ErrorIs(t, err, types.ErrFrameTxBlobsNotSupported)
			require.Equal(t, parent.Hash(), chain.CurrentBlock().Hash())
		}
		_, err = chain.InsertChain(types.Blocks{sealed})
		require.NoError(t, err)
		require.Equal(t, sealed.Hash(), chain.CurrentBlock().Hash())
		if n < 3 {
			require.Zero(t, installed.Load())
		} else {
			require.Equal(t, int64(1), installed.Load())
		}
		state, err := chain.StateAt(sealed.Root(), sealed.Number(), sealed.Time())
		require.NoError(t, err)
		require.Equal(t, userNonce, state.GetNonce(sender))
		require.Equal(t, payNonce, state.GetNonce(payer))
		require.Equal(t, payNonce, state.GetBalance(producer).Uint64())
		if n >= 3 {
			require.Equal(t, params.FrameTxExpiryVerifierCode, state.GetCode(params.FrameTxExpiryVerifier))
			require.Equal(t, uint64(9), state.GetBalance(params.FrameTxExpiryVerifier).Uint64())
		}
		if expected != 0 && n >= 3 {
			receipts := chain.GetReceiptsByHash(sealed.Hash())
			require.Len(t, receipts, len(reference.Transactions()))
			if blob != nil {
				require.Zero(t, receipts[0].BlobGasUsed)
				require.Equal(t, *sealed.BlobGasUsed(), receipts[1].BlobGasUsed)
				t.Logf("slot #%d frame followed by %d blobs, seventh blob rejected by both bid paths", n, len(blob.BlobHashes()))
			}
			require.Len(t, receipts[0].FrameReceipts, 4)
			require.Equal(t, types.ReceiptStatusSuccessful, receipts[0].FrameReceipts[1].Status)
		}
		t.Logf("import #%d source=%d validator=%s txs=%d gas=%d root=%v receipts=%v", n, source, val, len(sealed.Transactions()), sealed.GasUsed(), sealed.Root(), sealed.ReceiptHash())
	}
}
