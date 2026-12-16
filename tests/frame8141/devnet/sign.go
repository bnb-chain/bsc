package main

import (
	"encoding/binary"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

var (
	recipient = common.HexToAddress("0x999990")
	signer    = types.LatestSignerForChainID(big.NewInt(81410))
)

func loadKey(dir, name string, addr common.Address) (*keystore.Key, error) {
	root := filepath.Join(dir, name)
	files, err := filepath.Glob(filepath.Join(root, "keystore", "UTC--*"))
	if err != nil || len(files) != 1 {
		return nil, fmt.Errorf("expected one test key for %s", name)
	}
	enc, err := os.ReadFile(files[0])
	if err != nil {
		return nil, err
	}
	pwd, err := os.ReadFile(filepath.Join(root, "password"))
	if err != nil {
		return nil, err
	}
	k, err := keystore.DecryptKey(enc, strings.TrimSpace(string(pwd)))
	if err != nil {
		return nil, err
	}
	if k.Address != addr {
		return nil, fmt.Errorf("wrong test key for %s", name)
	}
	return k, nil
}

// The signers bind both authorizations to the same envelope. The zero message
// selects the transaction signing hash and proof bytes are excluded from it.
func signedFrames(nonce uint64, keys []*keystore.Key, kind string) (*types.Transaction, error) {
	tx := &types.FrameTx{ChainID: uint256.NewInt(81410), Nonce: nonce, Sender: keys[0].Address,
		Fees: types.Fees{MaxFee: uint256.NewInt(10000000000000000), MaxPriorityFeePerGas: uint256.NewInt(2000000000)}}
	for _, k := range keys {
		proof := make([]byte, 129)
		copy(proof[12:32], k.Address[:])
		tx.Frames = append(tx.Frames, types.Frame{Mode: types.ModeProof, Target: &params.Secp256k1VerifierAddress, GasLimits: types.Limits{Execution: 4000}, Data: proof})
	}
	tx.Frames = append(tx.Frames, types.Frame{Mode: types.ModeVerify, Target: &params.FrameTxExpiryVerifier, GasLimits: types.Limits{Execution: 9000}, Data: binary.BigEndian.AppendUint64(nil, 4102444799)})
	if kind == "deploy" || kind == "deploy-sponsored" {
		factory, wallet, _ := deployment(keys[0].Address, kind == "deploy-sponsored")
		tx.Sender = wallet
		tx.Frames = append(tx.Frames, types.Frame{Mode: types.ModeDefault, Target: &factory, GasLimits: types.Limits{Execution: 60000}})
	}
	approval := types.Frame{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: 9000}}
	if kind == "prefix" {
		approval.GasLimits.Execution = 100000
	}
	if len(keys) == 2 {
		approval.Flags = types.ApproveExecution
		tx.Frames = append(tx.Frames, approval)
		approval.Flags = types.ApprovePayment
		approval.Target = &keys[1].Address
		if kind == "create" || kind == "create-funded" {
			approval.GasLimits.Execution = 40000
		}
		if kind == "create-funded" {
			approval.GasLimits.State = 300000
		}
	}
	tx.Frames = append(tx.Frames, approval)
	transfer := types.Frame{Mode: types.ModeSender, Target: &recipient, Value: uint256.NewInt(101), GasLimits: types.Limits{Execution: 50000}}
	switch kind {
	case "migrate", "migrate-funded":
		transfer.Target = nil
		transfer.Value = new(uint256.Int)
		transfer.Data = append(append([]byte(nil), types.FrameTxSetDelegateSelector...), recipient[:]...)
		if kind == "migrate-funded" {
			transfer.GasLimits.State = 300000
		}
	case "slot", "slot-funded":
		transfer.Target = &slotTarget
		transfer.Value = new(uint256.Int)
		if kind == "slot-funded" {
			transfer.GasLimits.State = 300000
		}
	case "create", "create-funded":
		transfer.Value = new(uint256.Int)
	case "atomic":
		for i, addr := range []common.Address{logTarget, revertTarget, logTarget} {
			f := transfer
			f.Target = &addr
			if i != 2 {
				f.Flags = types.AtomicBatchFlag
			}
			tx.Frames = append(tx.Frames, f)
		}
	case "sponsored":
		// Larger than the direct-broadcast threshold. A validator must fetch it.
		transfer.Data = make([]byte, 8192)
	case "nano":
		transfer.Target = &types.NanoBlackList[0]
	case "blob":
		tx.BlobVersionedHashes = []common.Hash{{1}}
	case "self", "invalid-proof", "prefix", "deploy", "deploy-sponsored":
	default:
		return nil, fmt.Errorf("unknown scenario %q", kind)
	}
	tx.Frames = append(tx.Frames, transfer)
	for i := range tx.Frames {
		if tx.Frames[i].Value == nil {
			tx.Frames[i].Value = new(uint256.Int)
		}
	}
	digest := signer.Hash(types.NewTx(tx))
	for i, k := range keys {
		sig, err := crypto.Sign(digest[:], k.PrivateKey)
		if err != nil {
			return nil, err
		}
		proof := tx.Frames[i].Data
		proof[64] = sig[64]
		copy(proof[65:], sig[:64])
	}
	if kind == "invalid-proof" {
		tx.Frames[0].Data[65] ^= 1
	}
	return types.NewTx(tx), nil
}
