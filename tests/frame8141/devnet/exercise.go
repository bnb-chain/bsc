package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/framepool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
)

type observation struct {
	Scenario  string
	Hash      common.Hash
	Size      uint64
	Peer      bool
	Pending   bool
	Finalized []uint64
	Root      common.Hash
	Receipt   *types.Receipt
	Rejected  string `json:"rejected,omitempty"`
}

func waitFor(ctx context.Context, condition func() (bool, error)) error {
	var last error
	for {
		ok, err := condition()
		if err != nil {
			last = err
		}
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last error %v)", ctx.Err(), last)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func exercise(dir, profile string, m manifest, post bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	var nodes []*ethclient.Client
	for _, name := range []string{"rpc", "v1", "v2", "v3", "v4"} {
		path := filepath.Join(dir, name, profile, "geth.ipc")
		var c *ethclient.Client
		var start uint64
		err := waitFor(ctx, func() (bool, error) {
			if c == nil {
				rc, err := rpc.DialIPC(ctx, path)
				if err != nil {
					return false, err
				}
				c = ethclient.NewClient(rc)
			}
			h, err := c.HeaderByNumber(ctx, big.NewInt(int64(rpc.FinalizedBlockNumber)))
			if err != nil {
				return false, err
			}
			if start == 0 {
				start = h.Number.Uint64()
			}
			var peers hexutil.Uint64
			if err := c.Client().CallContext(ctx, &peers, "net_peerCount"); err != nil {
				return false, err
			}
			return uint64(peers) >= validatorCount && h.Number.Uint64() > max(start, 2), nil
		})
		if err != nil {
			return fmt.Errorf("%s readiness: %w", name, err)
		}
		defer c.Close()
		id, err := c.ChainID(ctx)
		if err != nil || id.Cmp(big.NewInt(81410)) != 0 {
			return fmt.Errorf("unexpected network for %s: %v, %v", name, id, err)
		}
		nodes = append(nodes, c)
	}
	sender, err := loadKey(dir, "sender", m.Sender)
	if err != nil {
		return err
	}
	payer, err := loadKey(dir, "payer", m.Payer)
	if err != nil {
		return err
	}
	if err := checkNetwork(ctx, dir, profile, nodes); err != nil {
		return err
	}
	if post {
		if err := recoverObserver(ctx, nodes); err != nil {
			return err
		}
		return migration(ctx, dir, profile, nodes, sender)
	}
	var results []observation
	g, err := readGenesis(dir, profile)
	if err != nil {
		return err
	}
	if g.Config.PtolemyIITime != nil && *g.Config.PtolemyIITime > 0 {
		return ordered(ctx, dir, profile, nodes, sender, payer, g.Config)
	}
	return runSamples(ctx, nodes, sender, payer, false, func(o observation) error {
		return appendReport(dir, profile, &results, o)
	})
}

func appendReport(dir, profile string, results *[]observation, o observation) error {
	fmt.Printf("%s %s rejected=%q finalized=%v\n", o.Scenario, o.Hash, o.Rejected, o.Finalized)
	*results = append(*results, o)
	return writeJSON(filepath.Join(dir, profile+"-report.json"), results)
}

