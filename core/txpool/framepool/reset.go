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

package framepool

import (
	"container/heap"
	"slices"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/misc/eip1559"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

// Reset revalidates affected prefixes, falling back to all when the history
// or dependencies cannot safely describe the transition. Admission commits wait for
// the reconciled generation, while simulations run outside the pool lock.
// On failure, admissions and pending selections are suspended until recovery.
//
// The caller's old head is ignored: changes are always traversed from the last
// head the pool reconciled, which a failed Reset does not advance. Until a later
// Reset succeeds, admissions are rejected as stale.
func (p *FramePool) Reset(_, newHead *types.Header) {
	p.resetLock.Lock()
	defer p.resetLock.Unlock()
	start := time.Now()
	defer func() { resettimeHist.Update(time.Since(start).Nanoseconds()) }()
	if newHead == nil {
		newHead = p.chain.CurrentBlock()
	}
	p.lock.Lock()
	if p.closed {
		p.lock.Unlock()
		return
	}
	first := p.generation == 0 || p.unreconciled
	p.generation++
	generation := p.generation
	p.resetDone = make(chan struct{})
	oldHead := p.head.Load()
	snapshot := make([]*frameTx, 0, len(p.txs))
	for _, entry := range p.txs {
		snapshot = append(snapshot, entry)
	}
	p.lock.Unlock()
	defer func() {
		p.lock.Lock()
		close(p.resetDone)
		p.resetDone = nil
		p.lock.Unlock()
	}()
	included, displaced := p.headBranches(oldHead, newHead)
	var affected rechecks
	reason := "initial or unreconciled head"
	if !first && len(snapshot) != 0 {
		affected, reason = p.headChanges(oldHead, newHead, included)
	} else if !first {
		affected = make(rechecks)
	}
	var resimulated, accounted, recovered int64
	defer func() {
		resetresimulatedMeter.Mark(resimulated)
		resetaccountedMeter.Mark(accounted)
		resetreinjectedMeter.Mark(recovered)
	}()

	// This pristine handle becomes the pool's read state only after all of its
	// disposable simulation copies have been consumed. Never copy p.state.
	statedb, err := p.chain.StateAt(newHead.Root, newHead.Number, newHead.Time)
	if err != nil || statedb == nil {
		log.Error("Failed to reset framepool state", "err", err)
		p.lock.Lock()
		p.unreconciled = true
		p.lock.Unlock()
		return
	}
	reinject := p.recoverable(displaced, statedb)
	if !p.checkEmptiness(affected, statedb) {
		affected, reason = nil, "previous state unavailable"
	}
	if affected == nil {
		resetfullMeter.Mark(1)
		log.Debug("Full framepool reset", "reason", reason, "head", newHead.Number)
	} else {
		resetselectiveMeter.Mark(1)
		log.Debug("Selective framepool reset", "affected", len(affected), "head", newHead.Number)
	}
	results := make([]*simResult, len(snapshot))
	quotes := make([]types.FrameGasQuote, len(snapshot))
	for i, entry := range snapshot {
		if entry.expiryDeadline != nil && *entry.expiryDeadline < newHead.Time {
			continue
		}
		quote, err := p.validatePolicy(entry.tx, newHead)
		if err != nil {
			continue
		}
		quotes[i] = quote
		if affected != nil {
			switch affected[entry.tx.Hash()] {
			case 0:
				results[i] = entry.simResult
				continue
			case recheckBalance:
				// A public prefix cannot observe balances except through
				// emptiness and APPROVE. As in full simulation, drop any
				// individually insolvent entry before sorting the group.
				accounted++
				balance := payerBudget(statedb, entry.payer, entry.canonicalPaymaster)
				if balance != nil && balance.Cmp(&entry.maxCost) >= 0 {
					result := *entry.simResult
					result.payerBalance = balance
					results[i] = &result
				}
				continue
			}
		}
		resimulated++
		results[i], _ = p.simulate(newHead, statedb, entry.tx, entry.prefix)
	}
	if err := statedb.Error(); err != nil {
		log.Error("Failed to read framepool reset state", "err", err)
		p.lock.Lock()
		p.unreconciled = true
		p.lock.Unlock()
		return
	}
	baseFee := eip1559.CalcBaseFee(p.chain.Config(), newHead)

	p.lock.Lock()
	if p.closed || p.generation != generation {
		// Clear invalidated the pending set while simulation ran. The new
		// head is still current, but none of this generation's results or
		// displaced transactions may enter the now-empty pool.
		if !p.closed {
			p.state, p.baseFee = statedb, baseFee
			p.head.Store(newHead)
			p.unreconciled = false
		}
		p.lock.Unlock()
		return
	}
	for i, entry := range snapshot {
		// Clear, Close or SetGasTip may have removed a snapshot entry while
		// simulations ran. Never resurrect it or release its hold twice.
		if p.all[entry.tx.Hash()] != entry {
			continue
		}
		if results[i] == nil {
			p.remove(entry, true)
			evictedMeter.Mark(1)
		}
	}
	groups := make(map[common.Address][]*frameTx)
	for i, entry := range snapshot {
		if p.all[entry.tx.Hash()] != entry {
			continue
		}
		if entry.simResult != results[i] {
			p.unindexDependencies(entry)
			entry.simResult = results[i]
			p.indexDependencies(entry)
		}
		entry.setQuote(quotes[i], baseFee)
		groups[entry.payer] = append(groups[entry.payer], entry)
	}
	heap.Init(&p.evict)
	p.payers = make(map[common.Address]*payerUsage, len(groups))
	for payer, txs := range groups {
		// Keeping the highest-priority prefix is equivalent to removing the
		// lowest-priority txs until both limits fit. Accumulating in this order
		// avoids ever storing an overflowing aggregate reservation.
		slices.SortFunc(txs, func(a, b *frameTx) int { return compareEviction(b, a) })
		usage := &payerUsage{txs: make(map[common.Hash]*frameTx)}
		for i, entry := range txs {
			var total uint256.Int
			_, overflow := total.AddOverflow(&usage.reserved, &entry.maxCost)
			coded := usage.coded
			if entry.codedPaymaster {
				coded++
			}
			if overflow || total.Gt(entry.payerBalance) || coded > MaxPendingTxsUsingNonCanonicalPaymaster {
				for _, victim := range txs[i:] {
					p.remove(victim, true)
					evictedMeter.Mark(1)
				}
				break
			}
			usage.reserved.Set(&total)
			usage.coded = coded
			usage.txs[entry.tx.Hash()] = entry
		}
		if len(usage.txs) != 0 {
			p.payers[payer] = usage
		}
	}
	p.state, p.baseFee = statedb, baseFee
	p.head.Store(newHead)
	p.unreconciled = false
	p.updateMetrics()
	p.lock.Unlock()

	// These transactions came from displaced blocks, not an eviction history.
	// Reset still owns the generation, so recovery uses the shared admission
	// path without waiting on its own resetDone channel.
	for _, tx := range reinject {
		if err := p.add(tx, &generation); err != nil {
			rejectedMeter.Mark(1)
		} else {
			recovered++
		}
	}
}

// recoverable selects the displaced transactions worth recovering: per sender,
// only the oldest one at the sender's new-head nonce, since the pool holds a
// single transaction per sender. A sender's nonce need not advance with each
// inclusion (EIP-6780: an account created and destroyed in one transaction
// stays at nonce 0), so senders are deduplicated explicitly. Neither later
// nonces nor such repeats spend the bound of at most GlobalSlots attempts,
// which limits how long recovery holds the generation against admissions.
func (p *FramePool) recoverable(displaced []*types.Transaction, statedb *state.StateDB) []*types.Transaction {
	var selected []*types.Transaction
	seen := make(map[common.Address]struct{})
	for i, tx := range displaced {
		if uint64(len(selected)) == p.config.GlobalSlots {
			log.Debug("Truncated framepool reorg recovery", "recovering", len(selected), "skipped", len(displaced)-i)
			break
		}
		sender := *tx.FrameSender()
		if _, ok := seen[sender]; ok || tx.Nonce() != statedb.GetNonce(sender) {
			continue
		}
		seen[sender] = struct{}{}
		selected = append(selected, tx)
	}
	return selected
}

// headBranches traverses at most 64 blocks from each tip. It returns the
// linear extension, or nil for missing history or a reorg. Reorg transactions
// are returned in original block order excluding hashes already included.
func (p *FramePool) headBranches(oldHead, newHead *types.Header) ([]*types.Block, []*types.Transaction) {
	if oldHead == nil || newHead == nil {
		log.Debug("Full framepool reset", "reason", "missing head")
		return nil, nil
	}
	old, next := oldHead, newHead
	var discarded []*types.Block
	included := make([]*types.Block, 0)
	var oldBlock, newBlock *types.Block
	step := func(head, other *types.Header, branch *[]*types.Block, cached **types.Block) *types.Header {
		if len(*branch) == 64 {
			log.Debug("Full framepool reset", "reason", "depth bound", "head", head.Number)
			return nil
		}
		if head.Number.Sign() == 0 {
			log.Debug("Full framepool reset", "reason", "missing common ancestor")
			return nil
		}
		block := *cached
		if block == nil {
			block = p.chain.GetBlock(head.Hash(), head.Number.Uint64())
		}
		if block == nil || block.Hash() != head.Hash() || block.NumberU64() != head.Number.Uint64() {
			log.Debug("Full framepool reset", "reason", "missing or mismatched block", "hash", head.Hash(), "number", head.Number)
			return nil
		}
		*branch = append(*branch, block)
		if block.ParentHash() == other.Hash() {
			return other
		}
		parent := p.chain.GetBlock(block.ParentHash(), block.NumberU64()-1)
		*cached = parent
		if parent == nil || parent.Hash() != block.ParentHash() || parent.NumberU64() != block.NumberU64()-1 {
			log.Debug("Full framepool reset", "reason", "missing or mismatched block", "hash", block.ParentHash(), "number", block.NumberU64()-1)
			return nil
		}
		return parent.Header()
	}
	for old.Hash() != next.Hash() {
		if next.Number.Cmp(old.Number) >= 0 {
			next = step(next, old, &included, &newBlock)
			if next == nil {
				return nil, nil
			}
		} else {
			old = step(old, next, &discarded, &oldBlock)
			if old == nil {
				return nil, nil
			}
		}
	}
	if len(discarded) != 0 {
		log.Debug("Full framepool reset", "reason", "reorg")
		inclusions := make(map[common.Hash]struct{})
		for _, block := range included {
			for _, tx := range block.Transactions() {
				inclusions[tx.Hash()] = struct{}{}
			}
		}
		// Candidates are in block order, from the common ancestor. Every one
		// still needs public validation, including signatures; block inclusion
		// is not a mempool endorsement.
		var displaced []*types.Transaction
		for _, block := range slices.Backward(discarded) {
			for _, tx := range block.Transactions() {
				if _, ok := inclusions[tx.Hash()]; !ok && tx.Type() == types.FrameTxType {
					displaced = append(displaced, tx)
				}
			}
		}
		return nil, displaced
	}
	return included, nil
}

type recheck uint8

const (
	recheckBalance recheck = iota + 1
	replayPrefix
)

// The highest required action wins across all intervening blocks.
type rechecks map[common.Hash]recheck

// checkEmptiness upgrades balance-only changes when they affect account
// creation costs or EXTCODEHASH. StateDB reads populate caches, so access
// to the old head is serialized with the pool's other state readers.
func (p *FramePool) checkEmptiness(affected rechecks, next *state.StateDB) bool {
	if len(affected) == 0 {
		return true
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	flipped := make(map[common.Address]bool)
	for hash, action := range affected {
		entry := p.all[hash]
		if action != recheckBalance || entry == nil {
			continue
		}
		for addr, fields := range entry.dependencies.accounts {
			if fields&dependencyBalance == 0 {
				continue
			}
			flip, ok := flipped[addr]
			if !ok {
				flip = p.state.Empty(addr) != next.Empty(addr)
				flipped[addr] = flip
			}
			if flip {
				affected[hash] = replayPrefix
				break
			}
		}
	}
	return p.state.Error() == nil
}

// localChangeReader is optional. A missing summary requires a full reset
// before Amsterdam, but a verified BAL suffices afterwards.
type localChangeReader interface {
	LocalStateChanges(hash, parentHash common.Hash) *state.LocalChanges
}

// headChanges inspects every edge since the last successful reset. A nil set
// always means full validation, an empty set means no prefix needs replay.
// Expiry, fees, block capacity and aggregate reservations are checked either way.
func (p *FramePool) headChanges(oldHead, newHead *types.Header, included []*types.Block) (rechecks, string) {
	if included == nil || oldHead == nil || newHead == nil {
		return nil, "missing history or reorg"
	}
	rules := func(h *types.Header) params.Rules {
		return p.chain.Config().Rules(h.Number, h.Difficulty == nil || h.Difficulty.Sign() == 0, h.Time)
	}
	active := rules(oldHead)
	if !active.IsPtolemyII || active != rules(newHead) {
		return nil, "fork-rule change"
	}
	reader, _ := p.chain.(localChangeReader)
	affected := make(rechecks)
	parent := oldHead
	for _, block := range slices.Backward(included) {
		if block.ParentHash() != parent.Hash() || block.NumberU64() != parent.Number.Uint64()+1 {
			return nil, "non-contiguous history"
		}
		header := block.Header()
		if active != rules(header) {
			return nil, "fork-rule change"
		}
		var changes *state.LocalChanges
		if reader != nil {
			changes = reader.LocalStateChanges(block.Hash(), block.ParentHash())
			if changes != nil && changes.OriginRoot() != parent.Root {
				return nil, "wrong pre-state"
			}
		}
		list, hash := block.AccessList(), block.BlockAccessListHash()
		if active.IsAmsterdam && list != nil {
			if hash == nil || list.Validate(block.GasLimit(), len(block.Transactions())) != nil || list.Hash() != *hash {
				return nil, "invalid access list"
			}
			// BAL can include intermediate writes that local net changes
			// omit. Only the reverse (a missing recheck) is unsafe.
			touched := make(rechecks)
			p.markAccessList(block, touched)
			if changes != nil {
				local := make(rechecks)
				p.markLocalChanges(changes, local)
				for tx, action := range local {
					if touched[tx] < action {
						return nil, "local change missing from access list"
					}
				}
			}
			for tx, action := range touched {
				affected[tx] = max(affected[tx], action)
			}
		} else if changes != nil {
			p.markLocalChanges(changes, affected)
		} else {
			return nil, "missing state changes"
		}
		parent = header
	}
	if parent.Hash() != newHead.Hash() {
		return nil, "incomplete history"
	}
	return affected, ""
}

// markAccount matches only fields read by the prefix. A balance-only
// dependency may need just an emptiness and solvency check.
func (p *FramePool) markAccount(addr common.Address, fields accountFields, affected rechecks) {
	if fields == 0 {
		return
	}
	for tx, deps := range p.byAccount[addr] {
		switch touched := deps & fields; {
		case touched == dependencyBalance:
			affected[tx] = max(affected[tx], recheckBalance)
		case touched != 0:
			affected[tx] = replayPrefix
		}
	}
}

func (p *FramePool) markLocalChanges(changes *state.LocalChanges, affected rechecks) {
	p.lock.RLock()
	defer p.lock.RUnlock()
	changes.RangeAccounts(func(addr common.Address, fields state.AccountFields) {
		var mask accountFields
		if fields&state.BalanceChanged != 0 {
			mask |= dependencyBalance
		}
		if fields&state.NonceChanged != 0 {
			mask |= dependencyNonce
		}
		if fields&state.CodeChanged != 0 {
			mask |= dependencyCode
		}
		if fields&(state.EmptyChanged|state.ExistenceChanged) != 0 {
			mask |= dependencyBalance | dependencyNonce | dependencyCode
		}
		p.markAccount(addr, mask, affected)
		if fields&state.AllSlotsChanged != 0 {
			for _, txs := range p.bySlot[addr] {
				for tx := range txs {
					affected[tx] = replayPrefix
				}
			}
		}
	})
	changes.RangeSlots(func(addr common.Address, slotHash common.Hash) {
		for tx := range p.bySlot[addr][slotHash] {
			affected[tx] = replayPrefix
		}
	})
}

func (p *FramePool) markAccessList(block *types.Block, affected rechecks) {
	p.lock.RLock()
	defer p.lock.RUnlock()
	for _, account := range *block.AccessList() {
		var mask accountFields
		if len(account.BalanceChanges) != 0 {
			mask |= dependencyBalance
		}
		if len(account.NonceChanges) != 0 {
			mask |= dependencyNonce
		}
		if len(account.CodeChanges) != 0 {
			mask |= dependencyCode
		}
		p.markAccount(account.Address, mask, affected)
		slots := p.bySlot[account.Address]
		if slots == nil {
			continue
		}
		for _, change := range account.StorageChanges {
			raw := change.Slot.Bytes32()
			for tx := range slots[crypto.Keccak256Hash(raw[:])] {
				affected[tx] = replayPrefix
			}
		}
	}
}
