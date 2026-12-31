package systemcontracts

import (
	"encoding/binary"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

var (
	QuietModeControllerAddr    = common.HexToAddress(QuietModeContract)
	QuietModeSessionSlot       = common.Hash{31: 2}
	QuietModeExpirySlot        = common.Hash{31: 3}
	QuietModeApprovalEpochSlot = common.Hash{31: 6}
	QuietModeActivateID        = [4]byte(crypto.Keccak256([]byte("activate(uint256,uint256,bytes)")))
	QuietModeRenewID           = [4]byte(crypto.Keccak256([]byte("renew(uint256,uint256,uint256,bytes)")))
	QuietModeActivatedTopic    = crypto.Keccak256Hash([]byte("QuietModeActivated(uint256,uint256,uint256,uint256)"))
	QuietModeRenewedTopic      = crypto.Keccak256Hash([]byte("QuietModeRenewed(uint256,uint256,uint256)"))
)

// maxQuietModeSignatures bounds the signatures argument in bytes.
const maxQuietModeSignatures = 4096

// IsQuietModeInstallation identifies the Ptolemy block that installs the controller.
// If Ptolemy is active at genesis, the first execution opportunity is block one.
func IsQuietModeInstallation(config *params.ChainConfig, number *big.Int, parentTime, timestamp uint64) bool {
	if config.PtolemyTime == nil || number == nil || number.Sign() <= 0 {
		return false
	}
	if number.Cmp(common.Big1) == 0 {
		return config.IsPtolemy(number, timestamp)
	}
	return config.IsOnPtolemy(number, parentTime, timestamp)
}

// QuietModeAuthorizationSlot returns the Solidity storage key for
// standingAuthorizations[validator], a mapping at slot 1.
func QuietModeAuthorizationSlot(validator common.Address) common.Hash {
	var key [64]byte
	copy(key[12:32], validator[:])
	key[63] = 1
	return crypto.Keccak256Hash(key[:])
}

// InQuietSession checks the session expiry. Callers gate this read on the fork.
func InQuietSession(state vm.StateDB, timestamp uint64) bool {
	expiry := state.GetState(QuietModeControllerAddr, QuietModeExpirySlot)
	return expiry.Cmp(uint256.NewInt(timestamp).Bytes32()) > 0
}

// IsQuietModeRequestTx reports whether the transaction calls a controller transition.
// It does not verify the envelope, the encoding or the authorization.
func IsQuietModeRequestTx(tx *types.Transaction) bool {
	if tx.To() == nil || *tx.To() != QuietModeControllerAddr || len(tx.Data()) < 4 {
		return false
	}
	selector := [4]byte(tx.Data())
	return selector == QuietModeActivateID || selector == QuietModeRenewID
}

// IsQuietModeActivation reports a direct canonical activation request: an
// EIP-155 protected legacy transaction to the controller with zero value and
// the strict ABI encoding of activate. Approval and eligibility are not checked.
func IsQuietModeActivation(tx *types.Transaction) bool {
	return isQuietModeCall(tx, QuietModeActivateID)
}

// IsQuietModeRenewal reports a direct canonical renewal request with the same
// envelope rules as IsQuietModeActivation. It is cheap enough for tx filtering.
func IsQuietModeRenewal(tx *types.Transaction) bool {
	return isQuietModeCall(tx, QuietModeRenewID)
}

func isQuietModeCall(tx *types.Transaction, selector [4]byte) bool {
	to, data := tx.To(), tx.Data()
	if to == nil || *to != QuietModeControllerAddr || len(data) < 4 || [4]byte(data) != selector {
		return false
	}
	return tx.Type() == types.LegacyTxType && tx.Protected() && tx.Value().Sign() == 0 &&
		canonicalQuietModeCalldata(data)
}

// canonicalQuietModeCalldata checks the strict ABI encoding after a known
// selector: static head words, a bytes offset equal to the head size, a length
// of 1-4096, zero padding and no trailing data.
func canonicalQuietModeCalldata(data []byte) bool {
	head := 3 * 32
	if [4]byte(data) == QuietModeRenewID {
		head = 4 * 32
	}
	args := data[4:]
	if len(args) < head+32 || common.Hash(args[head-32:head]) != (common.Hash{31: byte(head)}) {
		return false
	}
	word := args[head : head+32]
	if [30]byte(word) != [30]byte{} {
		return false
	}
	size := int(binary.BigEndian.Uint16(word[30:]))
	payload := args[head+32:]
	if size == 0 || size > maxQuietModeSignatures || len(payload) != (size+31)/32*32 {
		return false
	}
	return len(common.TrimLeftZeroes(payload[size:])) == 0
}

// QuietModeTransition identifies a transition emitted by the installed controller.
// The two-hour session and renewal window preclude a second transition in one block.
func QuietModeTransition(logs []*types.Log) common.Hash {
	for _, log := range logs {
		if log.Address == QuietModeControllerAddr && len(log.Topics) != 0 {
			switch log.Topics[0] {
			case QuietModeActivatedTopic, QuietModeRenewedTopic:
				return log.Topics[0]
			}
		}
	}
	return common.Hash{}
}
