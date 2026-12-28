package systemcontracts

import (
	"encoding/binary"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

var (
	QuietModeControllerAddr  = common.HexToAddress(QuietModeContract)
	QuietModeSessionSlot     = common.Hash{31: 2}
	QuietModeExpirySlot      = common.Hash{31: 3}
	QuietModeAppointmentSlot = common.Hash{31: 6}
	QuietModeActivateID      = [4]byte(crypto.Keccak256([]byte("activate(uint256,uint256,uint256,uint256,bytes)")))
	QuietModeRenewID         = [4]byte(crypto.Keccak256([]byte("renew(uint256,uint256,uint256,uint256,uint256,bytes)")))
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

// InQuietSession checks the exclusive deadline. Callers gate this read on the fork.
func InQuietSession(state vm.StateDB, timestamp uint64) bool {
	var now common.Hash
	binary.BigEndian.PutUint64(now[24:], timestamp)
	return state.GetState(QuietModeControllerAddr, QuietModeExpirySlot).Cmp(now) > 0
}

// IsQuietModeRequestTx reports whether the transaction calls a controller transition.
// It does not verify the system transaction envelope or its authorization.
func IsQuietModeRequestTx(tx *types.Transaction) bool {
	if tx.To() == nil || *tx.To() != QuietModeControllerAddr || len(tx.Data()) < 4 {
		return false
	}
	selector := [4]byte(tx.Data())
	return selector == QuietModeActivateID || selector == QuietModeRenewID
}
