package parlia

import (
	"errors"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/lru"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/types"
)

// BALEarlyMiningChain extends the executed chain by one header without publishing
// its snapshot. Only the miner building the child uses this view.
type BALEarlyMiningChain struct {
	consensus.ChainReader
	engine  *Parlia
	parent  *types.Header
	snap    *Snapshot
	missing bool
}

func (p *Parlia) NewBALEarlyMiningChain(chain consensus.ChainReader, parent *types.Header, signer common.Address) *BALEarlyMiningChain {
	base, ok := p.recentSnaps.Peek(parent.ParentHash)
	if !ok || base.EpochLength == 0 || parent.Number.Uint64()%base.EpochLength == 0 || !p.IsMiningSigner(signer) {
		return nil
	}
	ancestor := chain.GetHeader(parent.ParentHash, base.Number)
	if ancestor == nil || isBreatheBlock(ancestor.Time, parent.Time) {
		return nil
	}
	snap, err := base.apply([]*types.Header{parent}, chain, nil, p.chainConfig)
	if err != nil || snap.EpochLength == 0 || (snap.Number+1)%snap.EpochLength == 0 ||
		snap.TurnLength == 0 || len(snap.Validators) == 0 || !snap.inturn(signer) || snap.SignRecently(signer) {
		return nil
	}
	// Prepare and Delay must see the candidate without caching it on the live engine.
	engine := &Parlia{
		chainConfig: p.chainConfig,
		genesisHash: p.genesisHash,
		signer:      p.signer,
		val:         signer,
		recentSnaps: lru.NewCache[common.Hash, *Snapshot](1),
	}
	engine.recentSnaps.Add(snap.Hash, snap)
	return &BALEarlyMiningChain{ChainReader: chain, engine: engine, parent: parent, snap: snap}
}

func (c *BALEarlyMiningChain) IsBreatheBlock(timestamp uint64) bool {
	return isBreatheBlock(c.parent.Time, timestamp)
}

func (c *BALEarlyMiningChain) BlockInterval() time.Duration {
	return time.Duration(c.snap.BlockInterval) * time.Millisecond
}

func (c *BALEarlyMiningChain) Engine() consensus.Engine     { return c.engine }
func (c *BALEarlyMiningChain) CurrentHeader() *types.Header { return c.parent }
func (c *BALEarlyMiningChain) MissingAncestor() bool        { return c.missing }

func (c *BALEarlyMiningChain) GetHeader(hash common.Hash, number uint64) *types.Header {
	if number == c.snap.Number && hash == c.snap.Hash {
		return c.parent
	}
	h := c.ChainReader.GetHeader(hash, number)
	if h == nil {
		c.missing = true
	}
	return h
}

func (c *BALEarlyMiningChain) GetHeaderByHash(hash common.Hash) *types.Header {
	if hash == c.snap.Hash {
		return c.parent
	}
	return c.ChainReader.GetHeaderByHash(hash)
}

func (c *BALEarlyMiningChain) GetHeaderByNumber(number uint64) *types.Header {
	if number == c.snap.Number {
		return c.parent
	}
	return c.ChainReader.GetHeaderByNumber(number)
}

// IsMiningSigner checks the validator against concurrent Authorize calls.
func (p *Parlia) IsMiningSigner(signer common.Address) bool {
	p.lock.RLock()
	defer p.lock.RUnlock()
	return p.val == signer
}

// SealWithGuard uses canonical snapshots and checks reused work at signing time.
func (p *Parlia) SealWithGuard(chain consensus.ChainHeaderReader, block *types.Block, results chan<- *types.Block, stop <-chan struct{}, valid func() bool) error {
	p.lock.RLock()
	val, sign := p.val, p.signFn
	p.lock.RUnlock()
	if val != block.Coinbase() || sign == nil {
		return errUnauthorizedValidator(val.String())
	}
	errStale := errors.New("stale early mining work")
	sealer := &Parlia{
		chainConfig: p.chainConfig,
		config:      p.config,
		db:          p.db,
		ethAPI:      p.ethAPI,
		recentSnaps: p.recentSnaps,
		signatures:  p.signatures,
		VotePool:    p.VotePool,
		val:         val,
		signFn: func(account accounts.Account, mime string, data []byte) ([]byte, error) {
			if !valid() {
				return nil, errStale
			}
			sig, err := sign(account, mime, data)
			if err == nil && !valid() {
				return nil, errStale
			}
			return sig, err
		},
	}
	return sealer.Seal(chain, block, results, stop)
}
