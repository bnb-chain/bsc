// Copyright 2026 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package core

import (
	"context"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core/paymentlane"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestFrameImportBody(t *testing.T) {
	cfg, g, _ := laneGenesis(t, laneTestGasLimit)
	p := uint64(25)
	cfg.PtolemyIITime = &p
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	bc, err := NewBlockChain(db, g, ethash.NewFullFaker(), nil)
	require.NoError(t, err)
	defer bc.Stop()

	payload := precheckPayload(types.Limits{Execution: 1000})
	payload.ChainID = uint256.MustFromBig(cfg.ChainID)
	check := func(timestamp uint64) error {
		header := &types.Header{ParentHash: bc.Genesis().Hash(), Number: common.Big1, Time: timestamp, GasLimit: g.GasLimit}
		block := types.NewBlock(header, &types.Body{Transactions: types.Transactions{types.NewTx(payload)}}, nil, trie.NewStackTrie(nil))
		return bc.validator.ValidateBody(block)
	}
	require.ErrorIs(t, check(p-1), types.ErrTxTypeNotSupported)
	require.NoError(t, check(p))
	payload.BlobVersionedHashes = []common.Hash{{1}}
	require.ErrorIs(t, check(p), types.ErrFrameTxBlobsNotSupported)
	payload.BlobVersionedHashes = nil
	payload.Frames[0].Flags = 8
	require.ErrorIs(t, check(p), types.ErrFrameTxInvalidFormat)
}

// The execution and state reservations each fit this block, but their sum
// does not. Rechecking a frame as a conventional transaction during the
// parallel gather would reject the same block that serial execution accepts.
func TestFrameImportAmsterdam(t *testing.T) {
	cfg, g, key := laneGenesis(t, 200_000)
	p, a := uint64(25), uint64(35)
	cfg.PtolemyIITime, cfg.AmsterdamTime = &p, &a
	engine := struct{ consensus.Engine }{&mockParlia{Engine: ethash.NewFullFaker()}}
	signer := types.LatestSigner(cfg)
	to := common.Address{0x43}
	proof := make([]byte, 129)
	copy(proof[12:32], key.addr[:])
	payload := &types.FrameTx{
		ChainID: uint256.MustFromBig(cfg.ChainID),
		Sender:  key.addr,
		Nonce:   1,
		Fees:    types.Fees{MaxFee: uint256.NewInt(1e18), MaxPriorityFeePerGas: uint256.NewInt(3)},
		Frames: []types.Frame{
			{Mode: types.ModeProof, Target: &params.Secp256k1VerifierAddress, Data: proof, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 4000}},
			{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 100}},
			{Mode: types.ModeSender, Target: &to, Value: uint256.NewInt(1), GasLimits: types.Limits{Execution: 45_000, State: 183_600}},
		},
	}
	sign := func() *types.Transaction {
		t.Helper()
		h := signer.Hash(types.NewTx(payload))
		sig, err := crypto.Sign(h[:], key.priv)
		require.NoError(t, err)
		proof[64] = sig[64]
		copy(proof[65:], sig[:64])
		return types.NewTx(payload)
	}
	tx := sign()
	require.Greater(t, tx.Gas(), g.GasLimit)

	// Even a permissive PoSA engine cannot upgrade a frame envelope into
	// a system transaction. A listed frame target confers no lane priority.
	oracle := systemTxOracle(posaFaker{system: map[common.Hash]struct{}{tx.Hash(): {}}}, &types.Header{Coinbase: key.addr})
	require.False(t, oracle(tx))
	classifier := paymentlane.NewClassifier(oracle, liveState{}, map[common.Address]struct{}{to: {}})
	require.Equal(t, paymentlane.GeneralLane, classifier.Classify(tx))

	ordinary := key.sign(t, signer, 0, key.addr, common.Big0, 60_000, nil)
	_, blocks, receipts := GenerateChainWithGenesis(g, engine, 4, func(i int, b *BlockGen) {
		if i == 3 {
			b.AddTx(ordinary)
			b.AddTx(tx)
		}
	})
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	bc, err := NewBlockChain(db, g, engine, nil)
	require.NoError(t, err)
	defer bc.Stop()
	_, err = bc.InsertChain(blocks[:3])
	require.NoError(t, err)
	block := blocks[3]
	require.NoError(t, bc.validator.ValidateBody(block))

	// A worker with a fresh local pool can run this transaction, but
	// after the ordinary transaction its execution reservation no longer fits.
	payload.Frames[2].GasLimits.Execution = 172_000
	large := sign()
	quote, err := large.FrameGasQuote(cfg.Rules(block.Number(), false, block.Time()), nil)
	require.NoError(t, err)
	require.LessOrEqual(t, quote.Execution, g.GasLimit)
	require.Greater(t, quote.Execution+receipts[3][0].GasUsed, g.GasLimit)
	oversized := block.WithBody(types.Body{Transactions: types.Transactions{ordinary, large}})
	payload.Frames[2].GasLimits.Execution = 45_000
	copy(proof, tx.Frames()[0].Data)
	proof[65] ^= 1
	invalid := block.WithBody(types.Body{Transactions: types.Transactions{ordinary, types.NewTx(payload)}})
	payload.Frames[2].Target = &types.NanoBlackList[0]
	blocked := block.WithBody(types.Body{Transactions: types.Transactions{ordinary, sign()}})
	for _, serial := range []bool{true, false} {
		require.Equal(t, !serial, supportsParallelExecution(block, cfg, false, false, serial))
		replay := func(candidate *types.Block) error {
			state, err := bc.State()
			require.NoError(t, err)
			result, err := NewStateProcessor(bc.hc).Process(context.Background(), candidate, state, nil, nil, vm.Config{DisableParallelExecution: serial}, nil)
			if err != nil {
				return err
			}
			require.NoError(t, bc.validator.ValidateState(candidate, state, result, false))
			require.Equal(t, uint64(2), state.GetNonce(key.addr))
			require.Equal(t, uint64(1), state.GetBalance(to).Uint64())
			require.Len(t, result.Receipts, 2)
			require.Equal(t, &key.addr, result.Receipts[1].Payer)
			require.Equal(t, types.ReceiptStatusSuccessful, result.Receipts[1].Status)
			require.Len(t, result.Receipts[1].FrameReceipts, 3)
			return nil
		}
		require.NoError(t, replay(block))
		require.ErrorIs(t, replay(oversized), ErrGasLimitReached)
		require.ErrorIs(t, replay(invalid), ErrFrameTxInvalidExecution)
		require.ErrorIs(t, replay(blocked), ErrFrameTxBlacklisted)
	}
}
