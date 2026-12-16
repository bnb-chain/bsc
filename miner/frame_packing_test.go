package miner

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/paymentlane"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/txorder"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestFramePacking(t *testing.T) {
	for _, name := range []string{"PtolemyII", "Amsterdam"} {
		t.Run(name, func(t *testing.T) {
			w, cfg, parent, header, key := laneMinerChain(t, false)
			w.config = &minerconfig.Config{}
			w.prefetcher = core.NewStatePrefetcher(cfg, w.chain.HeadChain())
			p := parent.Time
			cfg.PtolemyTime, cfg.PtolemyIITime = &p, &p
			a := name == "Amsterdam"
			if a {
				cfg.AmsterdamTime = &header.Time
				slot := header.Number.Uint64()
				header.SlotNumber = &slot
			}
			env, err := w.makeEnv(parent, header, common.Address{}, nil, false)
			require.NoError(t, err)
			defer env.discard()
			require.True(t, env.lane.On())
			rules := env.evm.GetRules()
			require.Equal(t, a, rules.IsAmsterdam)
			sender := crypto.PubkeyToAddress(key.PublicKey)
			delegate := common.HexToAddress("0x12345678")
			state := uint64(0)
			if a {
				state = 35190
			}
			makeTx := func(target *common.Address, blob, bad bool) *types.Transaction {
				verifier := params.Secp256k1VerifierAddress
				proof := make([]byte, 129)
				copy(proof[12:32], sender[:])
				inner := &types.FrameTx{ChainID: uint256.MustFromBig(cfg.ChainID), Sender: sender,
					Frames: []types.Frame{
						{Mode: types.ModeProof, Target: &verifier, GasLimits: types.Limits{Execution: 4000}, Data: proof, Value: new(uint256.Int)},
						{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 100}, Value: new(uint256.Int)},
						{Mode: types.ModeSender, Target: target, GasLimits: types.Limits{Execution: 40000, State: state}, Data: append([]byte{0xca, 0x5e, 0xb5, 0xe1}, delegate[:]...), Value: new(uint256.Int)},
					},
					Fees: types.Fees{MaxFee: uint256.NewInt(1e15), MaxPriorityFeePerGas: uint256.NewInt(1e9)},
				}
				if blob {
					inner.BlobVersionedHashes = []common.Hash{{1}}
				}
				hash := env.signer.Hash(types.NewTx(inner))
				sig, err := crypto.Sign(hash[:], key)
				require.NoError(t, err)
				proof[64] = sig[64]
				copy(proof[65:], sig[:64])
				if bad {
					proof[67] ^= 1
				}
				return types.NewTx(inner)
			}
			require.False(t, env.admitsTransaction(makeTx(&types.NanoBlackList[0], false, false)))
			require.False(t, env.admitsTransaction(makeTx(nil, true, false)))
			tx := makeTx(nil, false, false)
			require.Equal(t, paymentlane.GeneralLane, env.lane.Classify(tx))
			q, err := tx.FrameGasQuote(rules, nil)
			require.NoError(t, err)
			env.lane.Budget.PaymentLaneQuota = 10
			exact := max(q.Execution, q.State) + 10
			env.gasPool = core.NewGasPool(exact - 1)
			require.False(t, env.admitsTransaction(tx))
			env.gasPool = core.NewGasPool(exact)
			if a {
				require.NoError(t, env.gasPool.ReserveGasAmsterdam(0, exact-q.State-10))
				require.False(t, env.lane.Admits(env.gasPool, paymentlane.GeneralLane, q.MaxGas))
			}
			require.True(t, env.admitsTransaction(tx))
			before := env.gasPool.Snapshot()
			balHash := env.bal.ToEncodingObj().Hash()
			bad := makeTx(nil, false, true)
			env.state.SetTxContext(bad.Hash(), 0, 1)
			_, err = w.commitTransaction(env, bad)
			require.ErrorIs(t, err, core.ErrFrameTxInvalidExecution)
			require.Equal(t, before, env.gasPool)
			require.Equal(t, balHash, env.bal.ToEncodingObj().Hash())
			require.Empty(t, env.receipts)
			require.Empty(t, env.state.Logs())
			require.Zero(t, env.state.GetNonce(sender))
			require.Equal(t, paymentlane.Budget{PaymentLaneQuota: 10}, env.lane.Budget)
			lazy := &txpool.LazyTransaction{Tx: tx, Hash: tx.Hash(), Gas: q.MaxGas, Frame: true, GasTipCap: uint256.NewInt(1e9), GasFeeCap: uint256.NewInt(2e9)}
			accounts := map[common.Address][]*txpool.LazyTransaction{sender: {lazy}}
			plain := txorder.NewTransactionsByPriceAndNonce(env.signer, accounts, header.BaseFee)
			blobs := txorder.NewTransactionsByPriceAndNonce(env.signer, nil, header.BaseFee)
			err = w.commitTransactions(env, plain, blobs, nil, nil)
			if err != errBlockInterruptedByOutOfGas {
				require.NoError(t, err)
			}
			require.Len(t, env.receipts, 1)
			require.Equal(t, types.AddressToEIP7851Delegation(delegate), env.state.GetCode(sender))
			require.Zero(t, env.blobs)
			require.Equal(t, paymentlane.Budget{PaymentLaneQuota: 10}, env.lane.Budget)
			// The next ordinary transaction must use the post-migration state.
			ordinary, err := types.SignTx(types.NewTransaction(1, delegate, common.Big0, 50_000, common.Big0, nil), env.signer, key)
			require.NoError(t, err)
			env.state.SetTxContext(ordinary.Hash(), 1, 2)
			_, err = w.commitTransaction(env, ordinary)
			require.ErrorIs(t, err, core.ErrSenderNoEOA)
			require.Len(t, env.receipts, 1)
		})
	}
}

func TestSealedFrameLogs(t *testing.T) {
	original := common.Hash{1}
	logs := []*types.Log{{BlockHash: original, Index: 7}, {BlockHash: original, Index: 8}, {BlockHash: original, Index: 9}}
	task := types.Receipt{Type: types.FrameTxType, Logs: logs, FrameReceipts: []types.FrameReceipt{
		{Logs: logs[:1]}, {Logs: []*types.Log{}}, {Logs: logs[1:]},
	}}
	first, second := task, task
	setSealedLogs(&first, common.Hash{2})
	setSealedLogs(&second, common.Hash{3})
	for i, r := range []*types.Receipt{&task, &first, &second} {
		require.Same(t, r.Logs[0], r.FrameReceipts[0].Logs[0])
		require.Empty(t, r.FrameReceipts[1].Logs)
		require.Same(t, r.Logs[1], r.FrameReceipts[2].Logs[0])
		require.Same(t, r.Logs[2], r.FrameReceipts[2].Logs[1])
		for j, l := range r.Logs {
			require.Equal(t, common.Hash{byte(i + 1)}, l.BlockHash)
			require.Equal(t, uint(7+j), l.Index)
		}
	}
}
