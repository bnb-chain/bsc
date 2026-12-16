// Copyright 2026 The go-ethereum Authors
// This file is part of the go-ethereum library.

package miner

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

var errBidBlockAverageGasPriceTooLow = errors.New("BidBlock average gas price too low")

// frameBidGasFee includes the burn, like the ordinary private bid check.
// Multiplying a rounded per-gas price loses the remainder of the escrow.
func frameBidGasFee(tx *types.Transaction, gasUsed uint64, rules params.Rules, baseFee *big.Int) (*big.Int, error) {
	quote, err := tx.FrameGasQuote(rules, uint256.MustFromBig(baseFee))
	if err != nil {
		return nil, err
	}
	_, returned, err := core.FrameFeeSplit(gasUsed, baseFee, uint256.MustFromBig(tx.GasTipCap()), &quote.MaxCost)
	if err != nil {
		return nil, err
	}
	return new(uint256.Int).Sub(&quote.MaxCost, &returned).ToBig(), nil
}

func validateBidBlockAverageGasPrice(
	gasFee *big.Int,
	receipts types.Receipts,
	systemTxStart int,
	minGasPrice *big.Int,
) (*big.Int, uint64, error) {
	gasUsed := calcNonSystemGasUsed(receipts[:systemTxStart])
	if gasUsed == 0 {
		return nil, 0, nil
	}
	avgGasPrice := new(big.Int).Div(new(big.Int).Set(gasFee), new(big.Int).SetUint64(gasUsed))
	if avgGasPrice.Cmp(minGasPrice) < 0 {
		return avgGasPrice, gasUsed, fmt.Errorf("%w, avg:%v, min:%v", errBidBlockAverageGasPriceTooLow, avgGasPrice, minGasPrice)
	}
	return avgGasPrice, gasUsed, nil
}

func calcNonSystemGasUsed(
	receipts types.Receipts,
) uint64 {
	gasUsed := uint64(0)
	for _, receipt := range receipts {
		gasUsed += receipt.GasUsed
	}
	return gasUsed
}
