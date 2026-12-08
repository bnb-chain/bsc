package vm

import (
	"github.com/cloudflare/circl/sign/mldsa/mldsa44"
	"github.com/cloudflare/circl/sign/slhdsa"
	"github.com/ethereum/go-ethereum/params"
)

const (
	pqMessageSize       = 32
	mlDSA44MessageEnd   = mldsa44.PublicKeySize + pqMessageSize
	slhDSAPublicKeySize = 32
	slhDSASignatureSize = 7856
	slhDSAMessageEnd    = slhDSAPublicKeySize + pqMessageSize
)

type mlDSA44Verify struct{}

func (*mlDSA44Verify) RequiredGas([]byte) uint64 {
	return params.MLDSA44VerifyGas
}

func (*mlDSA44Verify) Run(input []byte) ([]byte, error) {
	if len(input) != mlDSA44MessageEnd+mldsa44.SignatureSize {
		return false32Byte, nil
	}
	var publicKey mldsa44.PublicKey
	if err := publicKey.UnmarshalBinary(input[:mldsa44.PublicKeySize]); err != nil {
		return false32Byte, nil
	}
	if mldsa44.Verify(&publicKey, input[mldsa44.PublicKeySize:mlDSA44MessageEnd], nil, input[mlDSA44MessageEnd:]) {
		return true32Byte, nil
	}
	return false32Byte, nil
}

func (*mlDSA44Verify) Name() string {
	return "MLDSA44VERIFY"
}

type slhDSASHA2128sVerify struct{}

func (*slhDSASHA2128sVerify) RequiredGas([]byte) uint64 {
	return params.SLHDSASHA2128sVerifyGas
}

func (*slhDSASHA2128sVerify) Run(input []byte) ([]byte, error) {
	if len(input) != slhDSAMessageEnd+slhDSASignatureSize {
		return false32Byte, nil
	}
	publicKey := slhdsa.PublicKey{ID: slhdsa.SHA2_128s}
	if err := publicKey.UnmarshalBinary(input[:slhDSAPublicKeySize]); err != nil {
		return false32Byte, nil
	}
	message := slhdsa.NewMessage(input[slhDSAPublicKeySize:slhDSAMessageEnd])
	if slhdsa.Verify(&publicKey, message, input[slhDSAMessageEnd:], nil) {
		return true32Byte, nil
	}
	return false32Byte, nil
}

func (*slhDSASHA2128sVerify) Name() string {
	return "SLHDSASHA2128SVERIFY"
}
