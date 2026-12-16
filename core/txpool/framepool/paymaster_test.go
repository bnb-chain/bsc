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

package framepool

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// Exercise both constructors so the tests use the actual immutable layout
// without depending on the matching offsets in the pool implementation.
func deployPaymaster(t *testing.T, db *state.StateDB, owner common.Address) (common.Address, common.Address) {
	t.Helper()
	raw, err := os.ReadFile("testdata/canonical_paymaster.json")
	require.NoError(t, err)
	var code struct{ Paymaster, Helper hexutil.Bytes }
	require.NoError(t, json.Unmarshal(raw, &code))
	require.Equal(t, common.HexToHash("0xcbf913937a0704ae13a3fa8ba8ae23cba267d2ea76b6a90f37df56bdb59df49f"), common.Hash(sha256.Sum256(code.Paymaster)))
	require.Equal(t, common.HexToHash("0xa4f0e752a9516ca3a7136e46ec06d7afb4ab5aa184e46351ff034a7b82a8b51b"), common.Hash(sha256.Sum256(code.Helper)))
	cfg := &runtime.Config{State: db, Origin: poolAddress(t, 33)}
	_, helper, _, err := runtime.Create(code.Helper, cfg)
	require.NoError(t, err)
	input := code.Paymaster
	for _, arg := range []common.Address{owner, helper, params.Secp256k1VerifierAddress} {
		input = append(input, common.LeftPadBytes(arg[:], common.HashLength)...)
	}
	_, payer, _, err := runtime.Create(input, cfg)
	require.NoError(t, err)
	db.SetBalance(payer, uint256.NewInt(1e18), tracing.BalanceChangeUnspecified)
	require.Equal(t, types.AddressClaimKey(owner), db.GetState(payer, ownerSlot))
	return payer, helper
}

func sponsoredPayment(t *testing.T, senderID, ownerID int, payer common.Address, fee, tip uint64, alter func(*types.FrameTx)) *types.Transaction {
	t.Helper()
	return signedPoolTx(t, senderID, ownerID, 0, 0, tip, nil, func(tx *types.FrameTx) {
		tx.Frames[3].Target = &payer
		tx.Frames[3].GasLimits.State = 0
		tx.Fees.MaxFee = uint256.NewInt(fee)
		if alter != nil {
			alter(tx)
		}
	})
}

func TestCanonicalPaymaster(t *testing.T) {
	var payer, helper common.Address
	owner := poolAddress(t, 20)
	pool, chain, _ := setupFramePool(t, 10, func(db *state.StateDB) {
		payer, helper = deployPaymaster(t, db, owner)
	})
	head := chain.CurrentBlock()
	db, err := chain.StateAt(head.Root, head.Number, head.Time)
	require.NoError(t, err)
	valid := sponsoredPayment(t, 1, 20, payer, 20000000, 2, nil)
	addPoolTx(t, pool, valid, nil)
	entry := pool.all[valid.Hash()]
	require.True(t, entry.canonicalPaymaster)
	require.Contains(t, entry.dependencies.slots[payer], ownerSlot)
	require.Equal(t, dependencyCode, entry.dependencies.accounts[helper])
	require.Equal(t, dependencyBalance|dependencyCode, entry.dependencies.accounts[payer])

	for _, tc := range []struct {
		name string
		addr common.Address
		pos  int
	}{
		{"main byte", payer, 900},
		{"helper padding", payer, 232},
		{"other helper reference", payer, 595},
		{"verifier", payer, 204},
		{"other verifier reference", payer, 469},
		{"helper byte", helper, 81},
		{"helper self", helper, 32},
		{"missing helper", helper, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := db.Copy()
			code := bytes.Clone(state.GetCode(tc.addr))
			if tc.pos < 0 {
				code = nil
			} else {
				code[tc.pos] ^= 1
			}
			state.SetCode(tc.addr, code, tracing.CodeChangeUnspecified)
			_, match := paymasterHelper(state, payer)
			require.False(t, match)
			_, err := simulate(chain.Config(), head, state, valid, entry.prefix)
			require.ErrorIs(t, err, ErrTraceViolation)
		})
	}
	check := func(t *testing.T, tx *types.Transaction) {
		t.Helper()
		_, match := canonicalPayment(db, entry.prefix, *tx.FrameSender(), tx.Frames(), pool.signer.Hash(tx))
		require.False(t, match)
		_, err := simulate(chain.Config(), head, db, tx, entry.prefix)
		require.Error(t, err)
	}
	t.Run("wrong owner", func(t *testing.T) {
		check(t, sponsoredPayment(t, 1, 21, payer, 20000000, 2, nil))
	})
	t.Run("nonempty pay", func(t *testing.T) {
		check(t, sponsoredPayment(t, 1, 20, payer, 20000000, 2, func(tx *types.FrameTx) {
			tx.Frames[3].Data = []byte{1}
		}))
	})
	t.Run("owner signed a different valid message", func(t *testing.T) {
		other := pool.signer.Hash(sponsoredPayment(t, 1, 20, payer, 30000000, 3, nil))
		tx := sponsoredPayment(t, 1, 20, payer, 20000000, 2, func(tx *types.FrameTx) {
			copy(tx.Frames[1].Data[32:64], other[:])
		})
		signProofFrame(t, &tx.Frames()[1], other, poolKey(t, 20))
		require.NoError(t, pool.verifyProtocolClaims(tx, head, entry.prefix))
		check(t, tx)
	})
	t.Run("forged proof", func(t *testing.T) {
		tx := sponsoredPayment(t, 1, 20, payer, 20000000, 2, nil)
		tx.Frames()[1].Data[66] ^= 1
		_, err := simulate(chain.Config(), head, db, tx, entry.prefix)
		require.ErrorIs(t, err, core.ErrFrameTxInvalidExecution)
	})
}
