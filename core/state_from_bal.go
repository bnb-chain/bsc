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

package core

import (
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
)

// StateFromBAL opens the parent state and applies the block access list on top.
// It leaves trie hashing to the caller. For speculative construction, execute
// the child on a copy and check the original overlay's root against the
// independently imported block before sealing.
func (bc *BlockChain) StateFromBAL(parent, header *types.Header, list *bal.BlockAccessList) (*state.StateDB, error) {
	if list == nil {
		return nil, errors.New("missing block access list")
	}
	if header.Number.Sign() <= 0 || header.Number.Uint64()-1 != parent.Number.Uint64() || header.ParentHash != parent.Hash() {
		return nil, errors.New("header does not extend the supplied parent")
	}
	statedb, err := bc.StateAtForkBoundary(parent, header)
	if err != nil {
		return nil, fmt.Errorf("open parent state: %w", err)
	}
	if err := statedb.ApplyBlockAccessList(list); err != nil {
		return nil, fmt.Errorf("apply block access list: %w", err)
	}
	return statedb, nil
}
