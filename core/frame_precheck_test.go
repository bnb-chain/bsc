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
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

func precheckPayload(limits types.Limits) *types.FrameTx {
	return &types.FrameTx{
		ChainID: uint256.MustFromBig(params.MergedTestChainConfig.ChainID),
		Sender:  common.Address{0xaa},
		Frames:  []types.Frame{{Mode: types.ModeSender, GasLimits: limits, Value: new(uint256.Int)}},
		Fees:    types.Fees{MaxFee: uint256.NewInt(1_000_000_000), MaxPriorityFeePerGas: uint256.NewInt(3)},
	}
}

func framePrecheckTransition(t *testing.T, tx *types.Transaction, amsterdam bool, gp *GasPool) *stateTransition {
	t.Helper()
	db := mkState(types.GenesisAlloc{*tx.FrameSender(): {Code: types.AddressToEIP7851Delegation(common.Address{0xbb})}})
	evm := new7851EVM(t, db, true, amsterdam)
	evm.Context.BaseFee = big.NewInt(2)
	signer := types.MakeSigner(evm.ChainConfig(), evm.Context.BlockNumber, evm.Context.Time)
	msg, err := FrameTransactionToMessage(tx, signer, evm.Context.BaseFee)
	if err != nil {
		t.Fatal(err)
	}
	evm.SetTxContext(NewEVMTxContext(msg))
	return newStateTransition(evm, msg, gp)
}

func TestFramePrecheckMessage(t *testing.T) {
	if !new(Message).IsContractCreation() || (&Message{Frames: []types.Frame{}}).IsContractCreation() {
		t.Fatal("invalid frame list treated as contract creation")
	}
	tx := types.NewTx(precheckPayload(types.Limits{Execution: 1000}))
	for _, amsterdam := range []bool{false, true, false} {
		st := framePrecheckTransition(t, tx, amsterdam, nil)
		msg := st.msg
		if !msg.IsFrameTx() || msg.IsContractCreation() || msg.To != nil || msg.TxHash != tx.Hash() || msg.FrameSigHash != types.LatestSigner(st.evm.ChainConfig()).Hash(tx) {
			t.Fatal("wrong message domain or hashes")
		}
		if err := st.preCheckFrame(st.evm.GetRules()); err != nil {
			t.Fatal(err)
		}
		want := uint64(22_475)
		if amsterdam {
			want = 13_475
		}
		if msg.GasLimit != want || !msg.GasPrice.Eq(uint256.NewInt(5)) || !st.frameMaxCost.Eq(uint256.NewInt(want*5)) || !st.evm.GasPrice.Eq(msg.GasPrice) {
			t.Fatalf("Amsterdam=%t: bad quote %+v, want M=%d", amsterdam, st.frameQuote, want)
		}
		if st.state.GetNonce(msg.From) != 0 || !st.state.GetBalance(msg.From).IsZero() {
			t.Fatal("precheck changed sender state before payment approval")
		}
	}
}

