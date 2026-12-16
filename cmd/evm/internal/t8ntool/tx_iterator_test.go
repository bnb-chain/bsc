// Copyright 2026 The go-ethereum Authors
// This file is part of go-ethereum.
//
// go-ethereum is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// go-ethereum is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with go-ethereum. If not, see <http://www.gnu.org/licenses/>.

package t8ntool

import (
	"crypto/ecdsa"
	"testing"

	"github.com/ethereum/go-ethereum/core/types"
)

func TestFrameTxSecretKey(t *testing.T) {
	entry := &txWithKey{tx: types.NewTx(&types.FrameTx{}), key: new(ecdsa.PrivateKey)}
	if _, err := signUnsignedTransactions([]*txWithKey{entry}, nil); err == nil {
		t.Fatal("accepted a top-level signing key for a frame transaction")
	}
	entry.key = nil
	if txs, err := signUnsignedTransactions([]*txWithKey{entry}, nil); err != nil || len(txs) != 1 || txs[0] != entry.tx {
		t.Fatalf("frame transaction lost, error %v", err)
	}
}
