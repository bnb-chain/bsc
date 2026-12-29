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
