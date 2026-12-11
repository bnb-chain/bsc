// Copyright 2014 The go-ethereum Authors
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
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// NewTxsEvent is posted when a batch of transactions enters the transaction pool.
type NewTxsEvent struct{ Txs []*types.Transaction }

// NewSealedBlockEvent is posted when a block has been sealed.
type NewSealedBlockEvent struct{ Block *types.Block }

// NewMinedBlockEvent is posted when a block has been mined.
type NewMinedBlockEvent struct{ Block *types.Block }

// RemovedLogsEvent is posted when a reorg happens
type RemovedLogsEvent struct{ Logs []*types.Log }

// NewVoteEvent is posted when a batch of votes enters the vote pool.
type NewVoteEvent struct{ Vote *types.VoteEnvelope }

// FinalizedHeaderEvent is posted when a finalized header is reached.
type FinalizedHeaderEvent struct{ Header *types.Header }

// BadBidBlockEvent is posted when a block from the MEV v2 (BEP-675 SendBidBlock)
// path fails execution locally. Only posted for header- and body-verified blocks,
// so Sealer is the validator parlia recovered from the seal. ParentHash anchors
// the validator-set lookup, which head cannot: it may have moved on by then.
type BadBidBlockEvent struct {
	Builder    common.Address
	Sealer     common.Address
	Hash       common.Hash
	ParentHash common.Hash
	Number     uint64
}

type ChainEvent struct {
	Header       *types.Header
	Receipts     []*types.Receipt
	Transactions []*types.Transaction
}

type ChainHeadEvent struct {
	Header *types.Header
}

// BlockImportStartedEvent is emitted before executing a block with a checked
// BAL. Block and its attachment must be treated as read-only. Result receives
// an error if import fails or the block does not become canonical. A channel
// closed without a value signals successful canonical import.
type BlockImportStartedEvent struct {
	Block    *types.Block
	Ancestor *types.Header
	Result   <-chan error
}

type HighestVerifiedBlockEvent struct{ Header *types.Header }

// NewPayloadEvent is posted when engine_newPayloadVX processes a block.
type NewPayloadEvent struct {
	Hash           common.Hash
	Number         uint64
	ProcessingTime time.Duration
}