func runSamples(ctx context.Context, nodes []*ethclient.Client, sender, payer *keystore.Key, amsterdam bool, record func(observation) error) error {
	c := nodes[0]
	nonce, err := c.NonceAt(ctx, sender.Address, nil)
	if err != nil {
		return err
	}
	for _, test := range []struct{ kind, want string }{
		{"blob", types.ErrFrameTxBlobsNotSupported.Error()},
		{"nano", txpool.ErrInBlackList.Error()},
		{"prefix", framepool.ErrPrefixGasLimit.Error()},
		{"invalid-proof", "claim does not hold"},
	} {
		tx, err := signedFrames(nonce, []*keystore.Key{sender}, test.kind)
		if err != nil {
			return err
		}
		err = c.SendTransaction(ctx, tx)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			return fmt.Errorf("%s: expected %q, got %v", test.kind, test.want, err)
		}
		if _, _, lookup := c.TransactionByHash(ctx, tx.Hash()); !errors.Is(lookup, ethereum.NotFound) {
			return fmt.Errorf("%s lookup: %v", test.kind, lookup)
		}
		if err := record(observation{Scenario: test.kind, Hash: tx.Hash(), Rejected: err.Error()}); err != nil {
			return err
		}
	}
	for _, kind := range []string{"self", "legacy", "sponsored", "atomic"} {
		keys := []*keystore.Key{sender}
		if kind == "sponsored" {
			keys = append(keys, payer)
		}
		var tx *types.Transaction
		if kind == "legacy" {
			tx, err = types.SignTx(types.NewTransaction(nonce, recipient, big.NewInt(101), 250000, big.NewInt(2000000000), nil), signer, sender.PrivateKey)
		} else {
			tx, err = signedFrames(nonce, keys, kind)
		}
		if err != nil {
			return err
		}
		result, err := submit(ctx, nodes, tx, kind)
		if err != nil {
			return fmt.Errorf("%s %s: %w", kind, tx.Hash(), err)
		}
		if err := validate(ctx, c, tx, result, sender.Address, keys[len(keys)-1].Address, amsterdam); err != nil {
			return fmt.Errorf("%s %s: %w", kind, tx.Hash(), err)
		}
		if err := record(result); err != nil {
			return err
		}
		nonce++
	}
	return nil
}

func submit(ctx context.Context, nodes []*ethclient.Client, tx *types.Transaction, kind string) (observation, error) {
	o := observation{Scenario: kind, Hash: tx.Hash(), Size: tx.Size()}
	c := nodes[0]
	hashes := make(chan common.Hash, 64)
	for _, peer := range nodes[1:] {
		sub, err := peer.Client().EthSubscribe(ctx, hashes, "newPendingTransactions")
		if err != nil {
			return o, err
		}
		defer sub.Unsubscribe()
	}
	if err := c.SendTransaction(ctx, tx); err != nil {
		return o, err
	}
	got, pending, err := c.TransactionByHash(ctx, o.Hash)
	if err != nil || got.Hash() != o.Hash {
		return o, fmt.Errorf("lookup: %v", err)
	}
	o.Pending = pending
	err = waitFor(ctx, func() (bool, error) {
		r, err := c.TransactionReceipt(ctx, o.Hash)
		if err == nil {
			o.Receipt = r
		}
		return err == nil, err
	})
	if err != nil {
		return o, err
	}
	r := o.Receipt
	for _, node := range nodes {
		var height uint64
		err := waitFor(ctx, func() (bool, error) {
			h, err := node.HeaderByNumber(ctx, big.NewInt(int64(rpc.FinalizedBlockNumber)))
			if err != nil {
				return false, err
			}
			height = h.Number.Uint64()
			return height >= r.BlockNumber.Uint64(), nil
		})
		if err != nil {
			return o, err
		}
		o.Finalized = append(o.Finalized, height)
		h, err := node.HeaderByNumber(ctx, r.BlockNumber)
		if err != nil || h.Hash() != r.BlockHash {
			return o, fmt.Errorf("header mismatch: %v", err)
		}
		o.Root = h.Root
		rr, err := node.TransactionReceipt(ctx, o.Hash)
		if err != nil || !reflect.DeepEqual(rr, r) {
			return o, fmt.Errorf("receipt mismatch: %v", err)
		}
	}
	for len(hashes) > 0 {
		if <-hashes == o.Hash {
			o.Peer = true
		}
	}
	if !o.Peer {
		return o, errors.New("no peer observed transaction in its pool")
	}
	return o, nil
}

