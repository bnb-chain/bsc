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

package ethapi

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/paymentlane"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/systemcontracts/jenner"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/framepool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// Skip Ethash's extra mining reward. BSC accounts for rewards in system transactions.
type frameRPCEngine struct{ consensus.Engine }

func (frameRPCEngine) Finalize(consensus.ChainHeaderReader, *types.Header, vm.StateDB, *types.Body, *[]*types.Receipt, *[]*types.Transaction, *uint64, *tracing.Hooks) error {
	return nil
}

type frameRPCBackend struct {
	*testBackend
	pool  *framepool.FramePool
	calls int
}

func (b *frameRPCBackend) RPCTxFeeCap() float64 { return 1 }
func (b *frameRPCBackend) SendTx(ctx context.Context, tx *types.Transaction) error {
	b.calls++
	return b.pool.Add([]*types.Transaction{tx}, true)[0]
}
func (b *frameRPCBackend) GetPoolTransaction(hash common.Hash) *types.Transaction {
	return b.pool.Get(hash)
}

// Exercise raw submission, pending and mined lookups on the same sponsored
// transaction. Its last frame reverts but its earlier transfer survives.
func TestFrameRPC(t *testing.T) {
	for _, name := range []string{"PtolemyII", "Amsterdam"} {
		t.Run(name, func(t *testing.T) {
			cfg := *params.ParliaTestChainConfig
			zero := new(uint64)
			cfg.HaberTime, cfg.HaberFixTime, cfg.BohrTime, cfg.PascalTime, cfg.PragueTime = zero, zero, zero, zero, zero
			cfg.LorentzTime, cfg.MaxwellTime, cfg.FermiTime, cfg.OsakaTime = zero, zero, zero, zero
			cfg.MendelTime, cfg.PasteurTime, cfg.JennerTime, cfg.PtolemyIITime = zero, zero, zero, zero
			cfg.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
			var stateGas uint64
			if name == "Amsterdam" {
				cfg.AmsterdamTime = new(uint64)
				*cfg.AmsterdamTime = 1
				stateGas = params.AccountCreationSize * params.CostPerStateByte
			}
			key, err := crypto.GenerateKey()
			require.NoError(t, err)
			sender := crypto.PubkeyToAddress(key.PublicKey)
			payer, recipient, revert := common.Address{0xac}, common.Address{0x42}, common.Address{0x43}
			gspec := &core.Genesis{
				Config: &cfg, Timestamp: 1, GasLimit: 55_000_000,
				Alloc: types.GenesisAlloc{
					sender:                      {Balance: big.NewInt(1000)},
					paymentlane.ContractAddress: {Code: common.FromHex(strings.TrimSpace(jenner.RialtoPaymentLaneContract)), Balance: new(big.Int)},
					payer:                       {Code: program.New().Push(types.ApprovePayment).Push(0).Push(0).Op(vm.APPROVE).Bytes(), Balance: big.NewInt(2 * params.Ether)},
					revert:                      {Code: []byte{byte(vm.PUSH0), byte(vm.PUSH0), byte(vm.REVERT)}, Balance: new(big.Int)},
				},
			}
			sign := func(fee uint64, blobs ...common.Hash) *types.Transaction {
				data := make([]byte, params.FrameTxClaimLength+65)
				copy(data[12:32], sender[:])
				body := &types.FrameTx{
					ChainID: uint256.MustFromBig(cfg.ChainID), Sender: sender, BlobVersionedHashes: blobs,
					Fees: types.Fees{MaxFee: uint256.NewInt(fee), MaxPriorityFeePerGas: uint256.NewInt(3)},
					Frames: []types.Frame{
						{Mode: types.ModeProof, Target: &params.Secp256k1VerifierAddress, Data: data, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 4000}},
						{Mode: types.ModeVerify, Flags: types.ApproveExecution, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 30000}},
						{Mode: types.ModeVerify, Flags: types.ApprovePayment, Target: &payer, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 30000}},
						{Mode: types.ModeSender, Target: &recipient, Value: uint256.NewInt(123), GasLimits: types.Limits{Execution: 50000, State: stateGas}},
						{Mode: types.ModeSender, Target: &revert, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 5000}},
					},
				}
				hash := types.LatestSigner(&cfg).Hash(types.NewTx(body))
				sig, err := crypto.Sign(hash[:], key)
				require.NoError(t, err)
				data[64] = sig[64]
				copy(data[65:], sig[:64])
				return types.NewTx(body)
			}
			tx := sign(params.Ether)
			// Keep the pending candidate on a non-activation block that permits 0x03.
			const height = params.BlobEligibleBlockInterval
			base := newTestBackend(t, height-1, gspec, frameRPCEngine{ethash.NewFullFaker()}, func(i int, b *core.BlockGen) {
				if i == height-1 {
					b.AddTx(tx)
				}
			})
			defer base.db.Close()
			defer base.accman.Close()
			defer base.chain.Stop()
			head := base.CurrentBlock()
			pool := framepool.New(framepool.DefaultConfig, base.chain, nil)
			require.NoError(t, pool.Init(1, head, txpool.NewReservationTracker().NewHandle(0)))
			defer pool.Close()
			backend := &frameRPCBackend{testBackend: base, pool: pool}
			blocks := NewBlockChainAPI(backend)
			srv := rpc.NewServer()
			defer srv.Stop()
			require.NoError(t, srv.RegisterName("eth", blocks))
			require.NoError(t, srv.RegisterName("eth", NewTransactionAPI(backend, new(AddrLocker))))
			client := ethclient.NewClient(rpc.DialInProc(srv))
			defer client.Close()
			ctx := context.Background()
			require.ErrorContains(t, client.SendTransaction(ctx, sign(params.Ether+1)), "exceeds the configured cap")
			require.ErrorContains(t, client.SendTransaction(ctx, sign(params.Ether, common.Hash{1})), types.ErrFrameTxBlobsNotSupported.Error())
			require.Zero(t, backend.calls)
			require.NoError(t, client.SendTransaction(ctx, tx))
			quote, err := tx.FrameGasQuote(cfg.Rules(head.Number, false, head.Time), nil)
			require.NoError(t, err)
			checkPrice := func(want *big.Int) {
				t.Helper()
				var result RPCTransaction
				require.NoError(t, client.Client().CallContext(ctx, &result, "eth_getTransactionByHash", tx.Hash()))
				require.Equal(t, sender, result.From)
				require.Nil(t, result.To)
				require.Nil(t, result.R)
				require.Equal(t, tx.FrameMaxFee().ToBig(), result.MaxFee.ToInt())
				require.Equal(t, quote.MaxGas, uint64(result.Gas))
				require.Equal(t, want, result.GasPrice.ToInt())
			}
			checkPrice(new(big.Int).Div(tx.FrameMaxFee().ToBig(), new(big.Int).SetUint64(quote.MaxGas)))
			pending, isPending, err := client.TransactionByHash(ctx, tx.Hash())
			require.NoError(t, err)
			require.True(t, isPending)
			require.Equal(t, tx.Hash(), pending.Hash())

			block := base.pending
			_, err = base.chain.InsertChain([]*types.Block{block})
			require.NoError(t, err)
			rawdb.WriteTxLookupEntriesByBlock(base.db, block)
			pool.Reset(head, block.Header())
			checkPrice(quote.GasPrice.ToBig())
			mined, isPending, err := client.TransactionByHash(ctx, tx.Hash())
			require.NoError(t, err)
			require.False(t, isPending)
			require.Equal(t, tx.Hash(), mined.Hash())
			inBlock, err := client.TransactionInBlock(ctx, block.Hash(), 0)
			require.NoError(t, err)
			require.Equal(t, tx.Hash(), inBlock.Hash())
			from, err := client.TransactionSender(ctx, inBlock, block.Hash(), 0)
			require.NoError(t, err)
			require.Equal(t, sender, from)
			receipt, err := client.TransactionReceipt(ctx, tx.Hash())
			require.NoError(t, err)
			require.Equal(t, &payer, receipt.Payer)
			require.Zero(t, receipt.ContractAddress)
			require.Equal(t, types.ReceiptStatusFailed, receipt.Status)
			require.Equal(t, block.Hash(), receipt.BlockHash)
			require.Equal(t, block.Number(), receipt.BlockNumber)
			require.Zero(t, receipt.TransactionIndex)
			require.Equal(t, big.NewInt(3), receipt.EffectiveGasPrice)
			require.Len(t, receipt.FrameReceipts, 5)
			require.NotZero(t, receipt.FrameReceipts[0].GasUsed)
			require.NotNil(t, receipt.FrameReceipts[0].Logs)
			require.Equal(t, types.ReceiptStatusSuccessful, receipt.FrameReceipts[3].Status)
			require.Equal(t, stateGas, receipt.FrameReceipts[3].StateGasUsed)
			require.Equal(t, types.ReceiptStatusFailed, receipt.FrameReceipts[4].Status)
			byBlock, err := client.TransactionRecipientsInBlock(ctx, block.Number())
			require.NoError(t, err)
			require.Equal(t, []*types.Receipt{receipt}, byBlock)
			pair, err := client.TransactionDataAndReceipt(ctx, tx.Hash())
			require.NoError(t, err)
			require.Equal(t, tx.Hash(), pair.TxData.Hash())
			require.Equal(t, receipt, &pair.Receipt)

			diff, err := blocks.GetDiffAccountsWithScope(ctx, rpc.BlockNumber(block.NumberU64()), []common.Address{sender, payer, recipient, sender})
			require.NoError(t, err)
			require.Len(t, diff.Transactions, 1)
			require.Equal(t, tx.Hash(), diff.Transactions[0].TxHash)
			require.Equal(t, map[common.Address]*big.Int{
				sender: big.NewInt(-123), payer: big.NewInt(-3 * int64(receipt.GasUsed)), recipient: big.NewInt(123),
			}, diff.Transactions[0].Accounts)
		})
	}
}
