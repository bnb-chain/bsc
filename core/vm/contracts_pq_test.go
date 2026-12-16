package vm

import (
	"bytes"
	"crypto/rand"
	"math/big"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa44"
	"github.com/cloudflare/circl/sign/slhdsa"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"
)

type pqTestCase struct {
	name                 string
	address              common.Address
	gas                  uint64
	inputSize            int
	publicKey, signature []byte
}

func pqTestCases(t testing.TB, message []byte) []pqTestCase {
	t.Helper()
	mlKey, mlPrivate, err := mldsa44.GenerateKey(rand.Reader)
	require.NoError(t, err)
	mlSignature := make([]byte, mldsa44.SignatureSize)
	require.NoError(t, mldsa44.SignTo(mlPrivate, message, nil, false, mlSignature))
	slhKey, slhPrivate, err := slhdsa.GenerateKey(rand.Reader, slhdsa.SHA2_128s)
	require.NoError(t, err)
	slhPublic, err := slhKey.MarshalBinary()
	require.NoError(t, err)
	slhSignature, err := slhdsa.SignDeterministic(&slhPrivate, slhdsa.NewMessage(message), nil)
	require.NoError(t, err)

	return []pqTestCase{
		{"MLDSA44VERIFY", common.HexToAddress("0x71"), 10_000, 3764, mlKey.Bytes(), mlSignature},
		{"SLHDSASHA2128SVERIFY", common.HexToAddress("0x72"), 60_000, 7920, slhPublic, slhSignature},
	}
}

func TestPtolemyPQPrecompiles(t *testing.T) {
	activation := uint64(1_800_000_000)
	config := *params.ChapelChainConfig
	config.PtolemyTime = nil
	config.PtolemyPQTime = &activation
	require.NoError(t, config.CheckConfigForkOrder())

	message := crypto.Keccak256([]byte("PtolemyPQ test"))
	wantFalse := make([]byte, 32)
	wantTrue := common.LeftPadBytes([]byte{1}, 32)

	for _, tt := range pqTestCases(t, message) {
		t.Run(tt.name, func(t *testing.T) {
			db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
			require.NoError(t, err)
			db.SetCode(tt.address, common.FromHex("0x602a60005360016000f3"), tracing.CodeChangeUnspecified)
			caller := common.Address{1}
			dest := common.Address{2}
			ctx := BlockContext{BlockNumber: big.NewInt(60_000_000), Time: activation - 1}
			before := NewEVM(ctx, db, &config, Config{})
			defer before.Release()
			db.Prepare(before.chainRules, caller, common.Address{}, &dest, ActivePrecompiles(before.chainRules), nil)
			require.False(t, db.AddressInAccessList(tt.address))
			ret, _, err := before.StaticCall(caller, tt.address, nil, NewGasBudget(tt.gas, 0))
			require.NoError(t, err)
			require.Equal(t, []byte{42}, ret)

			ctx.Time = activation
			evm := NewEVM(ctx, db, &config, Config{})
			defer evm.Release()
			db.Prepare(evm.chainRules, caller, common.Address{}, &dest, ActivePrecompiles(evm.chainRules), nil)
			require.True(t, db.AddressInAccessList(tt.address))
			require.Len(t, evm.precompiles, len(before.precompiles)+2)

			input := bytes.Join([][]byte{tt.publicKey, message, tt.signature}, nil)
			require.Len(t, input, tt.inputSize)
			ret, left, err := evm.StaticCall(caller, tt.address, input, NewGasBudget(tt.gas, 0))
			require.NoError(t, err)
			require.Equal(t, wantTrue, ret)
			require.Zero(t, left.ExecutionGas)

			wrongMessage := bytes.Clone(input)
			wrongMessage[len(tt.publicKey)] ^= 1
			for _, invalid := range [][]byte{nil, input[:len(input)-1], append(bytes.Clone(input), 0), wrongMessage} {
				ret, left, err = evm.StaticCall(caller, tt.address, invalid, NewGasBudget(tt.gas, 0))
				require.NoError(t, err)
				require.Equal(t, wantFalse, ret)
				require.Zero(t, left.ExecutionGas)
			}
			_, _, err = evm.StaticCall(caller, tt.address, nil, NewGasBudget(tt.gas-1, 0))
			require.ErrorIs(t, err, ErrOutOfGas)
		})
	}
}

func BenchmarkPQVerify(b *testing.B) {
	message := crypto.Keccak256([]byte("PtolemyPQ benchmark"))
	key, err := crypto.GenerateKey()
	require.NoError(b, err)
	signature, err := crypto.Sign(message, key)
	require.NoError(b, err)
	publicKey := crypto.FromECDSAPub(&key.PublicKey)

	b.Run("ECDSA_VERIFY", func(b *testing.B) {
		b.ReportAllocs()
		var valid bool
		for b.Loop() {
			valid = crypto.VerifySignature(publicKey, message, signature[:64])
		}
		require.True(b, valid)
	})

	bench := func(b *testing.B, address common.Address, contract PrecompiledContract, input, want []byte) {
		b.ReportAllocs()
		gas := contract.RequiredGas(input)
		var output []byte
		var err error
		for b.Loop() {
			output, _, err = RunPrecompiledContract(nil, contract, address, input, NewGasBudget(gas, 0), nil, params.Rules{}, nil, BlockContext{})
		}
		require.NoError(b, err)
		require.Equal(b, want, output)
		b.ReportMetric(float64(gas), "gas/op")
	}

	recovery := make([]byte, ecRecoverInputLength)
	copy(recovery[:32], message)
	recovery[63] = signature[64] + 27
	copy(recovery[64:], signature[:64])
	b.Run("ECRECOVER", func(b *testing.B) {
		want := common.LeftPadBytes(crypto.PubkeyToAddress(key.PublicKey).Bytes(), 32)
		bench(b, common.HexToAddress("0x01"), &ecrecover{}, recovery, want)
	})

	for _, tt := range pqTestCases(b, message) {
		contract := precompiledContractsPtolemyPQ[tt.address]
		input := bytes.Join([][]byte{tt.publicKey, message, tt.signature}, nil)
		wrongMessage := bytes.Clone(input)
		wrongMessage[len(tt.publicKey)] ^= 1
		b.Run(tt.name+"/valid", func(b *testing.B) {
			bench(b, tt.address, contract, input, true32Byte)
		})
		b.Run(tt.name+"/wrong_message", func(b *testing.B) {
			bench(b, tt.address, contract, wrongMessage, false32Byte)
		})
	}
}
