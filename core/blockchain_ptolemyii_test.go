package core

import (
	"encoding/binary"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"
)

// The first ordinary transaction calls the verifier directly. An expired
// timestamp must start reverting in the activation block, before Finalize.
func TestPtolemyIIExpiryFirstTransaction(t *testing.T) {
	t.Run("PtolemyII", func(t *testing.T) { testExpiryFirstTransaction(t, nil) })
	// A skipped second may carry a block across both fork timestamps.
	amsterdam := uint64(26)
	t.Run("with Amsterdam", func(t *testing.T) { testExpiryFirstTransaction(t, &amsterdam) })
}

func testExpiryFirstTransaction(t *testing.T, amsterdam *uint64) {
	cfg, g, key := laneGenesis(t, laneTestGasLimit)
	addr := params.FrameTxExpiryVerifier
	activation := uint64(25)
	cfg.PtolemyIITime, cfg.AmsterdamTime = &activation, amsterdam
	// Blocks at 10 and 20 can send funds to the still-empty address.
	// At 30 and 40, test the exclusive and inclusive sides of the deadline.
	deadlines := []uint64{0, 0, 29, 40}
	// Use the no-reward Parlia mock and the standard block assembler so
	// generated Amsterdam blocks include their actual access lists.
	engine := struct{ consensus.Engine }{&mockParlia{Engine: ethash.NewFullFaker()}}
	signer := types.LatestSigner(cfg)
	_, blocks, _ := GenerateChainWithGenesis(g, engine, len(deadlines), func(i int, b *BlockGen) {
		data := binary.BigEndian.AppendUint64(nil, deadlines[i])
		b.AddTx(key.sign(t, signer, uint64(i), addr, common.Big1, 100_000, data))
	})
	require.Equal(t, amsterdam != nil, supportsParallelExecution(blocks[2], cfg, false, false, false))
	db := rawdb.NewMemoryDatabase()
	defer db.Close()
	chain, err := NewBlockChain(db, g, engine, nil)
	require.NoError(t, err)
	defer chain.Stop()
	for _, start := range []int{0, 2} {
		if start > 0 {
			require.NoError(t, chain.SetHead(uint64(start)))
		}
		_, err := chain.InsertChain(blocks[start:])
		require.NoError(t, err)
		require.Equal(t, blocks[len(blocks)-1].Hash(), chain.CurrentBlock().Hash())
		for i, block := range blocks {
			receipts := chain.GetReceiptsByHash(block.Hash())
			require.Len(t, receipts, 1)
			require.Equal(t, i != 2, receipts[0].Status == types.ReceiptStatusSuccessful)
			s, err := chain.StateAt(block.Root(), block.Number(), block.Time())
			require.NoError(t, err)
			require.Equal(t, []uint64{1, 2, 2, 3}[i], s.GetBalance(addr).Uint64())
			if i < 2 {
				require.Empty(t, s.GetCode(addr))
			} else {
				require.Equal(t, params.FrameTxExpiryVerifierCode, s.GetCode(addr))
				require.Equal(t, uint64(1), s.GetNonce(addr))
			}
		}
	}
}
