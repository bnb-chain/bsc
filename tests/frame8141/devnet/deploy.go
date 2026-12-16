package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/program"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/params"
)

// The factory deploys a wallet bound to the test owner. The wallet multiplies
// its permitted scope by HASCLAIM(TXPARAM(8)), so a missing signature yields
// a zero scope and reverts. The sponsored wallet only approves execution.
func deployment(owner common.Address, sponsored bool) (common.Address, common.Address, []byte) {
	factory := common.HexToAddress("0x999998")
	scope := types.ApproveExecutionAndPayment
	if sponsored {
		factory = common.HexToAddress("0x999999")
		scope = types.ApproveExecution
	}
	code := program.New().Push(8).Op(vm.TXPARAM).Push(owner).Push(params.Secp256k1VerifierAddress).Op(vm.HASCLAIM).Push(scope).Op(vm.MUL).Push(0).Push(0).Op(vm.APPROVE).Bytes()
	initcode := program.New().ReturnViaCodeCopy(code).Bytes()
	salt := common.Hash{1}
	return factory, crypto.CreateAddress2(factory, salt, crypto.Keccak256(initcode)), program.New().Create2(initcode, salt).Op(vm.POP).Bytes()
}

func deploySamples(ctx context.Context, nodes []*ethclient.Client, sender, payer *keystore.Key, record func(observation) error) error {
	for _, kind := range []string{"deploy", "deploy-sponsored"} {
		keys := []*keystore.Key{sender}
		_, wallet, _ := deployment(sender.Address, kind == "deploy-sponsored")
		want := wallet
		if kind == "deploy-sponsored" {
			keys = append(keys, payer)
			want = payer.Address
		}
		tx, err := signedFrames(0, keys, kind)
		if err != nil {
			return err
		}
		o, err := submit(ctx, nodes, tx, kind)
		if err != nil {
			return fmt.Errorf("%s: %w", kind, err)
		}
		r := o.Receipt
		if r.Status != 1 || r.Payer == nil || *r.Payer != want || len(r.FrameReceipts) != len(tx.Frames()) {
			return errors.New("deployment payment mismatch")
		}
		for _, node := range nodes {
			code, err := node.CodeAt(ctx, wallet, r.BlockNumber)
			if err != nil || len(code) == 0 {
				return fmt.Errorf("missing deployed wallet: %v", err)
			}
		}
		if err := record(o); err != nil {
			return err
		}
	}
	return nil
}