func TestFramePrecheckNano(t *testing.T) {
	blocked, zero := types.NanoBlackList[0], common.Address{}
	claim := make([]byte, params.FrameTxClaimLength)
	claim[0] = 1
	for _, tc := range []struct {
		name    string
		sender  common.Address
		frames  []types.Frame
		blocked bool
	}{
		{"sender", blocked, []types.Frame{{Target: &zero}}, true},
		{"implicit target", blocked, []types.Frame{{Mode: types.ModeSender}}, true},
		{"proof", senderAddr, []types.Frame{{Mode: types.ModeProof, Target: &blocked, Data: claim}}, true},
		{"payer", senderAddr, []types.Frame{{Mode: types.ModeVerify, Target: &blocked, Flags: types.ApprovePayment}}, true},
		{"default", senderAddr, []types.Frame{{Mode: types.ModeDefault, Target: &blocked}}, true},
		{"sender target", senderAddr, []types.Frame{{Mode: types.ModeSender, Target: &blocked}}, true},
		{"batch tail", senderAddr, []types.Frame{{Flags: types.AtomicBatchFlag}, {Target: &blocked}}, true},
		{"explicit zero", senderAddr, []types.Frame{{Target: &zero}}, false},
		{"nested only", senderAddr, []types.Frame{{Mode: types.ModeSender}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := precheckPayload(types.Limits{})
			payload.Sender, payload.Frames = tc.sender, tc.frames
			for i := range payload.Frames {
				payload.Frames[i].Value = new(uint256.Int)
				payload.Frames[i].GasLimits.Execution = 100_000
			}
			tx := types.NewTx(payload)
			for _, nano := range []bool{false, true} {
				st := framePrecheckTransition(t, tx, false, NewGasPool(1_000_000))
				rules := st.evm.GetRules()
				rules.IsNano = nano
				// The address appears in a nested call, not as a frame target.
				st.state.SetCode(senderAddr, program.New().Call(nil, blocked, 0, 0, 0, 0, 0).Bytes(), tracing.CodeChangeUnspecified)
				before := *st.gp
				err := st.preCheckFrame(rules)
				if nano && tc.blocked {
					if !errors.Is(err, ErrFrameTxBlacklisted) || err.Error() != "block blacklist account" || *st.gp != before || st.frameMaxCost != nil {
						t.Fatalf("expected early Nano rejection, got %v, gas pool %+v", err, st.gp)
					}
				} else if err != nil {
					t.Fatalf("nano=%t: %v", nano, err)
				}
			}
		})
	}
}

func TestFramePrecheckCapacity(t *testing.T) {
	const limit = 60_000_000
	for _, tc := range []struct {
		name                     string
		amsterdam                bool
		execution, state         uint64
		leftExecution, leftState uint64
		want                     error
	}{
		{"P exact", false, params.MaxTxGas, 0, params.MaxTxGas, 0, nil},
		{"P short", false, params.MaxTxGas, 0, params.MaxTxGas - 1, 0, ErrGasLimitReached},
		{"P cap", false, params.MaxTxGas + 1, 0, limit, 0, types.ErrFrameTxInvalidFormat},
		{"P state", false, 15_000_000, 1, limit, 0, types.ErrFrameTxInvalidFormat},
		{"A independent", true, 15_000_000, 50_000_000, limit, limit, nil},
		{"A exact", true, 15_000_000, 50_000_000, 15_000_000, 50_000_000, nil},
		{"A execution short", true, 15_000_000, 50_000_000, 14_999_999, 50_000_000, ErrGasLimitReached},
		{"A state short", true, 15_000_000, 50_000_000, 15_000_000, 49_999_999, ErrGasLimitReached},
		{"A cap", true, params.MaxTxGas + 1, 0, limit, limit, types.ErrFrameTxInvalidFormat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewGasPool(tc.leftExecution)
			base := uint64(21_475)
			if tc.amsterdam {
				base = 12_475
				pool = NewGasPool(limit)
				if err := pool.ReserveGasAmsterdam(limit-tc.leftExecution, limit-tc.leftState); err != nil {
					t.Fatal(err)
				}
			}
			before := *pool
			tx := types.NewTx(precheckPayload(types.Limits{Execution: tc.execution - base, State: tc.state}))
			st := framePrecheckTransition(t, tx, tc.amsterdam, pool)
			if err := st.preCheckFrame(st.evm.GetRules()); !errors.Is(err, tc.want) {
				t.Fatalf("precheck: got %v want %v", err, tc.want)
			}
			if tc.want == nil && !tc.amsterdam {
				before.remaining -= tc.execution
			}
			if *pool != before {
				t.Fatalf("unexpected reservation: got %+v want %+v", pool, before)
			}
		})
	}
}

