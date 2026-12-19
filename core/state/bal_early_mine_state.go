package state

import (
	"errors"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// NewChildWithBAL applies the parent BAL to a fresh pre-state and uses it as
// the read-only base of the child. Do not reuse s or hash the child before
// UseCommittedReader succeeds.
func (s *StateDB) NewChildWithBAL(parent *types.Block, workers int) (*StateDB, error) {
	list := parent.AccessList()
	if list == nil {
		return nil, errors.New("missing parent BAL")
	}
	if err := s.applyBlockAccessList(*list, workers); err != nil {
		return nil, err
	}
	return NewWithReader(parent.Root(), s.db, &balReader{s.reader, s})
}

// UseCommittedReader switches the child to the imported parent before hashing.
// ApplyBlockAccessList supplies slot values but leaves storage roots unchanged.
func (s *StateDB) UseCommittedReader() error {
	overlay, ok := s.reader.(*balReader)
	if !ok || s.trie != nil || s.prefetcher != nil {
		return errors.New("invalid state for BAL handoff")
	}
	reader, err := s.db.Reader(s.originalRoot)
	if err != nil {
		return err
	}
	for addr, parent := range overlay.parent.stateObjects {
		if len(parent.pendingStorage) == 0 {
			continue
		}
		if s.stateObjectsDestruct[addr] != nil {
			return errors.New("destructed account during BAL handoff")
		}
		obj := s.stateObjects[addr]
		if obj == nil {
			continue
		}
		account, err := reader.Account(addr)
		if err != nil {
			return err
		}
		if account == nil || obj.origin == nil || obj.trie != nil {
			return errors.New("invalid account during BAL handoff")
		}
		obj.origin = account
		obj.data.Root = account.Root
	}
	s.reader = reader
	return nil
}

type balReader struct {
	Reader
	parent *StateDB
}

func (r *balReader) Account(addr common.Address) (*types.StateAccount, error) {
	if obj := r.parent.stateObjects[addr]; obj != nil {
		return obj.data.Copy(), nil
	}
	if r.parent.stateObjectsDestruct[addr] != nil {
		return nil, nil
	}
	return r.Reader.Account(addr)
}

func (r *balReader) Storage(addr common.Address, key common.Hash) (common.Hash, error) {
	if obj := r.parent.stateObjects[addr]; obj != nil {
		if value, ok := obj.pendingStorage[key]; ok {
			return value, nil
		}
	}
	if r.parent.stateObjectsDestruct[addr] != nil {
		return common.Hash{}, nil
	}
	return r.Reader.Storage(addr, key)
}

func (r *balReader) Code(addr common.Address, hash common.Hash) []byte {
	if obj := r.parent.stateObjects[addr]; obj != nil && obj.dirtyCode && common.BytesToHash(obj.CodeHash()) == hash {
		return obj.code
	}
	return r.Reader.Code(addr, hash)
}

func (r *balReader) CodeSize(addr common.Address, hash common.Hash) int {
	if obj := r.parent.stateObjects[addr]; obj != nil && obj.dirtyCode && common.BytesToHash(obj.CodeHash()) == hash {
		return len(obj.code)
	}
	return r.Reader.CodeSize(addr, hash)
}

func (r *balReader) Has(addr common.Address, hash common.Hash) bool {
	return len(r.Code(addr, hash)) != 0
}
