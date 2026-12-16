package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto/kzg4844"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

// Sign a real BSC v0 sidecar. A type 0x06 with a versioned hash is never a
// substitute for the type 0x03 positive control.
func signedBlob(key *keystore.Key, nonce uint64) (*types.Transaction, error) {
	var blob kzg4844.Blob
	blob[31] = 1
	commitment, err := kzg4844.BlobToCommitment(&blob)
	if err != nil {
		return nil, err
	}
	proof, err := kzg4844.ComputeBlobProof(&blob, commitment)
	if err != nil {
		return nil, err
	}
	tx := types.NewTx(&types.BlobTx{
		ChainID: uint256.NewInt(81410), Nonce: nonce, Gas: 250000, To: key.Address,
		GasTipCap: uint256.NewInt(2000000000), GasFeeCap: uint256.NewInt(2000000000), BlobFeeCap: uint256.NewInt(100),
		BlobHashes: []common.Hash{kzg4844.CalcBlobHashV1(sha256.New(), &commitment)},
		Sidecar:    types.NewBlobTxSidecar(types.BlobSidecarVersion0, []kzg4844.Blob{blob}, []kzg4844.Commitment{commitment}, []kzg4844.Proof{proof}),
	})
	return types.SignTx(tx, signer, key.PrivateKey)
}

func migration(ctx context.Context, dir, profile string, nodes []*ethclient.Client, sender *keystore.Key) error {
	c := nodes[0]
	h, err := c.HeaderByNumber(ctx, nil)
	if err != nil {
		return err
	}
	kind := "migrate"
	if profile == "ordered" {
		if h.SlotNumber == nil {
			return errors.New("run after Amsterdam")
		}
		kind = "migrate-funded"
	}
	code, err := c.CodeAt(ctx, sender.Address, nil)
	if err != nil || len(code) > 0 {
		return fmt.Errorf("expected unmigrated test sender: %v", err)
	}
	nonce, err := c.NonceAt(ctx, sender.Address, nil)
	if err != nil {
		return err
	}
	var observations []observation
	record := func(o observation) error { return appendReport(dir, profile+"-migration", &observations, o) }
	blob, err := signedBlob(sender, nonce)
	if err != nil {
		return err
	}
	o, err := submit(ctx, nodes, blob, "blob-03")
	if err != nil {
		return fmt.Errorf("blob control: %w", err)
	}
	r := o.Receipt
	if r.Type != types.BlobTxType || r.Status != 1 || r.BlobGasUsed != params.BlobTxBlobGasPerBlob || r.BlobGasPrice == nil || r.BlobGasPrice.Sign() <= 0 {
		return errors.New("unexpected blob receipt")
	}
	for _, node := range nodes {
		var sidecar struct {
			TxHash      common.Hash
			TxIndex     hexutil.Uint64
			BlockHash   common.Hash
			BlobSidecar types.BlobTxSidecar
		}
		if err := node.Client().CallContext(ctx, &sidecar, "eth_getBlobSidecarByTxHash", o.Hash, true); err != nil {
			return err
		}
		if sidecar.BlockHash != r.BlockHash || sidecar.TxHash != o.Hash || uint(sidecar.TxIndex) != r.TransactionIndex ||
			!slices.Equal(sidecar.BlobSidecar.Commitments, blob.BlobTxSidecar().Commitments) ||
			!slices.Equal(sidecar.BlobSidecar.Proofs, blob.BlobTxSidecar().Proofs) ||
			!slices.Equal(sidecar.BlobSidecar.Blobs, blob.BlobTxSidecar().Blobs) {
			return errors.New("blob sidecar mismatch")
		}
	}
	if err := record(o); err != nil {
		return err
	}

	tx, err := signedFrames(nonce+1, []*keystore.Key{sender}, kind)
	if err != nil {
		return err
	}
	o, err = submit(ctx, nodes, tx, kind)
	if err != nil {
		return fmt.Errorf("migration: %w", err)
	}
	if o.Receipt.Status != 1 {
		return errors.New("migration reverted")
	}
	for _, node := range nodes {
		code, err := node.CodeAt(ctx, sender.Address, o.Receipt.BlockNumber)
		if err != nil || !bytes.Equal(code, types.AddressToEIP7851Delegation(recipient)) {
			return fmt.Errorf("unexpected marker %x: %v", code, err)
		}
	}
	if err := record(o); err != nil {
		return err
	}
	legacy, err := types.SignTx(types.NewTransaction(nonce+2, recipient, big.NewInt(101), 250000, big.NewInt(2000000000), nil), signer, sender.PrivateKey)
	if err != nil {
		return err
	}
	blob, err = signedBlob(sender, nonce+2)
	if err != nil {
		return err
	}
	for _, tx := range []*types.Transaction{legacy, blob} {
		err := c.SendTransaction(ctx, tx)
		if err == nil || !strings.Contains(err.Error(), core.ErrSenderNoEOA.Error()) {
			return fmt.Errorf("migrated type %d: %v", tx.Type(), err)
		}
		if err := record(observation{Scenario: fmt.Sprintf("disabled-%d", tx.Type()), Hash: tx.Hash(), Rejected: err.Error()}); err != nil {
			return err
		}
	}
	return nil
}
