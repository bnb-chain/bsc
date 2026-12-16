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

package vm

import (
	"bytes"
	"maps"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"
)

// verifierProbe forwards its exact input to child and returns a 32-byte
// success flag followed by all return data, including on child failure.
func verifierProbe(child common.Address) []byte {
	code := []byte{
		byte(CALLDATASIZE), byte(PUSH0), byte(PUSH0), byte(CALLDATACOPY),
		byte(PUSH0), byte(PUSH0), byte(CALLDATASIZE), byte(PUSH0), byte(PUSH20),
	}
	code = append(code, child[:]...)
	return append(code, byte(GAS), byte(STATICCALL), byte(PUSH0), byte(MSTORE),
		byte(RETURNDATASIZE), byte(PUSH0), byte(PUSH1), 32, byte(RETURNDATACOPY),
		byte(RETURNDATASIZE), byte(PUSH1), 32, byte(ADD), byte(PUSH0), byte(RETURN))
}

func runVerifierProbe(evm *EVM, child common.Address, input []byte) ([]byte, error) {
	verifier := common.Address{0x42}
	evm.FrameContext = &FrameContext{Frames: []types.Frame{{Mode: types.ModeProof, Target: &verifier}}}
	evm.StateDB.SetCode(verifier, verifierProbe(child), tracing.CodeChangeUnspecified)
	out, _, err := evm.StaticCall(params.FrameTxEntryPoint, verifier, input, NewFrameGasBudget(1_000_000, 0))
	return out, err
}

func TestPureContextPrecompiles(t *testing.T) {
	allowed := []common.Address{common.HexToAddress("0x100")}
	for i := byte(1); i <= 0x11; i++ {
		allowed = append(allowed, common.Address{19: i})
	}
	for i := byte(0x64); i <= 0x69; i++ {
		allowed = append(allowed, common.Address{19: i})
	}
	asset := common.HexToAddress("0xca52000000000000000000000000000000000001")
	stable, unknown := asset, asset
	stable[10], unknown[10] = cas20VariantStablecoin, cas20VariantMax+1
	blocked := []common.Address{
		common.HexToAddress("0x70"), CAS20FactoryAddress, CAS20PolicyRegistryAddress,
		CAS20ActivationRegistryAddress, asset, stable,
	}
	for _, amsterdam := range []bool{false, true} {
		evm := verifierTestEVM(t, true, amsterdam)
		evm.SetPrecompileCache(NewPrecompileCache())
		for _, addr := range append(allowed, blocked...) {
			require.True(t, evm.IsPrecompile(addr), "missing %s", addr)
			// Even with code installed, no active precompile may serve as
			// the verifier itself.
			evm.StateDB.SetCode(addr, []byte{byte(STOP)}, tracing.CodeChangeUnspecified)
			evm.FrameContext = &FrameContext{Frames: []types.Frame{{
				Mode: types.ModeProof, Target: &addr, Data: bytes.Repeat([]byte{1}, 64), GasLimits: types.Limits{Execution: 100_000},
			}}}
			require.False(t, evm.VerifyFrameClaim(false), "direct %s", addr)
		}
		for pass := 0; pass < 2; pass++ {
			for _, addr := range allowed {
				out, err := runVerifierProbe(evm, addr, nil)
				require.NoError(t, err, "child %s", addr)
				require.GreaterOrEqual(t, len(out), 32)
				if addr[19] == 0x64 || addr[19] == 0x65 {
					require.Zero(t, common.Hash(out[:32]), "deprecated %s", addr)
				}
			}
			for _, addr := range append(blocked, unknown, common.Address{19: 0x12}, params.Secp256k1VerifierAddress, params.LeanSphincsVerifierAddress) {
				_, err := runVerifierProbe(evm, addr, nil)
				require.Error(t, err, "child %s", addr)
				require.False(t, evm.StateDB.AddressInAccessList(addr))
			}
		}
		// State overrides can also disable entries after the table is built.
		addr := common.Address{19: 1}
		overrides := maps.Clone(evm.precompiles)
		overrides[addr], overrides[asset] = DisabledPrecompile, DisabledPrecompile
		evm.SetPrecompiles(overrides)
		for _, disabled := range []common.Address{addr, asset} {
			require.False(t, evm.IsPrecompile(disabled))
			_, err := runVerifierProbe(evm, disabled, nil)
			require.Error(t, err)
		}
	}
}

