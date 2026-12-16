package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
)

// boundary locates the first finalized block with timestamp >= fork. Parlia
// blocks can share a timestamp, so test both sides using the actual headers.
func boundary(ctx context.Context, nodes []*ethclient.Client, fork uint64, amsterdam bool) (uint64, error) {
	var hi uint64
	c := nodes[0]
	err := waitFor(ctx, func() (bool, error) {
		h, err := c.HeaderByNumber(ctx, big.NewInt(int64(rpc.FinalizedBlockNumber)))
		if err != nil {
			return false, err
		}
		hi = h.Number.Uint64()
		return h.Time >= fork+2, nil
	})
	if err != nil {
		return 0, err
	}
	lo := uint64(0)
	for lo+1 < hi {
		mid := (lo + hi) / 2
		h, err := c.HeaderByNumber(ctx, new(big.Int).SetUint64(mid))
		if err != nil {
			return 0, err
		}
		if h.Time < fork {
			lo = mid
		} else {
			hi = mid
		}
	}
	for i := lo; i <= hi+1; i++ {
		number := new(big.Int).SetUint64(i)
		var hash common.Hash
		for j, node := range nodes {
			h, err := node.HeaderByNumber(ctx, number)
			if err != nil {
				return 0, err
			}
			if j > 0 && hash != h.Hash() || (h.Time >= fork) != (i >= hi) {
				return 0, fmt.Errorf("boundary mismatch node %d height %d", j, i)
			}
			hash = h.Hash()
			a := amsterdam && i >= hi
			if (h.BlockAccessListHash != nil) != a || (h.SlotNumber != nil) != a || (a && *h.SlotNumber != i) {
				return 0, fmt.Errorf("BAL or slot mismatch at %d", i)
			}
			addr := params.FrameTxExpiryVerifier
			code, err := node.CodeAt(ctx, addr, number)
			if err != nil {
				return 0, err
			}
			nonce, err := node.NonceAt(ctx, addr, number)
			if err != nil {
				return 0, err
			}
			bal, err := node.BalanceAt(ctx, addr, number)
			if err != nil {
				return 0, err
			}
			var expected []byte
			var seq uint64
			if amsterdam || i >= hi {
				expected = params.FrameTxExpiryVerifierCode
				seq = 1
			}
			if !bytes.Equal(code, expected) || nonce != seq || bal.Cmp(big.NewInt(291)) != 0 {
				return 0, fmt.Errorf("expiry mismatch at %d", i)
			}
		}
		fmt.Printf("fork=%d height=%d hash=%s nodes=%d\n", fork, i, hash, len(nodes))
	}
	return hi, nil
}

func ordered(ctx context.Context, dir, profile string, nodes []*ethclient.Client, sender, payer *keystore.Key, cfg *params.ChainConfig) error {
	c := nodes[0]
	first, err := signedFrames(0, []*keystore.Key{sender}, "self")
	if err != nil {
		return err
	}
	head, err := c.HeaderByNumber(ctx, nil)
	if err != nil {
		return err
	}
	if head.Time >= *cfg.PtolemyIITime {
		return fmt.Errorf("missed pre-P window at block %s, generate a fresh network with a longer -fork-delay", head.Number)
	}
	if err := c.SendTransaction(ctx, first); err == nil || !strings.Contains(err.Error(), types.ErrTxTypeNotSupported.Error()) {
		return fmt.Errorf("pre-P rejection: %v", err)
	}
	fmt.Println("pre-P rejection", first.Hash())
	p, err := boundary(ctx, nodes, *cfg.PtolemyIITime, false)
	if err != nil {
		return err
	}
	var history []observation
	record := func(o observation) error { return appendReport(dir, profile, &history, o) }
	if err := runSamples(ctx, nodes, sender, payer, false, record); err != nil {
		return err
	}
	if !slices.ContainsFunc(history, func(o observation) bool { return o.Scenario == "self" && o.Hash == first.Hash() }) {
		return errors.New("pre-P sample changed")
	}
	if cfg.AmsterdamTime == nil {
		return deploySamples(ctx, nodes, sender, payer, record)
	}
	// Sign these in the P window. Hold their original bytes across the fork.
	nonce, err := c.NonceAt(ctx, sender.Address, nil)
	if err != nil {
		return err
	}
	key, err := crypto.GenerateKey()
	if err != nil {
		return err
	}
	empty := &keystore.Key{Address: crypto.PubkeyToAddress(key.PublicKey), PrivateKey: key}
	keys := []*keystore.Key{empty, payer}
	create, err := signedFrames(0, keys, "create")
	if err != nil {
		return err
	}
	slot, err := signedFrames(nonce, []*keystore.Key{sender}, "slot")
	if err != nil {
		return err
	}
	budget, err := signedFrames(nonce, []*keystore.Key{sender}, "slot-funded")
	if err != nil {
		return err
	}
	if err := c.SendTransaction(ctx, budget); err == nil || !strings.Contains(err.Error(), "state gas before Amsterdam") {
		return fmt.Errorf("early state budget: %v", err)
	}
	a, err := boundary(ctx, nodes, *cfg.AmsterdamTime, true)
	if err != nil {
		return err
	}
	if a < p+400 {
		return fmt.Errorf("fork interval %d below two epochs", a-p)
	}
	if err := growth(ctx, nodes, sender, keys, slot, create, record); err != nil {
		return err
	}
	for _, item := range history {
		if item.Receipt == nil || item.Receipt.BlockNumber.Uint64() >= a || item.Scenario == "legacy" {
			continue
		}
		tx, pending, err := c.TransactionByHash(ctx, item.Hash)
		if err != nil || pending {
			return fmt.Errorf("historical lookup: %v", err)
		}
		if err := validate(ctx, c, tx, item, sender.Address, *item.Receipt.Payer, false); err != nil {
			return fmt.Errorf("P replay after A: %w", err)
		}
	}
	return runSamples(ctx, nodes, sender, payer, true, record)
}

