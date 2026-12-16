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

package tests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
)

// frameVector is a lossless projection of the inputs used for these cases.
// TxBytes is the original signed envelope, not a re-created transaction.
type frameVector struct {
	ID       string
	TxBytes  hexutil.Bytes
	Env      *stEnv
	Pre      types.GenesisAlloc
	Expected map[string]frameObservation
}

// Receipt is the consensus encoding. It commits to the payer and each
// frame's status, execution gas, state gas and logs in order.
type frameObservation struct {
	Error    string `json:",omitempty"`
	Gas      uint64 `json:",omitempty"`
	Hash     string `json:",omitempty"`
	SigHash  string `json:",omitempty"`
	Sender   string `json:",omitempty"`
	Receipt  string `json:",omitempty"`
	Root     string `json:",omitempty"`
	Logs     string `json:",omitempty"`
	System   string `json:",omitempty"`
	Coinbase string `json:",omitempty"`
	EIP8151  bool
}

func (o *frameObservation) run(t *testing.T, config *params.ChainConfig, v *frameVector) error {
	t.Helper()
	n, time := new(big.Int), uint64(1)
	if v.Env != nil {
		n.SetUint64(v.Env.Number)
		time = v.Env.Timestamp
	}
	rules := config.Rules(n, true, time)
	switch fmt.Sprintf("%T", vm.ActivePrecompiledContracts(rules)[common.Address{19: 1}]) {
	case "*vm.ecrecover8151":
		o.EIP8151 = true
	case "*vm.ecrecover":
	default:
		t.Fatalf("%s: unrecognized ECRECOVER implementation", v.ID)
	}
	var tx types.Transaction
	if err := tx.UnmarshalBinary(v.TxBytes); err != nil {
		return err
	}
	raw, err := tx.MarshalBinary()
	if err != nil || !bytes.Equal(raw, v.TxBytes) {
		t.Fatalf("%s: transaction did not round-trip: %v", v.ID, err)
	}
	signer := types.MakeSigner(config, n, time)
	o.Hash = tx.Hash().Hex()
	o.SigHash = signer.Hash(&tx).Hex()
	sender, err := types.Sender(signer, &tx)
	if err != nil {
		return err
	}
	o.Sender = sender.Hex()
	if v.Env == nil {
		o.Gas, err = frameFixtureIntrinsic(&tx, rules)
		return err
	}
	env := v.Env
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	st := MakePreState(db, v.Pre, false, rawdb.HashScheme)
	defer st.Close()
	header := &types.Header{
		Number: n, Time: env.Timestamp, BaseFee: env.BaseFee, GasLimit: env.GasLimit,
		Difficulty: env.Difficulty, ExcessBlobGas: env.ExcessBlobGas, SlotNumber: env.SlotNumber,
	}
	if env.Random != nil {
		header.MixDigest = common.BigToHash(env.Random)
		header.Difficulty = new(big.Int)
	}
	bc := core.NewEVMBlockContext(header, &dummyChain{config: config}, &env.Coinbase)
	bc.GetHash = vmTestBlockHash
	evm := vm.NewEVM(bc, st.StateDB, config, vm.Config{})
	defer evm.Release()
	msg, err := core.TransactionToMessage(&tx, signer, env.BaseFee)
	if err != nil {
		return err
	}
	st.StateDB.SetTxContext(tx.Hash(), 0, 1)
	result, err := core.ApplyMessage(evm, msg, core.NewGasPool(bc.GasLimit))
	if err != nil {
		return err
	}
	receipt := core.MakeReceipt(evm, result, st.StateDB, n, common.Hash{}, env.Timestamp, &tx, result.UsedGas, nil)
	raw, err = receipt.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	o.Receipt = hexutil.Encode(raw)
	o.Gas = result.UsedGas
	o.Root = st.StateDB.IntermediateRoot(rules).Hex()
	o.Logs = rlpHash(st.StateDB.Logs()).Hex()
	o.System = st.StateDB.GetBalance(common.HexToAddress("0xfffffffffffffffffffffffffffffffffffffffe")).String()
	o.Coinbase = st.StateDB.GetBalance(env.Coinbase).String()
	return nil
}

func TestFrameEELS(t *testing.T) {
	// The release runner overlays this test onto an unmodified Geth tree.
	// Only the pinned sample is needed for normal offline BSC test runs.
	path := os.Getenv("FRAME_EELS_INPUT")
	full := path != ""
	if !full {
		path = "frame8141/testdata/hegota.json"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []frameVector
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 || (!full && len(vectors) != 14) {
		t.Fatalf("unexpected frame fixture count %d", len(vectors))
	}
	profiles := []string{"PtolemyII", "PtolemyIIAmsterdam"}
	if full && Forks["Bogota"] != nil {
		profiles = []string{"Bogota"}
	}
	for i := range vectors {
		v := &vectors[i]
		for _, name := range profiles {
			config := Forks[name]
			if config == nil {
				t.Fatalf("missing profile %s", name)
			}
			var got frameObservation
			if err := got.run(t, config, v); err != nil {
				got.Error = err.Error()
			}
			if full {
				encoded, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				fmt.Printf("EELS %d %s %s\n", i, name, encoded)
			} else if want, ok := v.Expected[name]; !ok || got != want {
				t.Errorf("%s %s: got %+v, want %+v", v.ID, name, got, want)
			}
		}
	}
}
