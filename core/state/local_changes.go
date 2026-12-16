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

package state

import (
	"bytes"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// AccountFields identifies the net account changes relevant to a pool prefix.
type AccountFields uint8

const (
	NonceChanged AccountFields = 1 << iota
	BalanceChanged
	CodeChanged
	ExistenceChanged
	EmptyChanged    // The EIP-161 empty predicate changed.
	AllSlotsChanged // Individual slot changes cannot describe this transition.
)

// Cap both work and retained memory. An oversized block simply causes a full
// pool recheck. A changed slot is the largest record at 52 bytes.
const maxLocalChanges = 8192

// LocalChanges is a read-only summary of one committed state transition. It
// retains neither StateUpdate nor any account, bytecode, trie or storage map.
type LocalChanges struct {
	origin   common.Hash
	accounts []changedAccount
	slots    []changedSlot
}

type changedAccount struct {
	address common.Address
	fields  AccountFields
}

type changedSlot struct {
	address common.Address
	hash    common.Hash
}

// OriginRoot returns the pre-state root for matching the block's parent.
func (c *LocalChanges) OriginRoot() common.Hash { return c.origin }

// RangeAccounts visits changed account fields, including whole-storage invalidations.
func (c *LocalChanges) RangeAccounts(visit func(common.Address, AccountFields)) {
	for _, a := range c.accounts {
		visit(a.address, a.fields)
	}
}

// RangeSlots visits changed slots as (address, keccak256(raw slot key)).
func (c *LocalChanges) RangeSlots(visit func(common.Address, common.Hash)) {
	for _, slot := range c.slots {
		visit(slot.address, slot.hash)
	}
}

// LocalChanges extracts a bounded summary. A nil result means address coverage
// could not be established and must never be interpreted as an empty change.
func (sc *StateUpdate) LocalChanges() *LocalChanges {
	n := len(sc.AccountsOrigin)
	if n != len(sc.Accounts) || n > maxLocalChanges || n == 0 && !sc.Empty() ||
		len(sc.Storages) > n || len(sc.StoragesOrigin) > n || len(sc.Codes) > n {
		return nil
	}
	slots := 0
	for _, entries := range sc.Storages {
		slots += len(entries)
		if slots > maxLocalChanges-n {
			return nil
		}
	}
	changes := &LocalChanges{origin: sc.OriginRoot, accounts: make([]changedAccount, 0, n), slots: make([]changedSlot, 0, slots)}
	var stores, origins, codes int
	for addr, prev := range sc.AccountsOrigin {
		hash := crypto.Keccak256Hash(addr[:])
		next, ok := sc.Accounts[hash]
		if !ok || !validAccount(prev) || !validAccount(next) {
			return nil
		}
		if _, ok := sc.Codes[addr]; ok {
			codes++
		}
		current, ok := sc.Storages[hash]
		if ok {
			stores++
		}
		original, ok := sc.StoragesOrigin[addr]
		if ok {
			origins++
		}
		fields := changedFields(prev, next)
		_, recreated := sc.recreated[addr]
		if recreated || (prev != nil && next != nil && prev.Root != next.Root && len(current) == 0) {
			fields |= AllSlotsChanged
		}
		if fields&AllSlotsChanged == 0 && !changes.addSlots(addr, sc.StorageKeyType, original, current) {
			fields |= AllSlotsChanged
		}
		if fields != 0 {
			changes.accounts = append(changes.accounts, changedAccount{addr, fields})
		}
	}
	if stores != len(sc.Storages) || origins != len(sc.StoragesOrigin) || codes != len(sc.Codes) {
		return nil
	}
	return changes
}

func validAccount(account *types.StateAccount) bool {
	return account == nil || account.Balance != nil && len(account.CodeHash) == common.HashLength
}

func changedFields(prev, next *types.StateAccount) AccountFields {
	empty := func(a *types.StateAccount) bool {
		return a == nil || a.Nonce == 0 && a.Balance.IsZero() && bytes.Equal(a.CodeHash, types.EmptyCodeHash[:])
	}
	var fields AccountFields
	if empty(prev) != empty(next) {
		fields |= EmptyChanged
	}
	if prev == nil || next == nil {
		if prev != next {
			fields |= ExistenceChanged | NonceChanged | BalanceChanged | CodeChanged | AllSlotsChanged
		}
		return fields
	}
	if prev.Nonce != next.Nonce {
		fields |= NonceChanged
	}
	if !prev.Balance.Eq(next.Balance) {
		fields |= BalanceChanged
	}
	if !bytes.Equal(prev.CodeHash, next.CodeHash) {
		fields |= CodeChanged
	}
	return fields
}

// addSlots never emits a partial set when the origin encoding is uncertain.
func (c *LocalChanges) addSlots(addr common.Address, encoding StorageKeyEncoding, prev, next map[common.Hash]common.Hash) bool {
	if len(prev) != len(next) {
		return false
	}
	start := len(c.slots)
	for hash, old := range prev {
		switch encoding {
		case StorageKeyPlain:
			hash = crypto.Keccak256Hash(hash[:])
		case StorageKeyHashed:
		default:
			return false
		}
		value, ok := next[hash]
		if !ok {
			c.slots = c.slots[:start]
			return false
		}
		if value != old {
			c.slots = append(c.slots, changedSlot{addr, hash})
		}
	}
	return true
}
