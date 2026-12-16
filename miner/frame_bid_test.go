// Copyright 2026 The go-ethereum Authors
// This file is part of the go-ethereum library.

package miner

import (
	"context"
	"encoding/binary"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	buildertypes "github.com/ethereum/go-ethereum/core/types/builder"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/miner/builderclient"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestFrameBidActivation(t *testing.T) {
	w, cfg, parent, header, key := laneMinerChain(t, false)
	cfg.PtolemyTime, cfg.PtolemyIITime = &parent.Time, &header.Time
	enabled := true
	w.config = &minerconfig.Config{Mev: minerconfig.MevConfig{Enabled: &enabled, BidBlockEnabled: &enabled}}
	w.permMgr = NewBidBlockPermissionManager("")
	w.engine = parlia.New(cfg, rawdb.NewMemoryDatabase(), nil, common.Hash{})
	defer w.engine.Close()
	w.running.Store(true)

	builder := crypto.PubkeyToAddress(key.PublicKey)
	cached := &buildertypes.DecodedBidBlock{Header: header}
	sim := &bidSimulator{
		chain: w.chain, chainConfig: cfg, builders: map[common.Address]*builderclient.Client{builder: nil},
		pending: make(map[uint64]map[common.Address]map[common.Hash]struct{}), maxBidsPerBuilder: 2,
		bidBlockBuilders: make(map[common.Address]struct{}),
		bestBidBlock:     map[common.Hash]*buildertypes.DecodedBidBlock{parent.Hash(): cached},
	}
	w.bidFetcher = sim
	m := &Miner{worker: w, bidSimulator: sim}
	args := &buildertypes.BidBlockArgs{BidBlock: &buildertypes.BidBlock{Header: header, Transactions: []hexutil.Bytes{{1}}}}
	sig, err := crypto.Sign(args.BidBlock.Hash().Bytes(), key)
	require.NoError(t, err)
	args.Signature = sig
	_, err = m.SendBidBlock(context.Background(), args)
	require.ErrorContains(t, err, "activation block")
	require.Empty(t, sim.pending)
	require.Nil(t, w.cachedBidBlock(parent, header))
	_, err = w.prepareBidBlockTask(cached, time.Now())
	require.ErrorContains(t, err, "activation block")

	before := types.CopyHeader(header)
	before.Time--
	require.False(t, sameBidFork(cfg, before, header))
	require.Nil(t, w.cachedBidBlock(parent, before))
	cached.Header = before
	require.Same(t, cached, w.cachedBidBlock(parent, before))

	// A normal block after P can use a BidBlock again. Amsterdam still
	// disables both forms of bid at its own activation.
	cfg.PtolemyIITime = &parent.Time
	cached.Header = header
	require.Same(t, cached, w.cachedBidBlock(parent, header))
	cfg.AmsterdamTime = &header.Time
	require.False(t, sameBidFork(cfg, before, header))
	_, err = m.SendBidBlock(context.Background(), args)
	require.ErrorContains(t, err, "Amsterdam activation block")
	require.Empty(t, sim.pending)
	_, err = w.prepareBidBlockTask(cached, time.Now())
	require.ErrorContains(t, err, "activation block")
	cfg.AmsterdamTime = &parent.Time
	require.Same(t, cached, w.cachedBidBlock(parent, header))
	cached.Header = types.CopyHeader(header)
	cached.Header.ParentHash = common.Hash{1}
	require.Nil(t, w.cachedBidBlock(parent, header))
	_, err = w.prepareBidBlockTask(cached, time.Now())
	require.ErrorContains(t, err, "stale")
}

