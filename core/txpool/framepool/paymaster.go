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

package framepool

import (
	"bytes"
	"crypto/sha256"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

// Hash the runtime templates with each 32-byte immutable reset to zero.
// tests/frame8141/SOURCES.md pins the two sources and the compiler profile.
var (
	paymasterTemplate    = common.HexToHash("0xfdb1c79b1caea2808efb4a8e684de09e6000cd3014e0b41a289920b2ac84c6e7")
	payHelperTemplate    = common.HexToHash("0x0dca254fd68acfcfb5b7b6ad080be422e1f90647c9ec5be09ba4680de7b14ee1")
	ownerSlot            = common.Hash{}
	withdrawalToSlot     = common.Hash{31: 1}
	withdrawalAmountSlot = common.Hash{31: 2}
	withdrawalReadySlot  = common.Hash{31: 3}
)

// paymasterHelper matches both deployed runtimes. Check every occurrence
// of every immutable, including the upper bytes of each address word.
func paymasterHelper(db *state.StateDB, payer common.Address) (common.Address, bool) {
	code := db.GetCode(payer)
	if len(code) != 1338 {
		return common.Address{}, false
	}
	helper := common.BytesToAddress(code[232:264])
	if helper == (common.Address{}) || helper == payer {
		return common.Address{}, false
	}
	main := bytes.Clone(code)
	for _, field := range [...]struct {
		offset  int
		address common.Address
	}{
		{173, params.Secp256k1VerifierAddress}, {232, helper},
		{438, params.Secp256k1VerifierAddress}, {564, helper},
	} {
		word := main[field.offset : field.offset+common.HashLength]
		if common.Hash(word) != types.AddressClaimKey(field.address) {
			return common.Address{}, false
		}
		clear(word)
	}
	if sha256.Sum256(main) != paymasterTemplate {
		return common.Address{}, false
	}
	code = db.GetCode(helper)
	if len(code) != 85 || common.Hash(code[1:33]) != types.AddressClaimKey(helper) {
		return common.Address{}, false
	}
	pay := bytes.Clone(code)
	clear(pay[1:33])
	return helper, sha256.Sum256(pay) == payHelperTemplate
}

// canonicalPayment identifies only the empty pay entrypoint authorized by
// the stored owner. ApplyFramePrefix still verifies every proof, executes
// the delegatecall and requires the actual payment approval.
func canonicalPayment(db *state.StateDB, prefix Prefix, sender common.Address, frames []types.Frame, sigHash common.Hash) (common.Address, bool) {
	if prefix.PayFrame < 0 || len(frames[prefix.PayFrame].Data) != 0 {
		return common.Address{}, false
	}
	helper, ok := paymasterHelper(db, prefix.Payer)
	if !ok {
		return common.Address{}, false
	}
	owner := db.GetState(prefix.Payer, ownerSlot)
	if owner == (common.Hash{}) {
		return common.Address{}, false
	}
	want := types.Claim{Verifier: types.AddressClaimKey(params.Secp256k1VerifierAddress), Key: owner, Msg: sigHash}
	for i := range prefix.ProofFrames {
		if frames[i].Claim(sender, sigHash) == want {
			return helper, true
		}
	}
	return common.Address{}, false
}

// payerBudget is the balance available to all pending transactions. The
// constructor and withdrawal functions keep the pending amount at zero when
// there is no request. A mature request still encumbers funds until execution
// clears all three slots. A nil budget means the withdrawal already exceeds
// the balance. A zero budget can still cover a zero max_fee.
func payerBudget(db *state.StateDB, payer common.Address, canonical bool) *uint256.Int {
	balance := new(uint256.Int).Set(db.GetBalance(payer))
	if canonical {
		amount := db.GetState(payer, withdrawalAmountSlot)
		pending := new(uint256.Int).SetBytes32(amount[:])
		if _, underflow := balance.SubOverflow(balance, pending); underflow {
			return nil
		}
	}
	return balance
}