func TestPureContextContractClaim(t *testing.T) {
	for _, amsterdam := range []bool{false, true} {
		evm := verifierTestEVM(t, true, amsterdam)
		verifier := common.Address{0x42}
		evm.StateDB.AddAddressToAccessList(verifier)
		cold := params.ColdAccountAccessCostEIP2929
		if amsterdam {
			cold = params.ColdAccountAccessAmsterdam
		}
		frame := types.Frame{Mode: types.ModeProof, Target: &verifier, Data: bytes.Repeat([]byte{1}, 64), GasLimits: types.Limits{Execution: cold}}
		evm.FrameContext = &FrameContext{Frames: []types.Frame{frame}}
		require.False(t, evm.VerifyFrameClaim(false))
		evm.StateDB.SetCode(verifier, []byte{byte(STOP)}, tracing.CodeChangeUnspecified)
		require.True(t, evm.VerifyFrameClaim(false))
		evm.FrameContext.Frames[0].GasLimits.Execution--
		require.False(t, evm.VerifyFrameClaim(false))
		evm.FrameContext.Frames[0].GasLimits.Execution = 100_000
		for _, tc := range []struct {
			name string
			code []byte
			want bool
		}{
			{"returns false", []byte{byte(PUSH1), 32, byte(PUSH0), byte(RETURN)}, true},
			{"revert", []byte{byte(PUSH0), byte(PUSH0), byte(REVERT)}, false},
			{"7702", types.AddressToDelegation(common.Address{9}), false},
			{"7851", types.AddressToEIP7851Delegation(common.Address{9}), false},
			{"storage", []byte{byte(PUSH0), byte(SLOAD)}, false},
			{"timestamp", []byte{byte(TIMESTAMP)}, false},
			{"transient storage", []byte{byte(PUSH0), byte(TLOAD)}, false},
			{"caller", []byte{byte(CALLER)}, false},
			{"state write", []byte{byte(PUSH0), byte(PUSH0), byte(SSTORE)}, false},
		} {
			evm.StateDB.SetCode(verifier, tc.code, tracing.CodeChangeUnspecified)
			require.Equal(t, tc.want, evm.VerifyFrameClaim(false), tc.name)
			require.Equal(t, tc.want, evm.VerifyFrameClaim(true), tc.name)
		}
		_, warm := evm.StateDB.SlotInAccessList(verifier, common.Hash{})
		require.False(t, warm)
		require.True(t, evm.StateDB.AddressInAccessList(verifier))
	}
}

func TestPureContextDoubleSignEvidence(t *testing.T) {
	tc := doubleSignSlashFixture()
	input := common.Hex2Bytes(tc.Input)
	expected := common.Hex2Bytes(tc.Expected)
	require.Len(t, expected, 52)
	for _, amsterdam := range []bool{false, true} {
		evm := verifierTestEVM(t, true, amsterdam)
		evm.SetPrecompileCache(NewPrecompileCache())
		for i := int64(1); i <= 3; i++ {
			evm.chainConfig.ChainID = big.NewInt(100 + i)
			evm.Context.BlockNumber = big.NewInt(999 + i)
			evm.Context.Time = uint64(i)
			evm.StateDB.SetState(common.Address{19: 0x68}, common.Hash{}, common.BigToHash(big.NewInt(i)))
			out, err := runVerifierProbe(evm, common.Address{19: 0x68}, input)
			require.NoError(t, err)
			require.Equal(t, append(common.LeftPadBytes([]byte{1}, 32), expected...), out)
			if i == 2 {
				evm.SetPrecompileCache(nil)
			}
		}
	}
}