func TestFrameBidCandidate(t *testing.T) {
	_, cfg, parent, header, _ := laneMinerChain(t, false)
	cfg.PtolemyTime, cfg.PtolemyIITime = &parent.Time, &header.Time
	inner := &types.FrameTx{ChainID: uint256.MustFromBig(cfg.ChainID),
		Frames: []types.Frame{{Mode: types.ModeDefault, GasLimits: types.Limits{Execution: 40000}, Value: new(uint256.Int)}},
		Fees:   types.Fees{MaxFee: uint256.NewInt(100001), MaxPriorityFeePerGas: uint256.NewInt(100)},
	}
	raw, err := types.NewTx(inner).MarshalBinary()
	require.NoError(t, err)
	// Force the provisional signer to the other side of the activation.
	provisional := types.MakeSigner(cfg, parent.Number, parent.Time)
	args := &buildertypes.BidArgs{RawBid: &buildertypes.RawBid{Txs: []hexutil.Bytes{raw}}, PayBidTx: raw}
	bid, err := args.ToBid(common.Address{}, provisional)
	require.NoError(t, err)
	require.Len(t, bid.Txs, 2)
	sim := &bidSimulator{chainConfig: cfg}
	require.NoError(t, sim.checkIfBidExceedsTxGasLimit(bid, parent))
	_, err = validateBidFrames(cfg, parent, bid.Txs, parent.GasLimit)
	require.ErrorIs(t, err, types.ErrTxTypeNotSupported)
	payment, err := validateBidFrames(cfg, header, bid.Txs, header.GasLimit)
	require.NoError(t, err)
	rules := cfg.Rules(header.Number, false, header.Time)
	quote, err := bid.Txs[1].FrameGasQuote(rules, nil)
	require.NoError(t, err)
	require.Equal(t, types.Limits{Execution: quote.MaxGas}, payment)
	_, err = validateBidFrames(cfg, header, bid.Txs, payment.Execution-1)
	require.ErrorIs(t, err, core.ErrGasLimitReached)
	fee, err := frameBidGasFee(bid.Txs[0], params.TxGas, rules, big.NewInt(1))
	require.NoError(t, err)
	require.Equal(t, inner.Fees.MaxFee.ToBig(), fee)

	inner.BlobVersionedHashes = []common.Hash{{1}}
	bid.Txs[1] = types.NewTx(inner)
	_, err = validateBidFrames(cfg, header, bid.Txs, header.GasLimit)
	require.ErrorIs(t, err, types.ErrFrameTxBlobsNotSupported)
	inner.BlobVersionedHashes = nil
	inner.Frames[0].Target = &types.NanoBlackList[0]
	bid.Txs[1] = types.NewTx(inner)
	_, err = validateBidFrames(cfg, header, bid.Txs, header.GasLimit)
	require.ErrorIs(t, err, core.ErrFrameTxBlacklisted)
	inner.Frames[0].Target = nil
	inner.Frames[0].GasLimits.State = 50000
	bid.Txs[1] = types.NewTx(inner)
	_, err = validateBidFrames(cfg, header, bid.Txs, header.GasLimit)
	require.ErrorIs(t, err, types.ErrFrameTxInvalidFormat)
	cfg.AmsterdamTime = &parent.Time
	payment, err = validateBidFrames(cfg, header, bid.Txs, header.GasLimit)
	require.NoError(t, err)
	require.Equal(t, uint64(50000), payment.State)
	_, err = validateBidFrames(cfg, header, bid.Txs, max(payment.Execution, payment.State))
	require.NoError(t, err)
	inner.ChainID = uint256.NewInt(12345678)
	bid.Txs[1] = types.NewTx(inner)
	_, err = validateBidFrames(cfg, header, bid.Txs, header.GasLimit)
	require.ErrorIs(t, err, types.ErrInvalidChainId)
}

func TestFrameBidSimulation(t *testing.T) {
	w, cfg, parent, header, key := laneMinerChain(t, false)
	cfg.PtolemyTime, cfg.PtolemyIITime = &parent.Time, &header.Time
	w.config = &minerconfig.Config{GasCeil: header.GasLimit}
	sender := crypto.PubkeyToAddress(key.PublicKey)
	delegate := common.HexToAddress("0x12345678")
	for _, tc := range []struct {
		name     string
		budget   uint64
		required bool
	}{
		{"migration", 40000, true},
		{"partial failure", 1, false},
		{"unrevertible", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, err := w.prepareWork(&generateParams{parentHash: parent.Hash(), timestamp: header.Time}, false)
			require.NoError(t, err)
			defer env.discard()
			require.Equal(t, params.FrameTxExpiryVerifierCode, env.state.GetCode(params.FrameTxExpiryVerifier))
			proof := make([]byte, 129)
			copy(proof[12:32], sender[:])
			inner := &types.FrameTx{ChainID: uint256.MustFromBig(cfg.ChainID), Sender: sender,
				Frames: []types.Frame{
					{Mode: types.ModeProof, Target: &params.Secp256k1VerifierAddress, GasLimits: types.Limits{Execution: 4000}, Data: proof, Value: new(uint256.Int)},
					{Mode: types.ModeVerify, Target: &params.FrameTxExpiryVerifier, GasLimits: types.Limits{Execution: 10000}, Data: binary.BigEndian.AppendUint64(nil, header.Time), Value: new(uint256.Int)},
					{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 100}, Value: new(uint256.Int)},
					{Mode: types.ModeSender, GasLimits: types.Limits{Execution: tc.budget}, Data: append([]byte{0xca, 0x5e, 0xb5, 0xe1}, delegate[:]...), Value: new(uint256.Int)},
				},
				Fees: types.Fees{MaxFee: uint256.NewInt(1e15), MaxPriorityFeePerGas: uint256.NewInt(1e9)},
			}
			hash := env.signer.Hash(types.NewTx(inner))
			sig, err := crypto.Sign(hash[:], key)
			require.NoError(t, err)
			proof[64] = sig[64]
			copy(proof[65:], sig[:64])
			runtime := &BidRuntime{env: env}
			tx := types.NewTx(inner)
			err = runtime.commitTransaction(w.chain, cfg, tx, tc.required)
			if tc.budget == 1 && tc.required {
				require.ErrorContains(t, err, "no revertible transaction failed")
				require.Empty(t, env.receipts)
				return
			}
			require.NoError(t, err)
			require.Len(t, env.receipts, 1)
			require.Equal(t, env.receipts[0].GasUsed, env.gasPool.Used())
			require.Equal(t, uint64(1), env.state.GetNonce(sender))
			if tc.budget == 1 {
				require.Equal(t, types.ReceiptStatusFailed, env.receipts[0].Status)
				require.Empty(t, env.state.GetCode(sender))
				return
			}
			require.Equal(t, types.AddressToEIP7851Delegation(delegate), env.state.GetCode(sender))
			ordinary, err := types.SignTx(types.NewTransaction(1, delegate, common.Big0, 50000, common.Big0, nil), env.signer, key)
			require.NoError(t, err)
			require.ErrorIs(t, runtime.commitTransaction(w.chain, cfg, ordinary, false), core.ErrSenderNoEOA)
		})
	}
}