func growth(ctx context.Context, nodes []*ethclient.Client, sender *keystore.Key, keys []*keystore.Key, slot, create *types.Transaction, record func(observation) error) error {
	c := nodes[0]
	for i, kind := range []string{"slot", "slot-funded"} {
		tx := slot
		if i != 0 {
			var err error
			tx, err = signedFrames(slot.Nonce()+1, []*keystore.Key{sender}, kind)
			if err != nil {
				return err
			}
		}
		o, err := submit(ctx, nodes, tx, kind)
		if err != nil {
			return fmt.Errorf("%s: %w", kind, err)
		}
		r := o.Receipt
		if len(r.FrameReceipts) != 4 || r.Status != uint64(i) || r.FrameReceipts[3].Status != uint64(i) || (r.FrameReceipts[3].StateGasUsed != 0) != (i == 1) {
			return fmt.Errorf("slot growth mismatch: %+v", r.FrameReceipts)
		}
		value, err := c.StorageAt(ctx, slotTarget, common.Hash{}, r.BlockNumber)
		if err != nil || new(big.Int).SetBytes(value).Cmp(big.NewInt(int64(i))) != 0 {
			return fmt.Errorf("slot %s: %x (%v)", kind, value, err)
		}
		if err := record(o); err != nil {
			return err
		}
	}
	if err := c.SendTransaction(ctx, create); err == nil || !strings.Contains(err.Error(), "validation prefix frame failed") {
		return fmt.Errorf("empty sender without state gas: %v", err)
	} else if err := record(observation{Scenario: "create", Hash: create.Hash(), Rejected: err.Error()}); err != nil {
		return err
	}
	funded, err := signedFrames(0, keys, "create-funded")
	if err != nil {
		return err
	}
	o, err := submit(ctx, nodes, funded, "create-funded")
	if err != nil {
		return err
	}
	r := o.Receipt
	if r.Status != 1 || len(r.FrameReceipts) != 6 || r.FrameReceipts[4].StateGasUsed == 0 || r.Payer == nil || *r.Payer != keys[1].Address {
		return fmt.Errorf("empty account creation mismatch: %+v", r.FrameReceipts)
	}
	if n, err := c.NonceAt(ctx, keys[0].Address, r.BlockNumber); err != nil || n != 1 {
		return fmt.Errorf("empty sender nonce %d after creation: %v", n, err)
	}
	return record(o)
}

func readGenesis(dir, profile string) (*core.Genesis, error) {
	data, err := os.ReadFile(filepath.Join(dir, profile+".json"))
	if err != nil {
		return nil, err
	}
	var g core.Genesis
	if err := json.Unmarshal(data, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

func checkNetwork(ctx context.Context, dir, profile string, nodes []*ethclient.Client) error {
	g, err := readGenesis(dir, profile)
	if err != nil {
		return err
	}
	want := g.ToBlock().Hash()
	for i, node := range nodes {
		genesis, err := node.HeaderByNumber(ctx, common.Big0)
		if err != nil || genesis.Hash() != want {
			return fmt.Errorf("genesis mismatch on node %d: %v", i, err)
		}
	}
	return nil
}