func TestFramePrecheckReject(t *testing.T) {
	payload := precheckPayload(types.Limits{Execution: 1000})
	tx := types.NewTx(payload)
	for _, amsterdam := range []bool{false, true} {
		newTransition := func(tx *types.Transaction) *stateTransition {
			return framePrecheckTransition(t, tx, amsterdam, NewGasPool(1_000_000))
		}
		check := func(st *stateTransition, rules params.Rules, want error) {
			t.Helper()
			before := *st.gp
			if err := st.preCheckFrame(rules); !errors.Is(err, want) || *st.gp != before {
				t.Fatalf("Amsterdam=%t: got %v want %v, pool %+v", amsterdam, err, want, st.gp)
			}
		}
		st := newTransition(tx)
		rules := st.evm.GetRules()
		inactive := rules
		inactive.IsPtolemyII = false
		check(st, inactive, ErrTxTypeNotSupported)
		st.evm.ChainConfig().ChainID = big.NewInt(999)
		check(st, rules, types.ErrInvalidChainId)
		st = newTransition(tx)
		st.state.SetNonce(payload.Sender, 1, tracing.NonceChangeUnspecified)
		check(st, rules, ErrNonceTooLow)
		bad := *payload
		bad.Nonce = 1
		check(newTransition(types.NewTx(&bad)), rules, ErrNonceTooHigh)
		bad.Nonce = math.MaxUint64
		check(newTransition(types.NewTx(&bad)), rules, types.ErrFrameTxInvalidFormat)
		bad = *payload
		bad.Fees.MaxFee = uint256.NewInt(1)
		check(newTransition(types.NewTx(&bad)), rules, ErrFeeCapTooLow)
		bad = *payload
		bad.BlobVersionedHashes = []common.Hash{{1}}
		check(newTransition(types.NewTx(&bad)), rules, types.ErrFrameTxBlobsNotSupported)
		// Static format errors take priority over the Nano check.
		bad = *payload
		bad.Sender, bad.Frames = types.NanoBlackList[0], nil
		rules.IsNano = true
		check(newTransition(types.NewTx(&bad)), rules, types.ErrFrameTxInvalidFormat)
	}
}

// Mutating a converted message must neither rewrite the source envelope nor
// execute with the original signature hash and different data or prices.
func TestFramePrecheckBinding(t *testing.T) {
	payload := precheckPayload(types.Limits{Execution: 10_000})
	target := common.Address{0xcc}
	proof := make([]byte, params.FrameTxClaimLength+1)
	proof[0] = 1
	payload.Frames = append([]types.Frame{{Mode: types.ModeProof, Target: &target, Value: new(uint256.Int), Data: proof}}, payload.Frames...)
	tx := types.NewTx(payload)
	for name, mutate := range map[string]func(*Message){
		"sender":           func(m *Message) { m.From[0]++ },
		"nonce":            func(m *Message) { m.Nonce++ },
		"transaction hash": func(m *Message) { m.TxHash[0]++ },
		"signature hash":   func(m *Message) { m.FrameSigHash[0]++ },
		"max fee":          func(m *Message) { m.FrameMaxFee.Clear() },
		"tip":              func(m *Message) { m.GasTipCap.Clear() },
		"target":           func(m *Message) { m.Frames[0].Target[0]++ },
		"proof":            func(m *Message) { m.Frames[0].Data[params.FrameTxClaimLength]++ },
		"value":            func(m *Message) { m.Frames[1].Value.SetUint64(1) },
		"gas":              func(m *Message) { m.Frames[1].GasLimits.Execution++ },
		"remove frame":     func(m *Message) { m.Frames = m.Frames[:1] },
	} {
		t.Run(name, func(t *testing.T) {
			st := framePrecheckTransition(t, tx, false, NewGasPool(100_000))
			mutate(st.msg)
			if err := st.preCheckFrame(st.evm.GetRules()); !errors.Is(err, ErrFrameTxInvalidExecution) || st.gp.Used() != 0 {
				t.Fatalf("accepted or charged a modified message: %v", err)
			}
			if *tx.Frames()[0].Target != target || tx.Frames()[0].Data[params.FrameTxClaimLength] != 0 || !tx.Frames()[1].Value.IsZero() {
				t.Fatal("message changed original transaction")
			}
		})
	}
}
