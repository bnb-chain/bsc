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
	"encoding/hex"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/systemcontracts/quietmode"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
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

func TestQuietModeController(t *testing.T) {
	const approvalTime uint64 = 10000
	controller := common.HexToAddress("0x2009")
	govHub := common.HexToAddress("0x1007")
	system := common.HexToAddress("0xffffFFFfFFffffffffffffffFfFFFfffFFFfFFfE")
	burn := common.HexToAddress("0xdead")
	payer := common.HexToAddress("0x6000")
	wallet := common.HexToAddress("0x6001")
	burnAmount := new(big.Int).Mul(big.NewInt(100_000), big.NewInt(1e18))

	statedb, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	code, err := hex.DecodeString(strings.TrimSpace(quietmode.ControllerCode))
	require.NoError(t, err)
	statedb.SetCode(controller, code, tracing.CodeChangeUnspecified)
	statedb.SetCode(wallet, testWalletCode(), tracing.CodeChangeUnspecified)

	call := func(sender common.Address, time uint64, data []byte) ([]byte, error) {
		ret, _, err := runtime.Call(controller, data, &runtime.Config{
			State: statedb, Origin: sender, Coinbase: payer, GasLimit: 250_000, Time: time,
		})
		return ret, err
	}
	success := func(sender common.Address, time uint64, data []byte) []byte {
		t.Helper()
		ret, err := call(sender, time, data)
		require.NoError(t, err)
		return ret
	}
	reverts := func(sender common.Address, time uint64, data []byte, reason string) {
		t.Helper()
		ret, err := call(sender, time, data)
		require.ErrorIs(t, err, vm.ErrExecutionReverted)
		require.Equal(t, callData(t, reason, nil), ret)
	}
	slot := func(number int64) common.Hash {
		return statedb.GetState(controller, common.BigToHash(big.NewInt(number)))
	}
	checkSession := func(id, expiry, start, renewals int64) {
		require.Equal(t, common.BigToHash(big.NewInt(id)), slot(2))
		require.Equal(t, common.BigToHash(big.NewInt(expiry)), slot(3))
		require.Equal(t, common.BigToHash(big.NewInt(start)), slot(4))
		require.Equal(t, common.BigToHash(big.NewInt(renewals)), slot(5))
	}

	// The client reads these keys directly. Check both their wire layout
	// and the values written by the embedded Solidity runtime.
	require.Equal(t, controller, systemcontracts.QuietModeControllerAddr)
	require.Equal(t, common.Hash{31: 2}, systemcontracts.QuietModeSessionSlot)
	require.Equal(t, common.Hash{31: 3}, systemcontracts.QuietModeExpirySlot)
	require.Equal(t, common.Hash{31: 6}, systemcontracts.QuietModeAppointmentSlot)
	authSlot := crypto.Keccak256Hash(encode(t, []string{"address", "uint256"}, payer, big.NewInt(1)))
	require.Equal(t, authSlot, systemcontracts.QuietModeAuthorizationSlot(payer))
	success(payer, approvalTime, callData(t, "setAuthorization", []string{"bool"}, true))
	require.Equal(t, common.BigToHash(big.NewInt(1)), statedb.GetState(controller, authSlot))
	success(payer, approvalTime, callData(t, "setAuthorization", []string{"bool"}, false))
	require.Equal(t, common.Hash{}, statedb.GetState(controller, authSlot))

	appointmentData := func(candidate common.Address) []byte {
		return callData(t, "updateParam", []string{"string", "bytes"}, "quietModeCouncil",
			encode(t, []string{"address"}, candidate))
	}
	reverts(payer, approvalTime, appointmentData(wallet), "NotGovHub")
	for _, invalid := range []common.Address{{}, payer, controller} {
		reverts(govHub, approvalTime, appointmentData(invalid), "InvalidCouncil")
	}
	reverts(govHub, approvalTime, callData(t, "updateParam", []string{"string", "bytes"}, "quietModeCouncil",
		encode(t, []string{"address", "address"}, wallet, payer)), "InvalidCouncil")
	success(govHub, approvalTime, appointmentData(wallet))
	require.Equal(t, common.BytesToHash(wallet[:]), slot(0))
	require.Equal(t, common.BigToHash(big.NewInt(1)), slot(6))

	approvalDigest := func(appointment, session, expiry, deadline int64, operation uint8) []byte {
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
				"appointmentID": big.NewInt(appointment), "sessionID": big.NewInt(session),
				"operation": big.NewInt(int64(operation)), "previousExpiry": big.NewInt(expiry),
				"validAfter": big.NewInt(deadline - 1800), "deadline": big.NewInt(deadline),
			},
		})
		require.NoError(t, err)
		onChain := success(payer, approvalTime, callData(t, "approvalDigest",
			[]string{"uint256", "uint256", "uint8", "uint256", "uint256", "uint256"},
			big.NewInt(appointment), big.NewInt(session), operation, big.NewInt(expiry), big.NewInt(deadline-1800), big.NewInt(deadline)))
		require.Equal(t, digest, onChain)
		return digest
	}
	approve := func(digest, signature []byte) {
		input := callData(t, "isValidSignature", []string{"bytes32", "bytes"}, common.BytesToHash(digest), signature)
		statedb.SetState(wallet, common.Hash{}, crypto.Keccak256Hash(input))
	}
	const deadline = int64(approvalTime + 600)
	digest := approvalDigest(1, 1, 0, deadline, 1)
	activate := func(signatures []byte) []byte {
		return callData(t, "activate", []string{"uint256", "uint256", "uint256", "uint256", "bytes"},
			big.NewInt(1), big.NewInt(1), big.NewInt(deadline-1800), big.NewInt(deadline), signatures)
	}

	signature := []byte{0xa5}
	approve(digest, signature)
	validActivation := activate(signature)
	reverts(system, approvalTime, validActivation, "ReserveTooLow")
	reserve := new(big.Int).Add(burnAmount, big.NewInt(1))
	statedb.SetBalance(payer, uint256.MustFromBig(reserve), tracing.BalanceChangeUnspecified)
	_, _, err = runtime.Call(controller, nil, &runtime.Config{
		State: statedb, Origin: payer, Value: reserve, GasLimit: 250_000, Time: approvalTime,
	})
	require.NoError(t, err)
	reverts(payer, approvalTime, validActivation, "NotSystemCaller")
	reverts(system, uint64(deadline), validActivation, "InvalidApproval")
	reverts(system, approvalTime, activate([]byte{0xa6}), "InvalidApproval")

	// Enforce the length bounds even if the wallet would approve the call.
	for _, invalid := range [][]byte{nil, make([]byte, 4097)} {
		approve(digest, invalid)
		reverts(system, approvalTime, activate(invalid), "InvalidApproval")
	}
	approve(digest, signature)
	magic := common.Hash{0x16, 0x26, 0xba, 0x7e}
	for _, invalid := range [][]byte{
		program.New().ReturnData(magic[:4]).Bytes(), // short return
		program.New().Mstore(magic[:], 0).Push(32).Push(0).Op(vm.REVERT).Bytes(),
		program.New().Sstore(1, 1).ReturnData(magic[:]).Bytes(), // fails under STATICCALL
	} {
		statedb.SetCode(wallet, invalid, tracing.CodeChangeUnspecified)
		reverts(system, approvalTime, validActivation, "InvalidApproval")
	}
	statedb.SetCode(wallet, testWalletCode(), tracing.CodeChangeUnspecified)
	checkSession(0, 0, 0, 0)
	require.Zero(t, statedb.GetBalance(burn).Sign())
	require.Equal(t, reserve, statedb.GetBalance(controller).ToBig())

	success(system, approvalTime, validActivation)
	start := int64(approvalTime)
	expiry := start + 7200
	checkSession(1, expiry, start, 0)
	require.True(t, systemcontracts.InQuietSession(statedb, uint64(expiry-1)))
	require.False(t, systemcontracts.InQuietSession(statedb, uint64(expiry)))
	require.Equal(t, burnAmount, statedb.GetBalance(burn).ToBig())
	require.Equal(t, big.NewInt(1), statedb.GetBalance(controller).ToBig())
	reverts(system, approvalTime, validActivation, "InvalidActivation")

	renew := func(appointment, previousExpiry int64) []byte {
		const session = int64(1)
		deadline := previousExpiry - 1
		digest := approvalDigest(appointment, session, previousExpiry, deadline, 2)
		signature := bytes.Repeat([]byte{0x12, 0x34}, 2048)
		approve(digest, signature)
		return callData(t, "renew", []string{"uint256", "uint256", "uint256", "uint256", "uint256", "bytes"},
			big.NewInt(appointment), big.NewInt(session), big.NewInt(previousExpiry), big.NewInt(deadline-1800), big.NewInt(deadline),
			signature)
	}
	previousAppointment := renew(1, expiry)
	success(govHub, approvalTime+1, appointmentData(wallet))
	require.Equal(t, common.BigToHash(big.NewInt(2)), slot(6))
	reverts(system, uint64(expiry)-1800, previousAppointment, "InvalidApproval")
	for i := int64(1); i <= 3; i++ {
		request := renew(2, expiry)
		reverts(system, uint64(expiry)-1801, request, "RenewalWindowNotOpen")
		reverts(system, uint64(expiry), request, "InvalidRenewal")
		success(system, uint64(expiry)-1800, request)
		reverts(system, uint64(expiry)-1800, request, "InvalidRenewal")
		expiry += 7200
		checkSession(1, expiry, start, i)
	}
	reverts(system, uint64(expiry)-1800, renew(2, expiry), "InvalidRenewal")
	checkSession(1, start+8*3600, start, 3)
	require.Equal(t, burnAmount, statedb.GetBalance(burn).ToBig())
	require.Equal(t, big.NewInt(1), statedb.GetBalance(controller).ToBig())
}
