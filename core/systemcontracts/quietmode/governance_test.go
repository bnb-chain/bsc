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
	"slices"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/systemcontracts/pascal"
	"github.com/ethereum/go-ethereum/core/systemcontracts/pasteur"
	"github.com/ethereum/go-ethereum/core/systemcontracts/quietmode"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// Exercise proposals through the actual BSC Governor, Timelock and GovHub.
// GovHub can report a failed appointment in a successful execution receipt.
func TestQuietModeGovernance(t *testing.T) {
	s, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	install := func(address, code string) common.Address {
		addr := common.HexToAddress(address)
		s.SetCode(addr, common.FromHex(strings.TrimSpace(code)), tracing.CodeChangeSystemContractUpgrade)
		return addr
	}
	hub := install(systemcontracts.GovHubContract, pascal.MainnetGovHubContract)
	timelock := install(systemcontracts.TimelockContract, pascal.MainnetTimelockContract)
	governor := install(systemcontracts.GovernorContract, pasteur.MainnetGovernorContract)
	token := install(systemcontracts.GovTokenContract, pascal.MainnetGovTokenContract)
	stakeHub := install(systemcontracts.StakeHubContract, pasteur.MainnetStakeHubContract)
	credit := install("0x5000", pascal.MainnetStakeCreditContract)
	controller := install(systemcontracts.QuietModeControllerAddr.Hex(), quietmode.ControllerCode)
	voter := common.HexToAddress("0x6000")
	block := big.NewInt(100_000_000)
	now := *params.BSCChainConfig.PasteurTime + 1
	call := func(from, to common.Address, value *big.Int, method string, args []string, values ...any) []byte {
		t.Helper()
		data := callData(t, method, args, values...)
		out, _, err := runtime.Call(to, data, &runtime.Config{
			State: s, Origin: from, Coinbase: voter, BlockNumber: block, Time: now, GasLimit: 5_000_000,
			ChainConfig: params.BSCChainConfig, Value: value,
		})
		require.NoErrorf(t, err, "%s on %s returned %x", method, to, out)
		return out
	}
	for _, addr := range []common.Address{token, timelock, governor} {
		call(voter, addr, nil, "initialize", nil)
	}
	// Bootstrap one voter with enough delegated govBNB for quorum.
	stake := new(big.Int).Mul(big.NewInt(11_000_000), big.NewInt(params.Ether))
	s.SetBalance(stakeHub, uint256.MustFromBig(stake), tracing.BalanceChangeUnspecified)
	call(stakeHub, credit, stake, "initialize", []string{"address", "string"}, voter, "validator")
	call(stakeHub, token, nil, "sync", []string{"address", "address"}, credit, voter)
	call(voter, token, nil, "delegate", []string{"address"}, voter)

	propose := func(wallet common.Address) []*types.Log {
		t.Helper()
		block.Add(block, common.Big1)
		value := encode(t, []string{"address"}, wallet)
		update := callData(t, "updateParam", []string{"string", "bytes", "address"}, "quietModeCouncil", value, controller)
		id := new(big.Int).SetBytes(call(voter, governor, nil, "propose", []string{"address[]", "uint256[]", "bytes[]", "string"},
			[]common.Address{hub}, []*big.Int{common.Big0}, [][]byte{update}, "Appoint the Quiet Mode Guardian Council"))
		advance := func(method string) {
			block.SetBytes(call(voter, governor, nil, method, []string{"uint256"}, id))
			block.Add(block, common.Big1)
		}
		advance("proposalSnapshot")
		call(voter, governor, nil, "castVote", []string{"uint256", "uint8"}, id, uint8(1))
		advance("proposalDeadline")
		call(voter, governor, nil, "queue", []string{"uint256"}, id)
		now += new(big.Int).SetBytes(call(voter, timelock, nil, "getMinDelay", nil)).Uint64()
		start := len(s.Logs())
		call(voter, governor, nil, "execute", []string{"uint256"}, id)
		return s.Logs()[start:]
	}
	check := func(wallet common.Address, epoch int64) {
		t.Helper()
		require.Equal(t, wallet, common.BytesToAddress(call(voter, controller, nil, "council", nil)))
		require.Equal(t, big.NewInt(epoch), new(big.Int).SetBytes(call(voter, controller, nil, "approvalEpoch", nil)))
	}
	appoint := func(wallet common.Address, epoch int64) {
		t.Helper()
		logs := propose(wallet)
		i := slices.IndexFunc(logs, func(l *types.Log) bool { return l.Address == controller })
		require.GreaterOrEqual(t, i, 0)
		require.Equal(t, []common.Hash{
			crypto.Keccak256Hash([]byte("CouncilAppointed(uint256,address)")),
			common.BigToHash(big.NewInt(epoch)), common.BytesToHash(wallet[:]),
		}, logs[i].Topics)
		require.Empty(t, logs[i].Data)
		check(wallet, epoch)
	}

	first := common.HexToAddress("0x6001")
	s.SetCode(first, []byte{byte(vm.STOP)}, tracing.CodeChangeUnspecified)
	appoint(first, 1)

	// A failed appointment must leave the active wallet and approval epoch unchanged.
	logs := propose(common.Address{})
	i := slices.IndexFunc(logs, func(l *types.Log) bool { return l.Address == hub })
	require.GreaterOrEqual(t, i, 0)
	require.Equal(t, []common.Hash{crypto.Keccak256Hash([]byte("failReasonWithBytes(bytes)"))}, logs[i].Topics)
	require.Equal(t, encode(t, []string{"bytes"}, callData(t, "InvalidCouncil", nil)), logs[i].Data)
	require.False(t, slices.ContainsFunc(logs, func(l *types.Log) bool { return l.Address == controller }))
	check(first, 1)
	second := common.HexToAddress("0x6002")
	s.SetCode(second, []byte{byte(vm.STOP)}, tracing.CodeChangeUnspecified)
	appoint(second, 2)
}
