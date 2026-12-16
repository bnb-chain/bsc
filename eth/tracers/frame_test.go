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

package tracers_test

import (
	"context"
	"encoding/json"
	"math"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/parlia"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth/tracers"
	"github.com/ethereum/go-ethereum/eth/tracers/internal"
	_ "github.com/ethereum/go-ethereum/eth/tracers/js"
	_ "github.com/ethereum/go-ethereum/eth/tracers/native"
	"github.com/ethereum/go-ethereum/internal/ethapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// Single-transaction replay uses snapshots saved during untraced execution.
// Block replay must reconstruct them, including the transition to Parlia.
type frameBackend struct {
	tracers.Backend
	cfg           *params.ChainConfig
	engine        consensus.Engine
	parent, block *types.Block
	initial       *state.StateDB
	snapshots     []*state.StateDB
}

func (b *frameBackend) ChainConfig() *params.ChainConfig { return b.cfg }
func (b *frameBackend) Engine() consensus.Engine         { return b.engine }
func (b *frameBackend) BlockByNumber(_ context.Context, n rpc.BlockNumber) (*types.Block, error) {
	if n == 1 {
		return b.parent, nil
	}
	return b.block, nil
}
func (b *frameBackend) BlockByHash(_ context.Context, hash common.Hash) (*types.Block, error) {
	if hash == b.parent.Hash() {
		return b.parent, nil
	}
	return b.block, nil
}
func (b *frameBackend) GetCanonicalTransaction(hash common.Hash) (bool, *types.Transaction, common.Hash, uint64, uint64) {
	for i, tx := range b.block.Transactions() {
		if tx.Hash() == hash {
			return true, tx, b.block.Hash(), b.block.NumberU64(), uint64(i)
		}
	}
	return false, nil, common.Hash{}, 0, 0
}
func (b *frameBackend) StateAtBlock(context.Context, *types.Block, *state.StateDB, bool, bool) (*state.StateDB, tracers.StateReleaseFunc, error) {
	return b.initial.Copy(), func() {}, nil
}
func (b *frameBackend) StateAtTransaction(ctx context.Context, block *types.Block, i int) (*types.Transaction, vm.BlockContext, *state.StateDB, tracers.StateReleaseFunc, error) {
	env := core.NewEVMBlockContext(block.Header(), ethapi.NewChainContext(ctx, b), nil)
	return block.Transactions()[i], env, b.snapshots[i].Copy(), func() {}, nil
}

func TestFrameTrace(t *testing.T) {
	for _, fork := range []string{"P", "A"} {
		for _, scenario := range []string{"self", "sponsor", "batch"} {
			t.Run(fork+"/"+scenario, func(t *testing.T) { testFrameTrace(t, fork == "A", scenario) })
		}
	}
}

func testFrameTrace(t *testing.T, amsterdam bool, scenario string) {
	cfg := *params.ParliaTestChainConfig
	cfg.HaberTime, cfg.HaberFixTime, cfg.BohrTime, cfg.PascalTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.PragueTime, cfg.LorentzTime, cfg.MaxwellTime, cfg.FermiTime = new(uint64), new(uint64), new(uint64), new(uint64)
	cfg.OsakaTime, cfg.MendelTime, cfg.PasteurTime = new(uint64), new(uint64), new(uint64)
	p, a := uint64(1), uint64(20)
	if amsterdam {
		a = 4
	}
	cfg.JennerTime, cfg.PtolemyIITime, cfg.AmsterdamTime = &p, &p, &a
	cfg.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	user, err := crypto.GenerateKey()
	require.NoError(t, err)
	validator, err := crypto.GenerateKey()
	require.NoError(t, err)
	sender, coinbase := crypto.PubkeyToAddress(user.PublicKey), crypto.PubkeyToAddress(validator.PublicKey)
	sponsor, authority, delegate, fail, after := common.Address{1}, common.Address{2}, common.Address{3}, common.Address{4}, common.Address{5}
	deposit := common.HexToAddress(systemcontracts.ValidatorContract)
	db.SetBalance(sender, uint256.NewInt(10000000), tracing.BalanceIncreaseGenesisBalance)
	db.SetBalance(sponsor, uint256.NewInt(10000000), tracing.BalanceIncreaseGenesisBalance)
	db.SetCode(sponsor, []byte{byte(vm.PUSH1), byte(types.ApprovePayment), byte(vm.PUSH0), byte(vm.PUSH0), byte(vm.APPROVE)}, tracing.CodeChangeUnspecified)
	marker := types.AddressToEIP7851Delegation(delegate)
	if scenario == "sponsor" {
		marker = types.AddressToDelegation(delegate)
	}
	db.SetCode(authority, marker, tracing.CodeChangeUnspecified)
	db.SetCode(delegate, common.FromHex("60015f55325f5fa1"), tracing.CodeChangeUnspecified) // SSTORE and LOG1(ORIGIN)
	db.SetCode(fail, common.FromHex("5f5ffd"), tracing.CodeChangeUnspecified)
	db.SetCode(after, common.FromHex("325f5fa1"), tracing.CodeChangeUnspecified)
	db.SetCode(deposit, common.FromHex("5a5f5260205ff3"), tracing.CodeChangeUnspecified) // return GAS
	parent := types.NewBlockWithHeader(&types.Header{Number: common.Big1, Time: 3, Difficulty: common.Big1, GasLimit: 30000000})
	header := &types.Header{ParentHash: parent.Hash(), Number: common.Big2, Time: 5, Difficulty: common.Big2, GasLimit: parent.GasLimit(), Coinbase: coinbase, BaseFee: common.Big0}
	rules := cfg.Rules(header.Number, false, header.Time)
	db.Finalise(rules)
	storage := rawdb.NewMemoryDatabase()
	defer storage.Close()
	engine := parlia.New(&cfg, storage, nil, common.Hash{})
	defer engine.Close()
	b := &frameBackend{cfg: &cfg, engine: engine, parent: parent, initial: db.Copy()}
	signer := types.MakeSigner(&cfg, header.Number, header.Time)
	proof := make([]byte, 129)
	copy(proof[12:32], sender[:])
	frames := []types.Frame{
		{Mode: types.ModeProof, Target: &params.Secp256k1VerifierAddress, Data: proof, GasLimits: types.Limits{Execution: 4000}},
		{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 100}},
	}
	payer := sender
	if scenario == "sponsor" {
		payer = sponsor
		frames[1].Flags = types.ApproveExecution
		frames = append(frames, types.Frame{Mode: types.ModeVerify, Target: &sponsor, Flags: types.ApprovePayment, GasLimits: types.Limits{Execution: 30000}})
	}
	start := len(frames)
	limits := types.Limits{Execution: 60000}
	if amsterdam {
		limits.State = 200000
	}
	frames = append(frames, types.Frame{Mode: types.ModeSender, Target: &authority, GasLimits: limits})
	batch := scenario == "batch"
	if batch {
		frames[start].Flags = types.AtomicBatchFlag
		frames = append(frames, types.Frame{Mode: types.ModeSender, Target: &fail, Flags: types.AtomicBatchFlag, GasLimits: limits},
			types.Frame{Mode: types.ModeSender, Target: &authority, GasLimits: limits})
	}
	frames = append(frames, types.Frame{Mode: types.ModeDefault, Target: &after, GasLimits: types.Limits{Execution: 10000}})
	for i := range frames {
		frames[i].Value = new(uint256.Int)
	}
	body := &types.FrameTx{ChainID: uint256.MustFromBig(cfg.ChainID), Sender: sender, Frames: frames, Fees: types.Fees{MaxFee: uint256.NewInt(5000000), MaxPriorityFeePerGas: uint256.NewInt(1)}}
	if scenario == "self" {
		// Force the total fee budget to cap the tip differently on either fork.
		body.Fees.MaxPriorityFeePerGas = uint256.NewInt(1000)
	}
	digest := signer.Hash(types.NewTx(body))
	sig, err := crypto.Sign(digest[:], user)
	require.NoError(t, err)
	proof[64] = sig[64]
	copy(proof[65:], sig[:64])
	tx := types.NewTx(body)
	ctx := t.Context()
	env := core.NewEVMBlockContext(header, ethapi.NewChainContext(ctx, b), nil)
	var usage []tracing.TxGasUsage
	evm := vm.NewEVM(env, db, &cfg, vm.Config{Tracer: &tracing.Hooks{OnTxGasUsage: func(u tracing.TxGasUsage) { usage = append(usage, u) }}})
	defer evm.Release()
	core.PreExecution(ctx, nil, parent.Header(), &cfg, evm, header.Number, header.Time)
	b.snapshots = append(b.snapshots, db.Copy())
	db.SetTxContext(tx.Hash(), 0, 1)
	receipt, _, err := core.ApplyTransaction(ctx, evm, core.NewGasPool(header.GasLimit), db, header, tx)
	require.NoError(t, err)
	require.Equal(t, &payer, receipt.Payer)
	require.Equal(t, batch, receipt.Status == 0)
	if amsterdam {
		require.Len(t, usage, 1)
	} else {
		require.Empty(t, usage)
	}
	reward := db.GetBalance(consensus.SystemAddress)
	require.NotZero(t, reward.Uint64())
	db.SetBalance(consensus.SystemAddress, common.U2560, tracing.BalanceDecreaseBSCDistributeReward)
	db.AddBalance(coinbase, reward, tracing.BalanceIncreaseBSCDistributeReward)
	b.snapshots = append(b.snapshots, db.Copy())
	const systemGas = math.MaxUint64 / 2
	tail := types.MustSignNewTx(validator, signer, &types.LegacyTx{Gas: systemGas, GasPrice: common.Big0, To: &deposit, Value: reward.ToBig()})
	b.block = types.NewBlockWithHeader(header).WithBody(types.Body{Transactions: types.Transactions{tx, tail}})
	api := tracers.NewAPI(b)
	for _, name := range []string{"callTracer", "prestateTracer", "structLogger", "prestateFull", "flatCallTracer", "muxTracer", "jsTracer"} {
		t.Run(name, func(t *testing.T) {
			tracer := name
			config := &tracers.TraceConfig{Tracer: &tracer, TracerConfig: json.RawMessage("{}")}
			switch name {
			case "jsTracer":
				tracer = `{fault:function(){}, result:function(ctx){return [ctx.gas,ctx.gasPrice.toString(),ctx.gasUsed]}}`
			case "structLogger":
				config.Tracer = nil
			case "callTracer":
				config.TracerConfig = json.RawMessage(`{"withLog":true}`)
			case "prestateTracer":
				config.TracerConfig = json.RawMessage(`{"diffMode":true}`)
			case "prestateFull":
				tracer = "prestateTracer"
				config.TracerConfig = json.RawMessage(`{"includeEmpty":true}`)
			case "muxTracer":
				config.TracerConfig = json.RawMessage(`{"callTracer":{},"prestateTracer":{}}`)
			}
			byNum, err := api.TraceBlockByNumber(ctx, 2, config)
			require.NoError(t, err)
			require.Len(t, byNum, 2)
			byHash, err := api.TraceBlockByHash(ctx, b.block.Hash(), config)
			require.NoError(t, err)
			require.Equal(t, byNum, byHash)
			for i, transaction := range b.block.Transactions() {
				single, err := api.TraceTransaction(ctx, transaction.Hash(), config)
				require.NoError(t, err)
				require.Equal(t, single, byNum[i].Result)
				require.Equal(t, transaction.Hash(), byNum[i].TxHash)
			}
			data := byNum[0].Result.(json.RawMessage)
			switch name {
			case "jsTracer":
				quote, err := tx.FrameGasQuote(rules, nil)
				require.NoError(t, err)
				expected, err := json.Marshal([]any{quote.MaxGas, quote.GasPrice.String(), receipt.GasUsed})
				require.NoError(t, err)
				require.JSONEq(t, string(expected), string(data))
				return
			case "prestateTracer":
				var diff struct {
					Post map[common.Address]map[string]any
				}
				require.NoError(t, json.Unmarshal(data, &diff))
				require.Equal(t, float64(1), diff.Post[sender]["nonce"])
				require.Equal(t, hexutil.EncodeBig(db.GetBalance(payer).ToBig()), diff.Post[payer]["balance"])
				require.Equal(t, !batch, diff.Post[authority] != nil)
				return
			case "prestateFull":
				var pre map[common.Address]map[string]any
				require.NoError(t, json.Unmarshal(data, &pre))
				require.NotContains(t, pre, crypto.CreateAddress(sender, 0))
				require.Equal(t, hexutil.Encode(db.GetCode(delegate)), pre[delegate]["code"])
				require.Equal(t, hexutil.Encode(db.GetCode(authority)), pre[authority]["code"])
				return
			case "flatCallTracer":
				var flat []struct{ TraceAddress []int }
				require.NoError(t, json.Unmarshal(data, &flat))
				require.Equal(t, []int{2}, flat[0].TraceAddress)
				return
			case "muxTracer":
				var mux map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(data, &mux))
				data = mux["callTracer"]
			}
			var trace struct {
				internal.FrameTrace
				Failed     bool
				Gas        uint64
				GasUsed    hexutil.Uint64
				StructLogs []struct {
					FrameIndex *int
					Op         string
				}
			}
			require.NoError(t, json.Unmarshal(data, &trace))
			require.Equal(t, batch, trace.Failed)
			require.Equal(t, receipt.Payer, trace.Payer)
			require.Len(t, trace.Frames, len(frames))
			if amsterdam {
				require.Equal(t, &usage[0], trace.GasUsage)
			} else {
				require.Nil(t, trace.GasUsage)
			}
			for i, fr := range trace.Frames {
				r := receipt.FrameReceipts[i]
				require.Equal(t, i, fr.FrameIndex)
				require.Equal(t, r.Status, fr.Status)
				require.Equal(t, r.GasUsed, fr.ExecutionGasUsed)
				require.Equal(t, r.StateGasUsed, fr.StateGasUsed)
				require.Equal(t, fr.Caller, fr.Origin)
				require.Equal(t, frames[i].ResolvedTarget(sender), fr.Target)
				require.Equal(t, batch && (i == start || i == start+1), fr.RolledBack)
				if batch && i >= start && i <= start+2 {
					require.Equal(t, &start, fr.BatchStart)
				} else {
					require.Nil(t, fr.BatchStart)
				}
				if name == "structLogger" || i < 2 || r.Status == 2 {
					require.Nil(t, fr.Call)
					continue
				}
				call := fr.Call.(map[string]any)
				require.Equal(t, fr.Caller, common.HexToAddress(call["from"].(string)))
				if name == "callTracer" {
					require.Equal(t, len(r.Logs) > 0, call["logs"] != nil)
				}
			}
			require.Equal(t, sender, trace.Frames[start].Origin)
			require.Equal(t, params.FrameTxEntryPoint, trace.Frames[len(frames)-1].Origin)
			if name == "structLogger" {
				require.Equal(t, receipt.GasUsed, trace.Gas)
				seen := map[int]bool{}
				for _, op := range trace.StructLogs {
					require.NotNil(t, op.FrameIndex)
					seen[*op.FrameIndex] = true
				}
				for i, r := range receipt.FrameReceipts {
					require.Equal(t, i >= 2 && r.Status != 2, seen[i])
				}
			} else {
				require.Equal(t, receipt.GasUsed, uint64(trace.GasUsed))
			}
			if name == "callTracer" {
				var system struct {
					Output  hexutil.Bytes
					GasUsed hexutil.Uint64
					Frames  json.RawMessage
				}
				require.NoError(t, json.Unmarshal(byNum[1].Result.(json.RawMessage), &system))
				require.Nil(t, system.Frames)
				require.Equal(t, uint64(systemGas-2), new(big.Int).SetBytes(system.Output).Uint64())
				require.Equal(t, hexutil.Uint64(15), system.GasUsed)
			}
		})
	}
}