func TestPureContextBLS(t *testing.T) {
	tests, err := loadJson("blsSignatureVerify")
	require.NoError(t, err)
	input := common.Hex2Bytes(tests[0].Input) // msg || signature || public key
	require.Len(t, input, 176)
	claim := append(crypto.Keccak256(input[128:]), input...)
	// Bind key to keccak256(public key) and forward msg || proof to 0x66.
	// Reject unless STATICCALL succeeds with exactly the byte 0x01.
	code := []byte{
		byte(CALLDATASIZE), byte(PUSH1), 208, byte(EQ),
		byte(PUSH1), 48, byte(PUSH1), 160, byte(PUSH0), byte(CALLDATACOPY),
		byte(PUSH1), 48, byte(PUSH0), byte(KECCAK256), byte(PUSH0), byte(CALLDATALOAD), byte(EQ), byte(AND),
		byte(PUSH1), 176, byte(PUSH1), 32, byte(PUSH0), byte(CALLDATACOPY),
		byte(PUSH1), 1, byte(PUSH0), byte(PUSH1), 176, byte(PUSH0), byte(PUSH1), 0x66, byte(GAS), byte(STATICCALL), byte(AND),
		byte(RETURNDATASIZE), byte(PUSH1), 1, byte(EQ), byte(AND),
		byte(PUSH0), byte(MLOAD), byte(PUSH1), 248, byte(SHR), byte(PUSH1), 1, byte(EQ), byte(AND),
	}
	code = append(code, byte(PUSH1), byte(len(code)+6), byte(JUMPI), byte(PUSH0), byte(PUSH0), byte(REVERT), byte(JUMPDEST), byte(STOP))
	for _, amsterdam := range []bool{false, true} {
		evm := verifierTestEVM(t, true, amsterdam)
		evm.SetPrecompileCache(NewPrecompileCache())
		verifier := common.Address{0x33}
		evm.StateDB.SetCode(verifier, code, tracing.CodeChangeUnspecified)
		evm.FrameContext = &FrameContext{Frames: []types.Frame{{Mode: types.ModeProof, Target: &verifier, GasLimits: types.Limits{Execution: 100_000}}}}
		frame := &evm.FrameContext.Frames[0]
		frame.Data = bytes.Clone(claim)
		require.True(t, evm.VerifyFrameClaim(false))
		require.True(t, evm.VerifyFrameClaim(false))
		frame.Data[0] ^= 1
		require.False(t, evm.VerifyFrameClaim(false))
		frame.Data[0] ^= 1
		frame.Data[32] ^= 1
		require.False(t, evm.VerifyFrameClaim(false))
		other := bytes.Clone(frame.Data[32:])
		frame.Data = claim[:len(claim)-1]
		require.False(t, evm.VerifyFrameClaim(false))
		out, err := runVerifierProbe(evm, common.Address{19: 0x66}, other)
		require.NoError(t, err)
		require.Equal(t, common.LeftPadBytes([]byte{1}, 32), out, "wrong signature should succeed with empty data")
	}
}

// BSC does not activate EIP-8151 with PtolemyII or Amsterdam. ECRECOVER
// remains an input-only precompile even after a signer adopts EIP-7851.
func TestPureContextRecoverAfterMigration(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	signer := crypto.PubkeyToAddress(key.PublicKey)
	msg := crypto.Keccak256([]byte("pre-migration signature"))
	sig, err := crypto.Sign(msg, key)
	require.NoError(t, err)
	input := bytes.Join([][]byte{msg, common.LeftPadBytes([]byte{27 + sig[64]}, 32), sig[:64]}, nil)
	one := common.LeftPadBytes([]byte{1}, 32)
	p256, err := loadJson("p256Verify")
	require.NoError(t, err)
	for _, amsterdam := range []bool{false, true} {
		evm := verifierTestEVM(t, true, amsterdam)
		evm.StateDB.SetCode(signer, types.AddressToEIP7851Delegation(common.Address{9}), tracing.CodeChangeUnspecified)
		out, err := runVerifierProbe(evm, common.Address{19: 1}, input)
		require.NoError(t, err)
		require.Equal(t, append(one, common.LeftPadBytes(signer[:], 32)...), out)
		out, err = runVerifierProbe(evm, common.HexToAddress("0x100"), common.Hex2Bytes(p256[0].Input))
		require.NoError(t, err)
		require.Equal(t, append(one, one...), out)
	}
}
