package state

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/triedb/pathdb"
	"github.com/stretchr/testify/require"
)

func TestBALState(t *testing.T) {
	for name, cfg := range map[string]*triedb.Config{"hash": triedb.HashDefaults, "path": {PathDB: pathdb.Defaults}} {
		t.Run(name, func(t *testing.T) {
			disk := rawdb.NewMemoryDatabase()
			defer disk.Close()
			td := triedb.NewDatabase(disk, cfg)
			defer td.Close()
			db := NewMPTDatabase(td, nil)
			rules := params.Rules{IsByzantium: true, IsEIP158: true, IsInBSC: true, IsPtolemy: true}
			a, b, c := common.Address{1}, common.Address{2}, common.Address{3}
			x, y := common.Hash{1}, common.Hash{2}
			pre, err := New(types.EmptyRootHash, db)
			require.NoError(t, err)
			pre.SetNonce(a, 1, tracing.NonceChangeUnspecified)
			pre.SetNonce(b, 1, tracing.NonceChangeUnspecified)
			pre.SetState(a, x, x)
			pre.SetState(a, y, y)
			base, err := pre.Commit(rules, 1)
			require.NoError(t, err)

			parent, err := New(base, db)
			require.NoError(t, err)
			changes := bal.NewConstructionBlockAccessList()
			changes.CodeChange(a, 1, []byte{0x60, 1})
			changes.StorageWrite(1, a, x, common.Hash{})
			changes.NonceChange(b, 1, 0)
			changes.NonceChange(c, 1, 1)
			changes.StorageWrite(1, c, x, y)
			accesses := changes.ToEncodingObj()
			require.NoError(t, parent.ApplyBlockAccessList(accesses))
			root := parent.IntermediateRoot(rules)
			block := types.NewBlockWithHeader(&types.Header{Root: root}).WithAccessList(accesses)

			miner, err := New(base, db)
			require.NoError(t, err)
			early, err := miner.NewChildWithBAL(block, 2)
			require.NoError(t, err)
			require.Nil(t, miner.trie)
			require.False(t, early.Exist(b))
			require.Equal(t, y, early.GetState(c, x))
			require.Equal(t, []byte{0x60, 1}, early.GetCode(a))
			require.Zero(t, early.GetState(a, x))
			require.Equal(t, y, early.GetState(a, y))
			execute := func(s *StateDB) common.Hash {
				s.SetTxContext(common.Hash{}, 0, 1)
				s.Prepare(rules, a, b, &b, nil, nil)
				s.SetState(a, x, y)
				s.SetNonce(c, 2, tracing.NonceChangeUnspecified)
				return s.Finalise(rules).ToEncodingObj().Hash()
			}
			hash := execute(early)
			committed, err := parent.Commit(rules, 2)
			require.NoError(t, err)
			require.Equal(t, root, committed)
			require.NoError(t, early.UseCommittedReader())
			normal, err := New(root, db)
			require.NoError(t, err)
			require.Equal(t, execute(normal), hash)
			want, err := normal.commit(rules, 3)
			require.NoError(t, err)
			got, update, err := early.CommitWithUpdate(rules, 3)
			require.NoError(t, err)
			require.Equal(t, want, update)
			require.Equal(t, root, update.OriginRoot)
			reopened, err := New(got, db)
			require.NoError(t, err)
			require.Equal(t, y, reopened.GetState(a, x))
			require.Equal(t, y, reopened.GetState(a, y))
			require.NoError(t, reopened.Error())
		})
	}
}
