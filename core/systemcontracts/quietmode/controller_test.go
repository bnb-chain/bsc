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
	"bytes"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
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

// The test wallet returns the ABI-encoded ERC-1271 magic value only when the
// entire isValidSignature call matches the calldata hash approved in slot 0.
func testWalletCode() []byte {
	return program.New().
		Op(vm.CALLDATASIZE).Push(0).Push(0).Op(vm.CALLDATACOPY).
		Op(vm.CALLDATASIZE).Push(0).Op(vm.KECCAK256).
		Push(0).Op(vm.SLOAD, vm.EQ).
		Push(common.Hash{0x16, 0x26, 0xba, 0x7e}).Op(vm.MUL).
		Push(0).Op(vm.MSTORE).Return(0, 32).Bytes()
}

// Test the interface between Go and the embedded runtime. Parlia reads the
// storage directly, and the wallet receives approvals encoded by an off-chain signer.
func TestQuietModeController(t *testing.T) {
	controller := systemcontracts.QuietModeControllerAddr
	validator := common.HexToAddress("0x6000")
	wallet := common.HexToAddress("0x6001")
	s, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	s.SetCode(controller, systemcontracts.QuietModeControllerCode(), tracing.CodeChangeUnspecified)
	s.SetCode(wallet, testWalletCode(), tracing.CodeChangeUnspecified)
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
	require.Equal(t, common.Hash{31: 1}, s.GetState(controller, systemcontracts.QuietModeAppointmentSlot))

	// Compute the digest independently. The test wallet only accepts the exact
	// ERC-1271 calldata, including the shortest and longest valid signatures.
	approve := func(operation uint8, expiry, now, deadline int64, signature []byte) {
		t.Helper()
		digest, _, err := apitypes.TypedDataAndHash(apitypes.TypedData{
			Types: apitypes.Types{
				"EIP712Domain": {
					{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
					{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
				},
				"QuietModeApproval": {
					{Name: "appointmentID", Type: "uint256"}, {Name: "sessionID", Type: "uint256"},
					{Name: "operation", Type: "uint8"}, {Name: "previousExpiry", Type: "uint256"},
					{Name: "validAfter", Type: "uint256"}, {Name: "deadline", Type: "uint256"},
				},
			},
			PrimaryType: "QuietModeApproval",
			Domain: apitypes.TypedDataDomain{
				Name: "QuietModeController", Version: "2", ChainId: math.NewHexOrDecimal256(1),
				VerifyingContract: controller.Hex(),
			},
			Message: apitypes.TypedDataMessage{
				"appointmentID": common.Big1, "sessionID": common.Big1,
				"operation": big.NewInt(int64(operation)), "previousExpiry": big.NewInt(expiry),
				"validAfter": big.NewInt(now), "deadline": big.NewInt(deadline),
			},
		})
		require.NoError(t, err)
		input := callData(t, "isValidSignature", []string{"bytes32", "bytes"}, common.BytesToHash(digest), signature)
		s.SetState(wallet, common.Hash{}, crypto.Keccak256Hash(input))
	}

	sig := []byte{0xa5}
	approve(1, 0, start, start+600, sig)
	call(params.SystemAddress, start, callData(t, "activate",
		[]string{"uint256", "uint256", "uint256", "uint256", "bytes"},
		common.Big1, common.Big1, big.NewInt(start), big.NewInt(start+600), sig))
	require.Equal(t, common.Hash{31: 1}, s.GetState(controller, systemcontracts.QuietModeSessionSlot))
	const expiry = start + 7200
	require.True(t, systemcontracts.InQuietSession(s, expiry-1))
	require.False(t, systemcontracts.InQuietSession(s, expiry))

	sig = bytes.Repeat([]byte{0x12, 0x34}, 2048)
	approve(2, expiry, expiry-1800, expiry, sig)
	call(params.SystemAddress, expiry-1800, callData(t, "renew",
		[]string{"uint256", "uint256", "uint256", "uint256", "uint256", "bytes"},
		common.Big1, common.Big1, big.NewInt(expiry), big.NewInt(expiry-1800), big.NewInt(expiry), sig))
	require.Equal(t, common.BigToHash(big.NewInt(expiry+7200)), s.GetState(controller, systemcontracts.QuietModeExpirySlot))
}
