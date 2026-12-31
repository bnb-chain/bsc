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

package quietmode_test

import (
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func encode(t *testing.T, names []string, values ...any) []byte {
	t.Helper()
	var arguments abi.Arguments
	for _, name := range names {
		typ, err := abi.NewType(name, "", nil)
		require.NoError(t, err)
		arguments = append(arguments, abi.Argument{Type: typ})
	}
	data, err := arguments.Pack(values...)
	require.NoError(t, err)
	return data
}

func callData(t *testing.T, method string, names []string, values ...any) []byte {
	t.Helper()
	selector := crypto.Keccak256([]byte(method + "(" + strings.Join(names, ",") + ")"))[:4]
	return append(selector, encode(t, names, values...)...)
}

// Parlia reads the council, session and validator grants directly from storage.
func TestQuietModeController(t *testing.T) {
	controller := systemcontracts.QuietModeControllerAddr
	validator := common.HexToAddress("0x6000")
	wallet := common.HexToAddress("0x6001")
	s, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	s.SetCode(controller, systemcontracts.QuietModeControllerCode(), tracing.CodeChangeUnspecified)
	s.SetCode(wallet, []byte{byte(vm.STOP)}, tracing.CodeChangeUnspecified)
	reserve := new(big.Int).Mul(big.NewInt(100_000), big.NewInt(params.Ether))
	s.SetBalance(controller, uint256.MustFromBig(reserve), tracing.BalanceChangeUnspecified)
	call := func(sender common.Address, now int64, data []byte) {
		t.Helper()
		ret, _, err := runtime.Call(controller, data, &runtime.Config{
			State: s, Origin: sender, GasLimit: 1_000_000, Time: uint64(now),
		})
		require.NoErrorf(t, err, "controller returned %x", ret)
	}

	const start = 10_000
	call(validator, start, callData(t, "setAuthorization", []string{"bool"}, true))
	require.Equal(t, common.Hash{31: 1}, s.GetState(controller, systemcontracts.QuietModeAuthorizationSlot(validator)))
	call(common.HexToAddress(systemcontracts.GovHubContract), start, callData(t, "updateParam",
		[]string{"string", "bytes"}, "quietModeCouncil", encode(t, []string{"address"}, wallet)))
	require.Equal(t, common.Hash{31: 1}, s.GetState(controller, systemcontracts.QuietModeApprovalEpochSlot))

	require.Equal(t, wallet, systemcontracts.QuietModeCouncil(s))
	activation := callData(t, "activate", []string{"uint256", "uint256"}, common.Big1, common.Big1)
	_, _, err = runtime.Call(controller, activation, &runtime.Config{
		State: s, Origin: validator, GasLimit: 1_000_000, Time: start,
	})
	require.ErrorIs(t, err, vm.ErrExecutionReverted)
	call(wallet, start, activation)
	require.Equal(t, common.Hash{31: 1}, s.GetState(controller, systemcontracts.QuietModeSessionSlot))
	const expiry = start + 7200
	require.True(t, systemcontracts.InQuietSession(s, expiry-1))
	require.False(t, systemcontracts.InQuietSession(s, expiry))

	call(wallet, expiry-1800, callData(t, "renew",
		[]string{"uint256", "uint256", "uint256"}, common.Big1, common.Big1, big.NewInt(expiry)))
	require.Equal(t, common.BigToHash(big.NewInt(expiry+7200)), s.GetState(controller, systemcontracts.QuietModeExpirySlot))
}
