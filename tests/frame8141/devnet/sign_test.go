package main

import (
	"testing"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/txpool/framepool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

func TestSignedFrames(t *testing.T) {
	var keys []*keystore.Key
	for range 2 {
		key, err := crypto.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, &keystore.Key{Address: crypto.PubkeyToAddress(key.PublicKey), PrivateKey: key})
	}
	rules := params.Rules{IsPtolemyII: true}
	for _, kind := range []string{"self", "sponsored", "atomic", "prefix", "blob", "nano", "invalid-proof", "slot", "slot-funded", "create", "create-funded", "migrate", "migrate-funded"} {
		t.Run(kind, func(t *testing.T) {
			n := 1
			if kind == "sponsored" || kind == "create" || kind == "create-funded" {
				n = 2
			}
			tx, err := signedFrames(7, keys[:n], kind)
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.FrameTxValidateStaticBSC(rules); kind == "blob" {
				if err != types.ErrFrameTxBlobsNotSupported {
					t.Fatalf("blob: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if kind == "create-funded" || kind == "slot-funded" || kind == "migrate-funded" {
				if _, err := tx.FrameGasQuote(rules, nil); err == nil {
					t.Fatal("accepted state gas before Amsterdam")
				}
				q, err := tx.FrameGasQuote(params.Rules{IsPtolemyII: true, IsAmsterdam: true}, nil)
				if err != nil || q.State != 300000 {
					t.Fatalf("wrong state gas %d: %v", q.State, err)
				}
			}
			if kind == "sponsored" && tx.Size() <= 4096 {
				t.Fatal("expected hash-only gossip")
			}
			prefix, err := framepool.ClassifyPrefix(tx.Frames(), keys[0].Address)
			if kind == "prefix" {
				if err != framepool.ErrPrefixGasLimit {
					t.Fatalf("prefix: %v", err)
				}
			} else if err != nil || prefix.ProofFrames != n || prefix.Payer != keys[n-1].Address {
				t.Fatalf("prefix %+v: %v", prefix, err)
			}
			for i := range n {
				f := tx.Frames()[i]
				v, ok := vm.LookupProtocolVerifier(rules, *f.Target)
				if !ok {
					t.Fatal("missing protocol verifier")
				}
				key, msg, proof := f.ResolveClaim(signer.Hash(tx))
				if key != common.BytesToHash(keys[i].Address[:]) || v.Verify(append(append(key[:], msg[:]...), proof...)) != (kind != "invalid-proof") {
					t.Fatalf("proof %d", i)
				}
			}
		})
	}
}
