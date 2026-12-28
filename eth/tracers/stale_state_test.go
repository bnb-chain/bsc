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

package tracers

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/state/snapshot"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/eth/tracers/logger"
	"github.com/ethereum/go-ethereum/internal/ethapi"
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
}

func (b *staleBackend) StateAtBlock(ctx context.Context, block *types.Block, base *state.StateDB, readOnly bool, preferDisk bool) (*state.StateDB, StateReleaseFunc, error) {
	statedb, release, err := b.testBackend.StateAtBlock(ctx, block, base, readOnly, preferDisk)
	if err != nil {
		return nil, nil, err
	}
	b.opened++
	if b.opened <= b.fails {
		statedb, err = state.NewWithReader(block.Root(), statedb.Database(), staleReader{statedb.Reader()})
	}
	return statedb, release, err
}

// StateAtTransaction supports the first transaction of a block only, its state is the parent's.
func (b *staleBackend) StateAtTransaction(ctx context.Context, block *types.Block, txIndex int) (*types.Transaction, vm.BlockContext, *state.StateDB, StateReleaseFunc, error) {
	if txIndex != 0 {
		return nil, vm.BlockContext{}, nil, nil, errors.New("not supported")
	}
	statedb, release, err := b.StateAtBlock(ctx, b.chain.GetBlock(block.ParentHash(), block.NumberU64()-1), nil, true, false)
	return block.Transactions()[0], core.NewEVMBlockContext(block.Header(), b.chain, nil), statedb, release, err
}

// Tests that a failed state read is not taken for a zero, that the trace is repeated
// once, and that the error is returned if it fails again.
func TestTraceStaleState(t *testing.T) {
	// A tracer that takes the way of the JS tracers through traceBlockParallel
	parallel := "staleStateTestTracer"
	DefaultDirectory.Register(parallel, func(*Context, json.RawMessage, *params.ChainConfig) (*Tracer, error) {
		l := logger.NewStructLogger(nil)
		return &Tracer{Hooks: l.Hooks(), GetResult: l.GetResult, Stop: l.Stop}, nil
	}, true)

	var (
		contract = common.HexToAddress("0x0000000000000000000000000000000000000bab")
		value    = common.BigToHash(big.NewInt(10))
		accounts = newAccounts(1)
		signer   = types.HomesteadSigner{}
		txHash   common.Hash
	)
	backend := newTestBackend(t, 1, &core.Genesis{
		Config: params.TestChainConfig,
		Alloc: types.GenesisAlloc{
			accounts[0].addr: {Balance: big.NewInt(params.Ether)},
			// Returns the value of slot 1
			contract: {
				Balance: big.NewInt(1),
				Code:    common.FromHex("0x60015460005260206000f3"),
				Storage: map[common.Hash]common.Hash{common.BigToHash(big.NewInt(1)): value},
			},
		},
	}, func(i int, b *core.BlockGen) {
		for nonce := uint64(0); nonce < 2; nonce++ {
			tx, _ := types.SignTx(types.NewTx(&types.LegacyTx{Nonce: nonce, To: &contract, Gas: 50000, GasPrice: b.BaseFee()}), signer, accounts[0].key)
			b.AddTx(tx)
			if nonce == 0 {
				txHash = tx.Hash()
			}
		}
	})
	defer backend.teardown()

	ctx, latest := context.Background(), rpc.BlockNumberOrHashWithNumber(rpc.LatestBlockNumber)
	for _, method := range []struct {
		name  string
		calls int
		trace func(api *API) (interface{}, error)
	}{
		{"call", 1, func(api *API) (interface{}, error) {
			return api.TraceCall(ctx, ethapi.TransactionArgs{To: &contract}, &latest, nil)
		}},
		{"transaction", 1, func(api *API) (interface{}, error) { return api.TraceTransaction(ctx, txHash, nil) }},
		{"block", 2, func(api *API) (interface{}, error) { return api.TraceBlockByNumber(ctx, 1, nil) }},
		{"block in parallel", 2, func(api *API) (interface{}, error) {
			return api.TraceBlockByNumber(ctx, 1, &TraceConfig{Tracer: &parallel})
		}},
	} {
		for _, tc := range []struct {
			fails, opened int
			wantErr       error
		}{
			{fails: 0, opened: 1},
			{fails: 1, opened: 2},
			{fails: 2, opened: 2, wantErr: snapshot.ErrSnapshotStale},
		} {
			b := &staleBackend{testBackend: backend, fails: tc.fails}
			res, err := method.trace(NewAPI(b))
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("%s, fails %d: error mismatch: have %v, want %v", method.name, tc.fails, err, tc.wantErr)
			}
			if b.opened != tc.opened {
				t.Errorf("%s, fails %d: state opened %d times, want %d", method.name, tc.fails, b.opened, tc.opened)
			}
			if tc.wantErr != nil {
				continue
			}
			blob, _ := json.Marshal(res)
			if have := strings.Count(string(blob), `"returnValue":"`+value.Hex()+`"`); have != method.calls {
				t.Errorf("%s, fails %d: %d calls with the right value, want %d", method.name, tc.fails, have, method.calls)
			}
		}
	}
}
