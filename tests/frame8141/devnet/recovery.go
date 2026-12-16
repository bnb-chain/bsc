package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/rpc"
)

// recoverObserver pauses synchronization by removing the static loopback
// connections in both directions. Validators keep voting and sealing.
func recoverObserver(ctx context.Context, nodes []*ethclient.Client) (err error) {
	urls := make([]string, len(nodes))
	for i, n := range nodes {
		var info struct{ Enode string }
		if err := n.Client().CallContext(ctx, &info, "admin_nodeInfo"); err != nil {
			return err
		}
		peer, err := enode.ParseV4(info.Enode)
		if err != nil || !peer.IP().IsLoopback() {
			return fmt.Errorf("expected loopback node %d: %s", i, info.Enode)
		}
		urls[i] = info.Enode
	}
	connect := func(ctx context.Context, method string) error {
		var errs []error
		// BSC remembers explicit disconnects even after admin_addPeer.
		// Use the reset identifier from p2p/server.go only on this isolated
		// loopback network before restoring the original static peers.
		if method == "admin_addPeer" {
			const reset = "enode://1dd9d65c4552b5eb43d5ad55a2ee3f56c6cbc1c64a5c8d659f51fcd51bace24351232b8d7821617d2b29b54b81cdefb9b3e9c37d7fd5f63270bcc9e1a6f6a439"
			for i, n := range nodes {
				var ok bool
				if e := n.Client().CallContext(ctx, &ok, "admin_removePeer", reset); e != nil || !ok {
					errs = append(errs, fmt.Errorf("reset node %d: %v", i, e))
				}
			}
		}
		for i := 1; i < len(nodes); i++ {
			for _, link := range [][2]int{{i, 0}, {0, i}} {
				var ok bool
				if e := nodes[link[0]].Client().CallContext(ctx, &ok, method, urls[link[1]]); e != nil || !ok {
					errs = append(errs, fmt.Errorf("%s %v: %v", method, link, e))
				}
			}
		}
		return errors.Join(errs...)
	}
	restored := false
	defer func() {
		if !restored {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			err = errors.Join(err, connect(cleanup, "admin_addPeer"))
		}
	}()
	if err := connect(ctx, "admin_removePeer"); err != nil {
		return err
	}
	observer := nodes[0]
	isolated := func() (bool, error) {
		var peers hexutil.Uint64
		e := observer.Client().CallContext(ctx, &peers, "net_peerCount")
		return e == nil && peers == 0, e
	}
	if err := waitFor(ctx, isolated); err != nil {
		return err
	}
	start, err := observer.BlockNumber(ctx)
	if err != nil {
		return err
	}
	final := big.NewInt(int64(rpc.FinalizedBlockNumber))
	var height *big.Int
	if err := waitFor(ctx, func() (bool, error) {
		h, e := nodes[1].HeaderByNumber(ctx, final)
		if e != nil {
			return false, e
		}
		height = h.Number
		return height.Uint64() >= start+12, nil
	}); err != nil {
		return err
	}
	if now, e := observer.BlockNumber(ctx); e != nil || now != start {
		return fmt.Errorf("observer advanced %d -> %d: %v", start, now, e)
	}
	if err := connect(ctx, "admin_addPeer"); err != nil {
		return err
	}
	restored = true
	if err := waitFor(ctx, func() (bool, error) {
		h, e := observer.HeaderByNumber(ctx, final)
		return e == nil && h.Number.Cmp(height) >= 0, e
	}); err != nil {
		return err
	}
	h, err := observer.HeaderByNumber(ctx, height)
	if err != nil {
		return err
	}
	for _, node := range nodes[1:] {
		other, e := node.HeaderByNumber(ctx, height)
		if e != nil || other.Hash() != h.Hash() {
			return fmt.Errorf("recovery mismatch: %v", e)
		}
	}
	fmt.Printf("observer paused at %d, caught up to finalized %s hash=%s root=%s nodes=%d\n", start, height, h.Hash(), h.Root, len(nodes))
	return nil
}
