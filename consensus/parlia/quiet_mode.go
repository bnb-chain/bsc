package parlia

import (
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/types"
)

// QuietModeAuthorized reports whether a strict majority of the validators in
// the snapshot at parent (the set effective for its child) hold a standing
// authorization in the parent state. core.ResolveQuietMode gates the fork,
// session timing and controller installation before calling it.
func (p *Parlia) QuietModeAuthorized(chain consensus.ChainHeaderReader, parent *types.Header, s *state.StateDB) (bool, error) {
	if err := core.QuietModeStateError(s); err != nil {
		return false, err
	}
	snap, err := p.snapshot(chain, parent.Number.Uint64(), parent.Hash(), nil)
	if err != nil {
		return false, err
	}
	validators := snap.validators()
	required := len(validators)/2 + 1
	authorized := 0
	for _, validator := range validators {
		key := systemcontracts.QuietModeAuthorizationSlot(validator)
		if s.GetState(systemcontracts.QuietModeControllerAddr, key) == (common.Hash{31: 1}) {
			authorized++
			if authorized == required {
				break
			}
		}
	}
	// A failed read yields zero and would under-count grants.
	if err := core.QuietModeStateError(s); err != nil {
		return false, err
	}
	return authorized >= required, nil
}
