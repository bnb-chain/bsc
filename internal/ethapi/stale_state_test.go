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
	"encoding/json"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/state/snapshot"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
)

// staleReader fails every storage read, like the state of a node without tries
// while the snapshot's disk layer is being replaced.
type staleReader struct{ state.Reader }

func (r staleReader) Storage(common.Address, common.Hash) (common.Hash, error) {
	return common.Hash{}, snapshot.ErrSnapshotStale
}

// staleBackend hands out a failing state for the first `fails` requests.
type staleBackend struct {
	*testBackend
	fails  int
	opened int
	hashes []common.Hash // blocks requested by hash
}

func (b *staleBackend) StateAndHeaderByNumberOrHash(ctx context.Context, blockNrOrHash rpc.BlockNumberOrHash) (*state.StateDB, *types.Header, error) {
	var header *types.Header
	if hash, ok := blockNrOrHash.Hash(); ok {
		b.hashes = append(b.hashes, hash)
		header = b.chain.GetHeaderByHash(hash)
	} else {
		number, _ := blockNrOrHash.Number()
		header, _ = b.HeaderByNumber(ctx, number)
	}
	statedb, err := b.chain.StateAt(header.Root, header.Number, header.Time)
	if err != nil {
		return nil, nil, err
	}
	b.opened++
	if b.opened <= b.fails {
		statedb, err = state.NewWithReader(header.Root, statedb.Database(), staleReader{statedb.Reader()})
	}
	return statedb, header, err
}

var (
	staleContract = common.HexToAddress("0x0000000000000000000000000000000000000bab")
	staleValue    = common.BigToHash(big.NewInt(10))
)

func newStaleBackend(t *testing.T, fails int) *staleBackend {
	genesis := &core.Genesis{
		Config: params.TestChainConfig,
		Alloc: types.GenesisAlloc{
			// Returns the value of slot 1. If it is zero, slot 2 is read as well.
			staleContract: {
				Balance: big.NewInt(1),
				Code:    common.FromHex("0x60015480600a576002545b60005260206000f3"),
				Storage: map[common.Hash]common.Hash{common.BigToHash(big.NewInt(1)): staleValue},
			},
		},
	}
	return &staleBackend{
		testBackend: newTestBackend(t, 3, genesis, ethash.NewFaker(), func(i int, b *core.BlockGen) {}),
		fails:       fails,
	}
}

// Tests that a failed state read is not taken for a zero, that the simulation is
// repeated once on the same block, and that the error is returned if it fails again.
func TestSimulateV1StaleState(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fails, opened int
		wantErr       error
	}{
		{fails: 0, opened: 1},
		{fails: 1, opened: 2},
		{fails: 2, opened: 2, wantErr: snapshot.ErrSnapshotStale},
	} {
		var (
			opts    simOpts
			backend = newStaleBackend(t, tc.fails)
			call    = `{"to":"` + staleContract.Hex() + `","gas":"0xc350"}`
			latest  = rpc.BlockNumberOrHashWithNumber(rpc.LatestBlockNumber)
		)
		// The first run fills in the block number of the overrides
		if err := json.Unmarshal([]byte(`{"blockStateCalls":[
			{"blockOverrides":{"feeRecipient":"0x000000000000000000000000000000000000ffff"},"calls":[`+call+`,`+call+`]},
			{"calls":[`+call+`]}]}`), &opts); err != nil {
			t.Fatal(err)
		}
		results, err := NewBlockChainAPI(backend).SimulateV1(context.Background(), opts, &latest)
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("fails %d: error mismatch: have %v, want %v", tc.fails, err, tc.wantErr)
		}
		if backend.opened != tc.opened {
			t.Errorf("fails %d: state opened %d times, want %d", tc.fails, backend.opened, tc.opened)
		}
		for _, hash := range backend.hashes {
			if want := backend.chain.CurrentBlock().Hash(); hash != want {
				t.Errorf("fails %d: repeated on block %x, want %x", tc.fails, hash, want)
			}
		}
		var calls int
		for _, block := range results {
			for _, res := range block.Calls {
				calls++
				if res.Status != hexutil.Uint64(types.ReceiptStatusSuccessful) || common.BytesToHash(res.ReturnValue) != staleValue {
					t.Errorf("fails %d: call %d: have %v (status %d), want %v", tc.fails, calls, res.ReturnValue, res.Status, staleValue)
				}
			}
		}
		if want := map[bool]int{true: 3, false: 0}[tc.wantErr == nil]; calls != want {
			t.Errorf("fails %d: have %d results, want %d", tc.fails, calls, want)
		}
	}
}

// Tests the same for eth_createAccessList: with a zero in slot 1, the contract would
// read slot 2 as well.
func TestCreateAccessListStaleState(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fails, opened int
		wantErr       error
	}{
		{fails: 0, opened: 1},
		{fails: 1, opened: 2},
		{fails: 2, opened: 2, wantErr: snapshot.ErrSnapshotStale},
	} {
		var (
			from    = common.HexToAddress("0x000000000000000000000000000000000000cafe")
			backend = newStaleBackend(t, tc.fails)
			latest  = rpc.BlockNumberOrHashWithNumber(rpc.LatestBlockNumber)
		)
		res, err := NewBlockChainAPI(backend).CreateAccessList(context.Background(), TransactionArgs{From: &from, To: &staleContract}, &latest, nil)
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("fails %d: error mismatch: have %v, want %v", tc.fails, err, tc.wantErr)
		}
		if backend.opened != tc.opened {
			t.Errorf("fails %d: state opened %d times, want %d", tc.fails, backend.opened, tc.opened)
		}
		if tc.wantErr != nil || res == nil {
			continue
		}
		if list := *res.Accesslist; res.Error != "" || len(list) != 1 || len(list[0].StorageKeys) != 1 {
			t.Errorf("fails %d: have access list %v (error %q), want slot 1 only", tc.fails, list, res.Error)
		}
	}
}
