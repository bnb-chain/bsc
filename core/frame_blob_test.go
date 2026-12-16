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
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/consensus/misc/eip4844"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// A frame admitted between blob transactions neither consumes quota nor
// inherits blob hashes from the previous transaction's EVM context.
func TestFrameBlobCapacity(t *testing.T) {
	for _, name := range []string{"PtolemyII", "Amsterdam"} {
		t.Run(name, func(t *testing.T) {
			cfg, g, key := laneGenesis(t, laneTestGasLimit)
			// A recent BEP-657 eligible block makes IsDataAvailable verify KZG
			// proofs and indices instead of dropping old sidecars.
			g.Timestamp = uint64(time.Now().Unix()) - 100
			p, a := g.Timestamp+25, g.Timestamp+35
			cfg.PtolemyIITime = &p
			if name == "Amsterdam" {
				cfg.AmsterdamTime = &a
			}
			engine := struct{ consensus.Engine }{&mockParlia{Engine: ethash.NewFullFaker()}}
			signer := types.LatestSigner(cfg)
			probe, payer, fail := common.Address{0x4a}, common.Address{0x4b}, common.Address{0x4c}
			code := program.New().Push(7).Op(vm.TXPARAM).Push0().Op(vm.MSTORE).
				Push0().Op(vm.BLOBHASH).Push(32).Op(vm.MSTORE).
				Push(64).Push0().Op(vm.LOG0).Bytes()
			g.Alloc[probe] = types.Account{Code: code, Balance: new(big.Int)}
			g.Alloc[payer] = types.Account{Code: program.New().Push(types.ApprovePayment).Push0().Push0().Op(vm.APPROVE).Bytes(), Balance: big.NewInt(2 * params.Ether)}
			g.Alloc[fail] = types.Account{Code: program.New().Push0().Push0().Op(vm.REVERT).Bytes(), Balance: new(big.Int)}
			frame := func(nonce uint64, sponsored bool) *types.Transaction {
				data := make([]byte, params.FrameTxClaimLength+65)
				copy(data[12:32], key.addr[:])
				payload := &types.FrameTx{
					ChainID: uint256.MustFromBig(cfg.ChainID), Sender: key.addr, Nonce: nonce,
					Fees: types.Fees{MaxFee: uint256.NewInt(params.Ether), MaxPriorityFeePerGas: uint256.NewInt(3)},
					Frames: []types.Frame{
						{Mode: types.ModeProof, Data: data, Value: new(uint256.Int), Target: &params.Secp256k1VerifierAddress, GasLimits: types.Limits{Execution: 4000}},
						{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, Value: new(uint256.Int), GasLimits: types.Limits{Execution: 30000}},
					},
				}
				call := types.Frame{Mode: types.ModeSender, Value: new(uint256.Int), Target: &probe, GasLimits: types.Limits{Execution: 30000}}
				if sponsored {
					payload.Frames[1].Flags = types.ApproveExecution
					pay := types.Frame{Mode: types.ModeVerify, Flags: types.ApprovePayment, Value: new(uint256.Int), Target: &payer, GasLimits: types.Limits{Execution: 30000}}
					call.Flags = types.AtomicBatchFlag
					revert := types.Frame{Mode: types.ModeSender, Value: new(uint256.Int), Target: &fail, GasLimits: types.Limits{Execution: 30000}}
					payload.Frames = append(payload.Frames, pay, call, revert)
				} else {
					payload.Frames = append(payload.Frames, call)
				}
				h := signer.Hash(types.NewTx(payload))
				sig, err := crypto.Sign(h[:], key.priv)
				require.NoError(t, err)
				data[64] = sig[64]
				copy(data[65:], sig[:64])
				return types.NewTx(payload)
			}
			_, blocks, _ := GenerateChainWithGenesis(g, engine, params.BlobEligibleBlockInterval, func(i int, b *BlockGen) {
				if i+1 != params.BlobEligibleBlockInterval {
					return
				}
				blob := func(index uint64) {
					tx, sc := makeMockTx(cfg, signer, key.priv, index, b.BaseFee().Uint64(), eip4844.CalcBlobFee(cfg, b.HeadBlock()).Uint64(), true)
					b.AddTx(tx)
					b.AddBlobSidecar(&types.BlobSidecar{BlobTxSidecar: *sc, TxHash: tx.Hash(), TxIndex: index})
				}
				blob(0)
				b.AddTx(frame(1, false))
				blob(2)
				b.AddTx(frame(3, true))
				blob(4)
				b.AddTx(key.sign(t, signer, 5, key.addr, common.Big0, 60000, nil))
			})
			db := rawdb.NewMemoryDatabase()
			defer db.Close()
			bc, err := NewBlockChain(db, g, engine, nil)
			require.NoError(t, err)
			defer bc.Stop()
			_, err = bc.InsertChain(blocks[:len(blocks)-1])
			require.NoError(t, err)
			block := blocks[len(blocks)-1]
			parent := bc.CurrentBlock()
			require.NoError(t, eip4844.VerifyEIP4844Header(cfg, parent, block.Header()))
			require.Equal(t, eip4844.MaxBlobGasPerBlock(cfg, block.Time()), *block.BlobGasUsed())
			require.NoError(t, IsDataAvailable(bc, block))
			require.NoError(t, bc.validator.ValidateBody(block))
			// Using the blob ordinal as a transaction index would point at the frame.
			misplaced := *block.Sidecars()[1]
			misplaced.TxIndex = 1
			require.ErrorContains(t, IsDataAvailable(bc, block.WithSidecars(types.BlobSidecars{block.Sidecars()[0], &misplaced, block.Sidecars()[2]})), "TxIndex mismatch")

			// One more 0x03 containing a single blob breaches both the header
			// limit and the independent sidecar count, even with spare EVM gas.
			extra := *block.Sidecars()[0]
			extra.Blobs, extra.Commitments, extra.Proofs = extra.Blobs[:1], extra.Commitments[:1], extra.Proofs[:1]
			tx, err := types.SignNewTx(key.priv, signer, &types.BlobTx{
				ChainID: uint256.MustFromBig(cfg.ChainID), Nonce: 6, GasTipCap: uint256.NewInt(10), GasFeeCap: uint256.NewInt(10),
				Gas: params.TxGas, Value: new(uint256.Int), BlobFeeCap: uint256.NewInt(1), BlobHashes: extra.BlobHashes(),
			})
			require.NoError(t, err)
			extra.TxHash, extra.TxIndex = tx.Hash(), 6
			over := block.WithBody(types.Body{Transactions: append(block.Transactions(), tx)}).WithSidecars(append(block.Sidecars(), &extra))
			require.ErrorContains(t, IsDataAvailable(bc, over), "too many blobs in block")
			header := block.Header()
			*header.BlobGasUsed += params.BlobTxBlobGasPerBlob
			require.ErrorContains(t, eip4844.VerifyEIP4844Header(cfg, parent, header), "exceeds maximum allowance")
			for _, serial := range []bool{true, false} {
				require.Equal(t, !serial && name == "Amsterdam", supportsParallelExecution(block, cfg, false, false, serial))
				state, err := bc.State()
				require.NoError(t, err)
				res, err := NewStateProcessor(bc.hc).Process(context.Background(), block, state, nil, nil, vm.Config{DisableParallelExecution: serial}, nil)
				require.NoError(t, err)
				require.NoError(t, bc.validator.ValidateState(block, state, res, false))
				require.Len(t, res.Logs, 1)
				require.Equal(t, make([]byte, 64), res.Logs[0].Data)
				require.Equal(t, block.Transactions()[1].Hash(), res.Logs[0].TxHash)
				require.Equal(t, &key.addr, res.Receipts[1].Payer)
				require.Equal(t, &payer, res.Receipts[3].Payer)
				require.Equal(t, types.ReceiptStatusFailed, res.Receipts[3].Status)
				require.Empty(t, res.Receipts[3].Logs)
				require.Len(t, res.Receipts[3].FrameReceipts, 5)
				require.Equal(t, frameStatusSuccess, res.Receipts[3].FrameReceipts[3].Status)
				require.Empty(t, res.Receipts[3].FrameReceipts[3].Logs)
				require.Equal(t, frameStatusFailed, res.Receipts[3].FrameReceipts[4].Status)
			}
			for i := 0; i < 2; i++ {
				if i > 0 {
					require.NoError(t, bc.SetHead(parent.Number.Uint64()))
				}
				_, err = bc.InsertChain([]*types.Block{block})
				require.NoError(t, err)
				scs := bc.GetSidecarsByHash(block.Hash())
				require.Len(t, scs, 3)
				fees := new(big.Int)
				receipts := bc.GetReceiptsByHash(block.Hash())
				require.Len(t, receipts, len(block.Transactions()))
				for j, r := range receipts {
					fees.Add(fees, new(big.Int).Mul(r.EffectiveGasPrice, new(big.Int).SetUint64(r.GasUsed)))
					if r.Type == types.BlobTxType {
						require.Equal(t, types.BlobSidecarVersion0, scs[j/2].Version)
						require.Equal(t, uint64(j), scs[j/2].TxIndex)
						require.Equal(t, block.Transactions()[j].Hash(), scs[j/2].TxHash)
						require.Equal(t, uint64(2*params.BlobTxBlobGasPerBlob), r.BlobGasUsed)
						fees.Add(fees, new(big.Int).Mul(r.BlobGasPrice, new(big.Int).SetUint64(r.BlobGasUsed)))
					} else {
						require.Zero(t, r.BlobGasUsed)
						require.Nil(t, r.BlobGasPrice)
					}
				}
				state, err := bc.State()
				require.NoError(t, err)
				require.Equal(t, fees, state.GetBalance(consensus.SystemAddress).ToBig())
				require.Equal(t, uint64(6), state.GetNonce(key.addr))
				sponsorCost := new(big.Int).Mul(receipts[3].EffectiveGasPrice, new(big.Int).SetUint64(receipts[3].GasUsed))
				require.Equal(t, new(big.Int).Sub(g.Alloc[payer].Balance, sponsorCost), state.GetBalance(payer).ToBig())
			}
		})
	}
}
