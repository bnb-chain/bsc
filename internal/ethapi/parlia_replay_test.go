package ethapi

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"
)

type feeReplayEngine struct{ consensus.PoSA }

func (feeReplayEngine) IsSystemTransaction(*types.Transaction, *types.Header) (bool, error) {
	return true, nil
}

type feeReplayBackend struct{ *testBackend }

func (feeReplayBackend) Engine() consensus.Engine { return feeReplayEngine{} }

func TestParliaReplayScopedFees(t *testing.T) {
	proposer := newAccounts(1)[0]
	genesis := &core.Genesis{
		Config:  params.TestChainConfig,
		BaseFee: new(big.Int),
		Alloc: types.GenesisAlloc{
			proposer.addr:           {Balance: big.NewInt(100)},
			consensus.SystemAddress: {Balance: big.NewInt(11)},
		},
	}
	// Treat both transfers as system calls during replay. The first one
	// replenishes the fee balance for the second one.
	backend := newTestBackend(t, 1, genesis, ethash.NewFaker(), func(i int, b *core.BlockGen) {
		if i != 0 {
			return
		}
		b.SetCoinbase(proposer.addr)
		for nonce, value := range []int64{3, 2} {
			b.AddTx(types.MustSignNewTx(proposer.key, types.HomesteadSigner{}, &types.LegacyTx{
				Nonce: uint64(nonce), To: &consensus.SystemAddress, Gas: 30_000, Value: big.NewInt(value), Data: []byte{1},
			}))
		}
	})
	defer backend.chain.Stop()
	defer backend.accman.Close()
	api := NewBlockChainAPI(feeReplayBackend{backend})
	diff, err := api.GetDiffAccountsWithScope(t.Context(), 1, []common.Address{proposer.addr})
	require.NoError(t, err)
	require.Len(t, diff.Transactions, 2)
	// The pre-transaction snapshot must precede the fee credit in both cases.
	require.Equal(t, big.NewInt(11-3), diff.Transactions[0].Accounts[proposer.addr])
	require.Equal(t, big.NewInt(3-2), diff.Transactions[1].Accounts[proposer.addr])
}
