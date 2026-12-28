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

package systemcontracts

import (
	"crypto/sha256"
	"fmt"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestQuietModeControllerUpgrade(t *testing.T) {
	fork := uint64(1_800_000_000)
	config := *params.BSCChainConfig
	number := big.NewInt(60_000_000)
	address := common.HexToAddress("0x2009")

	statedb, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	balance := uint256.NewInt(1000)
	statedb.SetBalance(address, balance, tracing.BalanceChangeUnspecified)

	// Neither an unscheduled Ptolemy nor a pre-Ptolemy block installs the controller.
	TryUpdateBuildInSystemContract(&config, number, fork-1, fork, statedb, true)
	require.Empty(t, statedb.GetCode(address))
	config.PtolemyTime = &fork
	TryUpdateBuildInSystemContract(&config, number, fork-2, fork-1, statedb, true)
	require.Empty(t, statedb.GetCode(address))

	TryUpdateBuildInSystemContract(&config, number, fork-1, fork, statedb, true)
	codeHash := sha256.Sum256(statedb.GetCode(address))
	require.Equal(t, "da18d37e32368e35e8670f6f98f3af841cab7704896c5e93b669ab82164ef640", fmt.Sprintf("%x", codeHash))
	require.Equal(t, balance, statedb.GetBalance(address))
	require.Equal(t, uint64(1), statedb.GetNonce(address))

	nextState, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	require.NoError(t, err)
	TryUpdateBuildInSystemContract(&config, new(big.Int).Add(number, common.Big1), fork, fork+1, nextState, true)
	require.Empty(t, nextState.GetCode(address))

	// A private chain can have Ptolemy active at genesis. Install the
	// runtime on block one only, even if the timestamp has already passed.
	config = *params.ParliaTestChainConfig
	config.PtolemyTime = new(uint64)
	require.False(t, IsQuietModeInstallation(&config, common.Big0, 0, fork))
	TryUpdateBuildInSystemContract(&config, common.Big1, fork, fork+1, nextState, true)
	require.Equal(t, QuietModeControllerCode(), nextState.GetCode(address))
	require.False(t, IsQuietModeInstallation(&config, big.NewInt(2), fork, fork+1))
}