func validate(ctx context.Context, c *ethclient.Client, tx *types.Transaction, o observation, sender, payer common.Address, amsterdam bool) error {
	r := o.Receipt
	got, pending, err := c.TransactionByHash(ctx, tx.Hash())
	if err != nil || pending || got.Hash() != tx.Hash() || r.EffectiveGasPrice == nil || r.EffectiveGasPrice.Cmp(big.NewInt(2000000000)) != 0 {
		return fmt.Errorf("mined transaction or price mismatch: %v", err)
	}
	account, err := c.NonceAt(ctx, sender, r.BlockNumber)
	if err != nil || account != tx.Nonce()+1 {
		return fmt.Errorf("nonce %d: %v", account, err)
	}
	delta := map[common.Address]*big.Int{sender: big.NewInt(-101), recipient: big.NewInt(101)}
	if payer != sender {
		delta[payer] = new(big.Int)
	}
	delta[payer].Sub(delta[payer], new(big.Int).Mul(r.EffectiveGasPrice, new(big.Int).SetUint64(r.GasUsed)))
	for address, want := range delta {
		before, err := c.BalanceAt(ctx, address, new(big.Int).Sub(r.BlockNumber, common.Big1))
		if err != nil {
			return err
		}
		after, err := c.BalanceAt(ctx, address, r.BlockNumber)
		if err != nil {
			return err
		}
		if change := after.Sub(after, before); change.Cmp(want) != 0 {
			return fmt.Errorf("%s change %s want %s", address, change, want)
		}
	}
	if tx.Type() != types.FrameTxType {
		if r.Status != 1 || r.Payer != nil || len(r.FrameReceipts) != 0 {
			return errors.New("legacy receipt mismatch")
		}
		return nil
	}
	if r.Payer == nil || *r.Payer != payer || len(r.FrameReceipts) != len(tx.Frames()) || r.ContractAddress != (common.Address{}) {
		return errors.New("invalid frame receipt")
	}
	wantLogs := 0
	if amsterdam {
		wantLogs = 1
		if len(r.Logs) != 1 || !slices.Equal(r.Logs[0].Topics, types.EthTransferLog(sender, recipient, uint256.NewInt(101)).Topics) {
			return errors.New("missing Amsterdam transfer log")
		}
	}
	if len(r.Logs) != wantLogs {
		return errors.New("unexpected log count")
	}
	if (r.Status == 0) != (o.Scenario == "atomic") {
		return fmt.Errorf("status %d", r.Status)
	}
	for i, fr := range r.FrameReceipts {
		want := uint64(1)
		if o.Scenario == "atomic" {
			want = []uint64{1, 1, 1, 1, 0, 2, 1}[i]
		}
		logs := 0
		if i == len(r.FrameReceipts)-1 {
			logs = wantLogs
		}
		if fr.Status != want || len(fr.Logs) != logs {
			return fmt.Errorf("frame %d: %+v", i, fr)
		}
	}
	pair, err := c.TransactionDataAndReceipt(ctx, tx.Hash())
	if err != nil || pair.TxData.Hash() != tx.Hash() || !reflect.DeepEqual(r, &pair.Receipt) {
		return fmt.Errorf("combined receipt: %v", err)
	}
	all, err := c.TransactionRecipientsInBlock(ctx, r.BlockNumber)
	if err != nil || int(r.TransactionIndex) >= len(all) || !reflect.DeepEqual(all[r.TransactionIndex], r) {
		return fmt.Errorf("block receipts: %v", err)
	}
	var diff struct {
		Transactions []struct {
			TxHash   common.Hash
			Accounts map[common.Address]*big.Int
		}
	}
	err = c.Client().CallContext(ctx, &diff, "eth_getDiffAccountsWithScope", hexutil.EncodeBig(r.BlockNumber), []common.Address{sender, payer, recipient, logTarget})
	if err != nil {
		return err
	}
	if len(diff.Transactions) != 1 || diff.Transactions[0].TxHash != tx.Hash() || !reflect.DeepEqual(delta, diff.Transactions[0].Accounts) {
		return fmt.Errorf("balance replay: %+v", diff)
	}
	return checkTrace(ctx, c, tx, r, amsterdam)
}
