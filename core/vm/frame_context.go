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
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
)

// FrameChargeKey identifies a storage slot whose state-gas creation charge
// is outstanding within a frame transaction.
type FrameChargeKey struct {
	Address common.Address
	Slot    common.Hash
}

// FrameContext holds the transaction-scoped state of an executing EIP-8141
// frame transaction. It is shared by all frames of the transaction.
type FrameContext struct {
	Sender               common.Address
	Nonce                uint64
	MaxPriorityFeePerGas *uint256.Int
	MaxFee               *uint256.Int // fee budget covering execution and state gas
	MaxCost              *uint256.Int // escrow collected from the payer on payment approval
	SigHash              common.Hash
	Frames               []types.Frame

	// Claims holds the claims the transaction's proof frames prove, as
	// HASCLAIM tests them. The proof frames run before any other frame, so
	// the set is fixed once execution reaches code that can read it.
	Claims map[types.Claim]struct{}

	CurrentFrame int

	// Receipts holds the live receipts of the completed frames, growing as
	// frames complete. Entries are not final until the transaction ends: a
	// later frame's refill of a state charge lowers the owning frame's
	// state gas, and an atomic batch unroll zeroes the state gas of the
	// unrolled frames' receipts. Logs are materialized by the frame loop
	// once the transaction has finished.
	Receipts []types.FrameReceipt

	SenderApproved bool
	Payer          *common.Address

	// ChargeOwners records, for each storage slot whose creation charge is
	// outstanding, the frame that paid it. A refill of the slot lowers the
	// owner's attributed state gas — the executing frame's pool when the
	// owner is still executing, its receipt entry otherwise — and clears
	// the entry either way. Entries are written through SetChargeOwner and
	// CreditStateRefund, which journal them.
	ChargeOwners map[FrameChargeKey]int

	// journal records every change to the fields above that a failing call
	// takes back, so a snapshot is a journal position and a revert replays
	// the entries past it. Nothing is copied on a call.
	journal []frameJournalEntry
}

// frameJournalKind names the change a frameJournalEntry undoes.
type frameJournalKind uint8

const (
	// frameJournalApproval restores SenderApproved and Payer.
	frameJournalApproval frameJournalKind = iota
	// frameJournalRefund restores the state gas a refill took off a
	// completed frame's receipt.
	frameJournalRefund
	// frameJournalOwner restores a ChargeOwners entry.
	frameJournalOwner
)

// frameJournalEntry is one undo record of the frame context journal.
type frameJournalEntry struct {
	kind frameJournalKind

	approved bool            // frameJournalApproval: previous SenderApproved
	payer    *common.Address // frameJournalApproval: previous Payer

	owner  int            // frameJournalRefund: edited receipt; frameJournalOwner: previous owner, -1 when the slot had none
	amount uint64         // frameJournalRefund: state gas to give back
	key    FrameChargeKey // frameJournalOwner: the slot
}

// CurrentTarget returns the resolved target of the currently executing frame.
func (fc *FrameContext) CurrentTarget() common.Address {
	return fc.Frames[fc.CurrentFrame].ResolvedTarget(fc.Sender)
}

// InPureContext reports whether the executing code runs in the pure context
// of a PROOF frame's verifier. The pure context lasts for the whole proof
// frame: its verifier can call nothing but the active precompiles, so every
// call depth within the frame belongs to it.
func (fc *FrameContext) InPureContext() bool {
	return fc != nil && fc.Frames[fc.CurrentFrame].Mode == types.ModeProof
}

// HasClaim reports whether the transaction proves the claim (verifier, key,
// msg), compared as whole 32-byte words with the claims of its proof frames.
func (fc *FrameContext) HasClaim(verifier, key, msg common.Hash) bool {
	_, ok := fc.Claims[types.Claim{Verifier: verifier, Key: key, Msg: msg}]
	return ok
}

// FrameContextSnapshot marks a point of the frame context's history to which
// it can be restored when the call that changed it fails. The context
// follows the same journaling scope as state: an approval granted, a receipt
// edited by a cross-frame refill, or an ownership change made in a child call
// is discarded together with that call's state changes. Taking a snapshot
// costs nothing: it is a journal position and a receipt count.
type FrameContextSnapshot struct {
	journal  int
	receipts int
}

// Snapshot captures the current frame context.
func (fc *FrameContext) Snapshot() FrameContextSnapshot {
	if fc == nil {
		return FrameContextSnapshot{}
	}
	return FrameContextSnapshot{journal: len(fc.journal), receipts: len(fc.Receipts)}
}

// RestoreSnapshot restores a previously captured frame context: the changes
// journaled since are undone, newest first, and the receipts appended since
// are dropped.
func (fc *FrameContext) RestoreSnapshot(s FrameContextSnapshot) {
	if fc == nil {
		return
	}
	for i := len(fc.journal) - 1; i >= s.journal; i-- {
		e := &fc.journal[i]
		switch e.kind {
		case frameJournalApproval:
			fc.SenderApproved = e.approved
			fc.Payer = e.payer
		case frameJournalRefund:
			fc.Receipts[e.owner].StateGasUsed += e.amount
		case frameJournalOwner:
			if e.owner < 0 {
				delete(fc.ChargeOwners, e.key)
			} else {
				fc.ChargeOwners[e.key] = e.owner
			}
		}
	}
	fc.journal = fc.journal[:s.journal]
	fc.Receipts = fc.Receipts[:s.receipts]
}

// SetChargeOwner records the executing frame as the owner of the outstanding
// creation charge of the slot.
func (fc *FrameContext) SetChargeOwner(key FrameChargeKey) {
	if fc.ChargeOwners == nil {
		fc.ChargeOwners = make(map[FrameChargeKey]int)
	}
	prev, ok := fc.ChargeOwners[key]
	if !ok {
		prev = -1
	}
	fc.journal = append(fc.journal, frameJournalEntry{kind: frameJournalOwner, key: key, owner: prev})
	fc.ChargeOwners[key] = fc.CurrentFrame
}

// setApproval records the approval state, journaling the previous one.
func (fc *FrameContext) setApproval(approved bool, payer *common.Address) {
	fc.journal = append(fc.journal, frameJournalEntry{kind: frameJournalApproval, approved: fc.SenderApproved, payer: fc.Payer})
	fc.SenderApproved = approved
	fc.Payer = payer
}

// CreditStateRefund attributes a state-gas refill of a slot creation charge
// to the frame that paid it. It returns the share the executing frame's
// budget is refilled with: the full amount when it owns the charge, zero
// otherwise, in which case the refill lowers the owner's receipt instead and
// returns to the payer at settlement without granting the executing frame
// budget it never declared.
func (fc *FrameContext) CreditStateRefund(key FrameChargeKey, amount uint64) uint64 {
	owner, ok := fc.ChargeOwners[key]
	if !ok {
		// Unreachable: every frame-transaction creation charge records its
		// owner. Default to the executing frame.
		owner = fc.CurrentFrame
	} else {
		fc.journal = append(fc.journal, frameJournalEntry{kind: frameJournalOwner, key: key, owner: owner})
		delete(fc.ChargeOwners, key)
	}
	if owner == fc.CurrentFrame {
		return amount
	}
	fc.journal = append(fc.journal, frameJournalEntry{kind: frameJournalRefund, owner: owner, amount: amount})
	fc.Receipts[owner].StateGasUsed -= amount
	return 0
}
