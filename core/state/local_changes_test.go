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
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func readChanges(t *testing.T, changes *LocalChanges) (map[common.Address]AccountFields, map[common.Address][]common.Hash) {
	t.Helper()
	require.NotNil(t, changes)
	accounts := make(map[common.Address]AccountFields)
	slots := make(map[common.Address][]common.Hash)
	changes.RangeAccounts(func(addr common.Address, fields AccountFields) { accounts[addr] = fields })
	changes.RangeSlots(func(addr common.Address, hash common.Hash) { slots[addr] = append(slots[addr], hash) })
	return accounts, slots
}

// Use real commits in both storage key encodings. Rewriting an original
// value in a later transaction must not turn a clean slot into a change.
func TestCommitWithChanges(t *testing.T) {
	for _, cancun := range []bool{false, true} {
		db := NewDatabaseForTesting()
		rules := params.Rules{IsCancun: cancun, IsEIP158: true}
		s, err := New(types.EmptyRootHash, db)
		require.NoError(t, err)
		addr, other := common.Address{1}, common.Address{2}
		key, clean := common.Hash{1}, common.Hash{2}
		s.SetCode(addr, []byte{1}, tracing.CodeChangeUnspecified)
		s.SetState(addr, key, common.Hash{7})
		s.SetNonce(other, 1, tracing.NonceChangeUnspecified)
		root, err := s.Commit(rules, 1)
		require.NoError(t, err)

		s, err = New(root, db)
		require.NoError(t, err)
		s.SetCode(addr, []byte{2}, tracing.CodeChangeUnspecified)
		s.SetState(addr, key, common.Hash{8})
		s.SetState(addr, clean, common.Hash{3})
		s.SetBalance(other, uint256.NewInt(4), tracing.BalanceChangeUnspecified)
		s.SetNonce(other, 2, tracing.NonceChangeUnspecified)
		s.Finalise(rules)
		s.SetState(addr, clean, common.Hash{})
		next, changes, err := s.CommitWithChanges(rules, 2)
		require.NoError(t, err)
		require.NotEqual(t, root, next)
		require.Equal(t, root, changes.OriginRoot())
		accounts, slots := readChanges(t, changes)
		require.Equal(t, map[common.Address]AccountFields{addr: CodeChanged, other: NonceChanged | BalanceChanged}, accounts)
		require.Equal(t, map[common.Address][]common.Hash{addr: {crypto.Keccak256Hash(key[:])}}, slots)
	}
	s, err := New(types.EmptyRootHash, NewDatabaseForTesting())
	require.NoError(t, err)
	s.setError(errors.New("read failure"))
	_, changes, err := s.CommitWithChanges(params.Rules{}, 1)
	require.Error(t, err)
	require.Nil(t, changes)
}

func TestLocalChangesCoverage(t *testing.T) {
	addr := common.Address{1}
	hash := crypto.Keccak256Hash(addr[:])
	prev := types.NewEmptyStateAccount()
	next := prev.Copy()
	next.Balance.SetUint64(42)
	op := &AccountUpdate{Address: addr, Origin: prev, Data: next}
	updates := map[common.Hash]*AccountUpdate{hash: op}
	create := func(del map[common.Hash]*AccountDelete) *StateUpdate {
		return NewStateUpdate(StorageKeyPlain, common.Hash{1}, common.Hash{2}, 1, del, updates, nil)
	}
	update := create(nil)
	changes := update.LocalChanges()
	next.Balance.Clear()
	delete(update.Accounts, hash)
	require.Nil(t, update.LocalChanges())
	fields, _ := readChanges(t, changes)
	require.Equal(t, BalanceChanged|EmptyChanged, fields[addr])

	// Reincarnation can leave the same account fields but clear storage.
	deleted := map[common.Hash]*AccountDelete{hash: {Address: addr, Origin: prev}}
	fields, _ = readChanges(t, create(deleted).LocalChanges())
	require.Equal(t, AllSlotsChanged, fields[addr])
	updates = nil
	fields, _ = readChanges(t, create(deleted).LocalChanges())
	require.NotZero(t, fields[addr]&ExistenceChanged)
	require.NotZero(t, fields[addr]&AllSlotsChanged)

	// Different slot keys or a missing origin invalidate the address.
	updates = map[common.Hash]*AccountUpdate{hash: op}
	op.Storages = map[common.Hash]common.Hash{{1}: {2}}
	for _, raw := range []map[common.Hash]common.Hash{nil, {{2}: {3}}} {
		op.StoragesOriginByKey = raw
		fields, slots := readChanges(t, create(nil).LocalChanges())
		require.Equal(t, AllSlotsChanged, fields[addr])
		require.Empty(t, slots)
	}
	update = create(nil)
	update.Storages[common.Hash{3}] = op.Storages
	require.Nil(t, update.LocalChanges())
	for i := 0; i < maxLocalChanges; i++ {
		op.Storages[common.BigToHash(uint256.NewInt(uint64(i)).ToBig())] = common.Hash{1}
	}
	require.Nil(t, create(nil).LocalChanges())
}
