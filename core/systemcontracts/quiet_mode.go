package systemcontracts

import (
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
	SafeExecID                 = [4]byte(crypto.Keccak256([]byte("execTransaction(address,uint256,bytes,uint8,uint256,uint256,uint256,address,address,bytes)")))
	QuietModeActivatedTopic    = crypto.Keccak256Hash([]byte("QuietModeActivated(uint256,uint256,uint256,uint256)"))
	QuietModeRenewedTopic      = crypto.Keccak256Hash([]byte("QuietModeRenewed(uint256,uint256,uint256)"))
)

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

// QuietModeCouncil reads the appointed Safe from controller slot zero.
func QuietModeCouncil(state vm.StateDB) common.Address {
	slot := state.GetState(QuietModeControllerAddr, common.Hash{})
	return common.BytesToAddress(slot[12:])
}

// IsCouncilExecution checks the outer transaction and the fixed fields of
// Safe.execTransaction. The Safe decodes data and signatures. Only a controller
// event from this transaction proves that a transition actually succeeded.
func IsCouncilExecution(tx *types.Transaction, council common.Address) bool {
	to, data := tx.To(), tx.Data()
	if council == (common.Address{}) || to == nil || *to != council || tx.Value().Sign() != 0 ||
		(tx.Type() != types.LegacyTxType && tx.Type() != types.DynamicFeeTxType) || !tx.Protected() ||
		len(data) < 4+10*32 || [4]byte(data) != SafeExecID {
		return false
	}
	// Require a zero-value CALL to the controller without a Safe gas refund.
	// Compare whole ABI words, including the address and operation padding.
	args := data[4:]
	return common.Hash(args[:32]) == common.BytesToHash(QuietModeControllerAddr[:]) && // to
		common.Hash(args[32:64]) == (common.Hash{}) && // value
		common.Hash(args[96:128]) == (common.Hash{}) && // operation
		common.Hash(args[192:224]) == (common.Hash{}) // gasPrice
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
