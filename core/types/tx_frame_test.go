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

package types

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"reflect"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/holiman/uint256"
)

// framePayload uses a short dummy proof. The vectors exercise encoding and
// static constraints only, without authorizing a state transition.
func framePayload() *FrameTx {
	sender := common.HexToAddress("0x1234")
	verifier := common.HexToAddress("0x81a1")
	proof := make([]byte, 64)
	copy(proof[12:], sender[:])
	return &FrameTx{
		ChainID: uint256.NewInt(56),
		Sender:  sender,
		Frames: []Frame{
			{Mode: ModeProof, Target: &verifier, Value: new(uint256.Int), GasLimits: Limits{Execution: 3100}, Data: append(proof, 1, 2, 3)},
			{Mode: ModeVerify, Flags: ApproveExecutionAndPayment, Value: new(uint256.Int), GasLimits: Limits{Execution: 30000}},
			{Mode: ModeDefault, Flags: AtomicBatchFlag, Value: new(uint256.Int), GasLimits: Limits{Execution: 4000}},
			{Mode: ModeSender, Target: &sender, Value: uint256.NewInt(5), Data: []byte{0xaa, 1}, GasLimits: Limits{Execution: 5000}},
		},
		Fees: Fees{MaxFee: uint256.NewInt(1), MaxPriorityFeePerGas: uint256.NewInt(1)},
	}
}

// TestFrameTxEncoding pins the typed encoding and both hashes produced by
// go-ethereum at 7ef6550909252655cb12c437712302d7884c2861.
func TestFrameTxEncoding(t *testing.T) {
	tx := framePayload()
	var buf bytes.Buffer
	buf.WriteByte(FrameTxType)
	if err := tx.encode(&buf); err != nil {
		t.Fatal(err)
	}
	want := common.FromHex("06f8b938c080940000000000000000000000000000000000001234f89bf8620380940000" +
		"0000000000000000000000000000000081a1c4820c1c8080b84300000000000000000000" +
		"000000000000000000000000000000000000000012340000000000000000000000000000" +
		"000000000000000000000000000000000000010203ca010380c4827530808080ca800480" +
		"c4820fa0808080e00280940000000000000000000000000000000000001234c482138880" +
		"0582aa01c20101c0")
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("encoded %x, want %x", buf.Bytes(), want)
	}
	var decoded FrameTx
	if err := decoded.decode(want[1:]); err != nil {
		t.Fatal(err)
	}
	if err := decoded.ValidateStatic(); err != nil {
		t.Fatal(err)
	}
	if got := decoded.sigHash(nil); got != common.HexToHash("b346e36281a04c13a358c6d358b56b513805fede484269d72315cb23d141d6dc") {
		t.Fatalf("signature hash %x", got)
	}
	if got := decoded.hash(); got != common.HexToHash("952b321f2b55491a4dd867f6db884c959ad839db9a94f0dd7ecc919602dfb8cb") {
		t.Fatalf("identifying hash %x", got)
	}
	for _, i := range []int{1, 2, 3, len(want) - 1} {
		if err := decoded.decode(want[1:i]); !errors.Is(err, ErrFrameTxInvalidFormat) {
			t.Fatalf("truncated at %d: %v", i, err)
		}
	}
}

func TestFrameTxNonceKeysDecode(t *testing.T) {
	tx := framePayload()
	tx.NonceKeys = FrameNonceKeys{uint256.NewInt(1)}
	var buf bytes.Buffer
	if err := tx.encode(&buf); err != nil {
		t.Fatal(err)
	}
	if err := new(FrameTx).decode(buf.Bytes()); !errors.Is(err, ErrFrameTxInvalidFormat) || !strings.Contains(err.Error(), errNonceKeysNotEmpty.Error()) {
		t.Fatalf("nonempty nonce keys: %v", err)
	}
	// Even an element that is not a number must be rejected immediately,
	// without attempting to decode any member of the reserved list.
	if err := rlp.DecodeBytes([]byte{0xc1, 0xc0}, new(FrameNonceKeys)); !errors.Is(err, errNonceKeysNotEmpty) {
		t.Fatalf("nonce key decoded: %v", err)
	}
	if err := rlp.DecodeBytes([]byte{0x01}, new(FrameNonceKeys)); err == nil {
		t.Fatal("accepted non-list nonce keys")
	}
}

func TestFrameTxStatic(t *testing.T) {
	tx := framePayload()
	for _, n := range []int{0, 1, 64, 65} {
		tx.Frames = make([]Frame, n)
		for i := range tx.Frames {
			tx.Frames[i].Value = new(uint256.Int)
		}
		err := tx.ValidateStatic()
		if ok := n == 1 || n == 64; (err == nil) != ok {
			t.Fatalf("%d frames: %v", n, err)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*FrameTx)
	}{
		{"missing chain", func(tx *FrameTx) { tx.ChainID = nil }},
		{"missing max fee", func(tx *FrameTx) { tx.Fees.MaxFee = nil }},
		{"missing tip", func(tx *FrameTx) { tx.Fees.MaxPriorityFeePerGas = nil }},
		{"missing value", func(tx *FrameTx) { tx.Frames[1].Value = nil }},
		{"max nonce", func(tx *FrameTx) { tx.Nonce = math.MaxUint64 }},
		{"nonce keys", func(tx *FrameTx) { tx.NonceKeys = FrameNonceKeys{new(uint256.Int)} }},
		{"bad mode", func(tx *FrameTx) { tx.Frames[2].Mode = 4 }},
		{"reserved flag", func(tx *FrameTx) { tx.Frames[1].Flags = 8 }},
		{"verify value", func(tx *FrameTx) { tx.Frames[1].Value = uint256.NewInt(1) }},
		{"default value", func(tx *FrameTx) { tx.Frames[2].Value = uint256.NewInt(1) }},
		{"proof value", func(tx *FrameTx) { tx.Frames[0].Value = uint256.NewInt(1) }},
		{"proof after verify", func(tx *FrameTx) { tx.Frames[1], tx.Frames[0] = tx.Frames[0], tx.Frames[1] }},
		{"proof flags", func(tx *FrameTx) { tx.Frames[0].Flags = ApprovePayment }},
		{"proof state", func(tx *FrameTx) { tx.Frames[0].GasLimits.State = 1 }},
		{"short claim", func(tx *FrameTx) { tx.Frames[0].Data = tx.Frames[0].Data[:63] }},
		{"zero key", func(tx *FrameTx) { clear(tx.Frames[0].Data[:32]) }},
		{"execution overflow", func(tx *FrameTx) { tx.Frames[1].GasLimits.Execution = math.MaxUint64 }},
		{"state overflow", func(tx *FrameTx) { tx.Frames[1].GasLimits.State = math.MaxUint64 }},
		{"foreign execution", func(tx *FrameTx) { tx.Frames[1].Target = tx.Frames[0].Target }},
		{"batch starts on verify", func(tx *FrameTx) { tx.Frames[1].Flags = AtomicBatchFlag }},
		{"batch ends on verify", func(tx *FrameTx) { tx.Frames[3] = Frame{Mode: ModeVerify, Value: new(uint256.Int)} }},
		{"batch unfinished", func(tx *FrameTx) { tx.Frames[3].Flags = AtomicBatchFlag }},
		{"batch scope", func(tx *FrameTx) { tx.Frames[2].Flags |= ApprovePayment }},
		{"batch terminator scope", func(tx *FrameTx) { tx.Frames[3].Flags = ApprovePayment }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := framePayload()
			tc.change(tx)
			if err := tx.ValidateStatic(); !errors.Is(err, ErrFrameTxInvalidFormat) {
				t.Fatalf("want format error, got %v", err)
			}
		})
	}
}

func TestFrameTxApprovalTargets(t *testing.T) {
	tx := framePayload()
	tx.Frames[1].Target = &tx.Sender
	if err := tx.ValidateStatic(); err != nil {
		t.Fatalf("explicit sender: %v", err)
	}
	tx.Frames[1].Target = tx.Frames[0].Target
	tx.Frames[1].Flags = ApprovePayment
	if err := tx.ValidateStatic(); err != nil {
		t.Fatalf("third-party payment: %v", err)
	}
}

func TestFrameTxExpiry(t *testing.T) {
	tx := framePayload()
	expiry := Frame{Mode: ModeVerify, Target: &params.FrameTxExpiryVerifier, Data: make([]byte, 8), Value: new(uint256.Int)}
	tx.Frames[1] = expiry
	if err := tx.ValidateStatic(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []Frame{
		{Data: make([]byte, 7)},
		{Data: expiry.Data, Flags: ApprovePayment},
		{Data: expiry.Data, GasLimits: Limits{State: 1}},
	} {
		invalid.Mode, invalid.Target, invalid.Value = expiry.Mode, expiry.Target, expiry.Value
		tx.Frames[1] = invalid
		if err := tx.ValidateStatic(); !errors.Is(err, ErrFrameTxInvalidFormat) {
			t.Fatalf("invalid expiry %+v: %v", invalid, err)
		}
	}
	tx.Frames[1] = expiry
	tx.Frames = append(tx.Frames, expiry)
	if err := tx.ValidateStatic(); !errors.Is(err, ErrFrameTxInvalidFormat) {
		t.Fatalf("duplicate expiry: %v", err)
	}
}

func TestFrameTxBSCBlobs(t *testing.T) {
	tx := framePayload()
	for _, amsterdam := range []bool{false, true} {
		rules := params.Rules{IsInBSC: true, IsAmsterdam: amsterdam}
		tx.BlobVersionedHashes = nil
		if err := tx.ValidateStaticBSC(rules); !errors.Is(err, ErrTxTypeNotSupported) {
			t.Fatalf("pre-fork frame: %v", err)
		}
		rules.IsPtolemyII = true
		if err := tx.ValidateStaticBSC(rules); err != nil {
			t.Fatal(err)
		}
		tx.BlobVersionedHashes = []common.Hash{{1}}
		if err := tx.ValidateStatic(); err != nil {
			t.Fatalf("valid versioned hash: %v", err)
		}
		if err := tx.ValidateStaticBSC(rules); !errors.Is(err, ErrFrameTxBlobsNotSupported) {
			t.Fatalf("Amsterdam=%t: %v", amsterdam, err)
		}
		if got := tx.sigHash(nil); got != common.HexToHash("016f29a11724f56fd2fbcc2fef9dd4600b3dfe5dfb5d6cb66edec38de529261c") {
			t.Fatalf("signature with blob hash %x", got)
		}
	}
	tx.BlobVersionedHashes[0][0] = 2
	if err := tx.ValidateStatic(); !errors.Is(err, ErrFrameTxInvalidFormat) {
		t.Fatalf("invalid version: %v", err)
	}
	tx.BlobVersionedHashes = make([]common.Hash, params.BlobTxMaxBlobs+1)
	for i := range tx.BlobVersionedHashes {
		tx.BlobVersionedHashes[i][0] = 1
	}
	if err := tx.ValidateStatic(); !errors.Is(err, ErrFrameTxInvalidFormat) {
		t.Fatalf("excess blob hashes: %v", err)
	}
}

func TestFrameTxCopy(t *testing.T) {
	tx := framePayload()
	tx.NonceKeys = FrameNonceKeys{uint256.NewInt(1)}
	tx.BlobVersionedHashes = []common.Hash{{1}}
	copied := tx.copy()
	if !reflect.DeepEqual(tx, copied) {
		t.Fatal("copy differs from original")
	}
	want := framePayload()
	want.NonceKeys = FrameNonceKeys{uint256.NewInt(1)}
	want.BlobVersionedHashes = []common.Hash{{1}}
	tx.ChainID.Clear()
	tx.NonceKeys[0].Clear()
	tx.Frames[0].Target[0]++
	tx.Frames[1].Flags = 0
	tx.Frames[3].Value.Clear()
	tx.Frames[3].Data[0]++
	tx.Fees.MaxFee.Clear()
	tx.Fees.MaxPriorityFeePerGas.Clear()
	tx.BlobVersionedHashes[0][0]++
	if !reflect.DeepEqual(copied, want) {
		t.Fatal("copy aliases original")
	}
}

func TestFrameJSON(t *testing.T) {
	for _, f := range framePayload().Frames {
		blob, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		var decoded Frame
		if err := json.Unmarshal(blob, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Mode != f.Mode || decoded.Flags != f.Flags || !reflect.DeepEqual(decoded.Target, f.Target) ||
			decoded.GasLimits != f.GasLimits || !decoded.Value.Eq(f.Value) || !bytes.Equal(decoded.Data, f.Data) {
			t.Fatalf("roundtrip %s: %+v", blob, decoded)
		}
	}
	var f Frame
	if err := json.Unmarshal([]byte(`{"executionGas":"0x0010","stateGas":"0x01","value":"0x0002"}`), &f); err != nil {
		t.Fatal(err)
	}
	if f.GasLimits != (Limits{Execution: 16, State: 1}) || !f.Value.Eq(uint256.NewInt(2)) {
		t.Fatalf("unexpected frame %+v", f)
	}
	for _, value := range []string{"-1", "0x1" + strings.Repeat("0", 64)} {
		if err := json.Unmarshal([]byte(`{"value":"`+value+`"}`), &f); err == nil {
			t.Fatalf("accepted value %s", value)
		}
	}
}

func TestFrameSigner(t *testing.T) {
	zero, activation, amsterdam := uint64(0), uint64(10), uint64(20)
	block := big.NewInt(1)
	cfg := params.ChainConfig{
		ChainID:       big.NewInt(56),
		Parlia:        new(params.ParliaConfig),
		LondonBlock:   new(big.Int),
		PragueTime:    &zero,
		PtolemyIITime: &activation,
		AmsterdamTime: &amsterdam,
	}
	before := MakeSigner(&cfg, block, activation-1)
	at := MakeSigner(&cfg, block, activation)
	after := MakeSigner(&cfg, block, amsterdam)
	tx := NewTx(framePayload())
	if before.Equal(at) || at.Equal(before) || !at.Equal(after) || !at.Equal(LatestSigner(&cfg)) {
		t.Fatal("frame support missing from signer equality")
	}
	// Prime the cache with a permissive signer before checking earlier blocks.
	for _, signer := range []Signer{LatestSignerForChainID(cfg.ChainID), at, after} {
		from, err := Sender(signer, tx)
		if err != nil || from != *tx.FrameSender() {
			t.Fatalf("explicit sender %v, error %v", from, err)
		}
		if _, err := Sender(before, tx); !errors.Is(err, ErrTxTypeNotSupported) {
			t.Fatalf("pre-fork signer: %v", err)
		}
	}
	cfg.PtolemyIITime = nil
	for _, signer := range []Signer{MakeSigner(&cfg, block, amsterdam), LatestSigner(&cfg), NewPragueSigner(cfg.ChainID)} {
		if _, err := Sender(signer, tx); !errors.Is(err, ErrTxTypeNotSupported) {
			t.Fatalf("signer without PtolemyII: %v", err)
		}
	}
	if _, err := Sender(LatestSignerForChainID(big.NewInt(1)), tx); !errors.Is(err, ErrInvalidChainId) {
		t.Fatalf("wrong chain: %v", err)
	}
	if v, r, s := tx.RawSignatureValues(); v != nil || r != nil || s != nil {
		t.Fatal("unexpected top-level signature")
	}
	if _, err := tx.WithSignature(at, make([]byte, 65)); !errors.Is(err, ErrTxTypeNotSupported) {
		t.Fatalf("top-level signature: %v", err)
	}
}

func TestFrameTxDecodeReusedReceiver(t *testing.T) {
	tx := NewTx(framePayload())
	signer := LatestSignerForChainID(tx.ChainId())
	if _, err := Sender(signer, tx); err != nil {
		t.Fatal(err)
	}
	_ = tx.Hash()
	_ = tx.Size()

	changed := framePayload()
	changed.Sender[0]++
	changed.Frames[0].Data = append(changed.Frames[0].Data, 1)
	second := NewTx(changed)
	data, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, tx); err != nil {
		t.Fatal(err)
	}
	if from, err := Sender(signer, tx); err != nil || from != changed.Sender || tx.Hash() != second.Hash() || tx.Size() != second.Size() {
		t.Fatalf("stale transaction cache, from %v, error %v", from, err)
	}
}

func TestFrameTxHashes(t *testing.T) {
	inner := framePayload()
	signer := LatestSignerForChainID(inner.ChainID.ToBig())
	tx := NewTx(inner)
	signed, id := signer.Hash(tx), tx.Hash()
	if signed != inner.sigHash(nil) || id != inner.hash() {
		t.Fatal("unexpected transaction hashes")
	}
	for _, tc := range []struct {
		name   string
		change func(*FrameTx)
		stable bool
	}{
		{"equal witness length", func(f *FrameTx) { f.Frames[0].Data[64]++ }, true},
		{"witness length", func(f *FrameTx) { f.Frames[0].Data = append(f.Frames[0].Data, 0) }, false},
		{"key", func(f *FrameTx) { f.Frames[0].Data[0]++ }, false},
		{"message", func(f *FrameTx) { f.Frames[0].Data[32]++ }, false},
		{"sender", func(f *FrameTx) { f.Sender[0]++ }, false},
		{"nonce", func(f *FrameTx) { f.Nonce++ }, false},
		{"chain", func(f *FrameTx) { f.ChainID.SetUint64(1) }, false},
		{"target", func(f *FrameTx) { f.Frames[1].Target = &f.Sender }, false},
		{"fee", func(f *FrameTx) { f.Fees.MaxFee.Clear() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := framePayload()
			tc.change(payload)
			changed := NewTx(payload)
			if (LatestSignerForChainID(changed.ChainId()).Hash(changed) == signed) != tc.stable || changed.Hash() == id {
				t.Fatal("unexpected change in signature hash or identifying hash")
			}
		})
	}
	// A structurally decodable short claim still has well-defined hashes.
	inner.Frames[0].Data = []byte{1}
	short := NewTx(inner)
	if short.Hash() == (common.Hash{}) || !errors.Is(short.FrameTxValidateStatic(), ErrFrameTxInvalidFormat) {
		t.Fatal("invalid short claim handling")
	}
}

func TestFrameTxClaims(t *testing.T) {
	tx := framePayload()
	second := framePayload().Frames[0]
	second.Data[32] = 0x42
	tx.Frames = append([]Frame{second}, tx.Frames...)
	if err := tx.ValidateStatic(); err != nil {
		t.Fatal(err)
	}
	h := tx.sigHash(nil)
	claims := FrameTxClaims(tx.Frames, tx.Sender, h)
	want := Claim{Verifier: AddressClaimKey(*second.Target), Key: AddressClaimKey(tx.Sender), Msg: common.Hash{0x42}}
	if _, ok := claims[want]; !ok || len(claims) != 2 {
		t.Fatal("missing explicit message")
	}
	want.Msg = h
	if _, ok := claims[want]; !ok {
		t.Fatal("missing signature hash substitution")
	}
	tx.Frames[0], tx.Frames[1] = tx.Frames[1], tx.Frames[0]
	if tx.sigHash(nil) == h {
		t.Fatal("proof order missing from signature hash")
	}
	tx.Frames[0] = tx.Frames[1]
	if got := FrameTxClaims(tx.Frames, tx.Sender, tx.sigHash(nil)); len(got) != 1 {
		t.Fatal("duplicate claim counted twice")
	}
}

func TestFrameTxEnvelope(t *testing.T) {
	inner := framePayload()
	tx := NewTx(inner)
	raw, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if raw[0] != FrameTxType || tx.Size() != uint64(len(raw)) {
		t.Fatalf("invalid wire type or size: %x", raw)
	}
	var trie bytes.Buffer
	Transactions{tx}.EncodeIndex(0, &trie)
	if !bytes.Equal(trie.Bytes(), raw) {
		t.Fatal("transaction trie must use full wire payload")
	}
	if tx.To() != nil || tx.Value().Sign() != 0 || tx.Cost().Cmp(inner.Fees.MaxFee.ToBig()) != 0 || tx.Gas() == 0 || len(tx.Frames()) != 4 {
		t.Fatal("frame accessors do not match envelope")
	}
	encoded, err := rlp.EncodeToBytes(tx)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}
	rpc := bytes.Replace(blob, []byte(`"sender":`), []byte(`"from":`), 1)
	for _, decode := range []func(*Transaction) error{
		func(dst *Transaction) error { return dst.UnmarshalBinary(raw) },
		func(dst *Transaction) error { return rlp.DecodeBytes(encoded, dst) },
		func(dst *Transaction) error { return json.Unmarshal(blob, dst) },
		func(dst *Transaction) error { return json.Unmarshal(rpc, dst) },
	} {
		var decoded Transaction
		if err := decode(&decoded); err != nil {
			t.Fatal(err)
		}
		got, err := decoded.MarshalBinary()
		if err != nil || !bytes.Equal(got, raw) || decoded.Hash() != tx.Hash() {
			t.Fatalf("round trip failed: %x, %v", got, err)
		}
	}
	for _, field := range []string{`"nonceKeys":["0x1"]`, `"from":"0x0000000000000000000000000000000000000000"`} {
		invalid := append([]byte("{"+field+","), blob[1:]...)
		if err := json.Unmarshal(invalid, new(Transaction)); err == nil {
			t.Fatalf("accepted invalid %s", field)
		}
	}
	inner.BlobVersionedHashes = []common.Hash{{1}}
	signedBlob := NewTx(inner)
	if err := signedBlob.FrameTxValidateStaticBSC(params.Rules{IsPtolemyII: true, IsInBSC: true}); !errors.Is(err, ErrFrameTxBlobsNotSupported) {
		t.Fatalf("blob hash accepted: %v", err)
	}
	if signedBlob.BlobGas() != 0 || len(signedBlob.BlobHashes()) != 0 || signedBlob.BlobTxSidecar() != nil {
		t.Fatal("frame entered blob accounting")
	}
	ordinary := NewTx(&LegacyTx{})
	if ordinary.FrameTxValidateStaticBSC(params.Rules{}) != nil || ordinary.FrameSender() != nil || ordinary.FrameMaxFee() != nil || ordinary.Frames() != nil {
		t.Fatal("frame fields on ordinary transaction")
	}
}

// TestFrameTxFloorGas checks the calldata floor against frames encoded
// independently: the base cost and every byte of every frame as encoded in
// the payload, at the floor cost per byte, with no per-frame or value cost.
func TestFrameTxFloorGas(t *testing.T) {
	target := common.BytesToAddress([]byte("target"))
	frames := []Frame{
		{Mode: ModeProof, Value: new(uint256.Int), GasLimits: Limits{Execution: 5000}, Data: make([]byte, 64+100)},
		{Mode: ModeVerify, Flags: 1, Value: new(uint256.Int), GasLimits: Limits{Execution: 21000, State: 1000}},
		{Mode: ModeSender, Target: &target, Value: new(uint256.Int).Lsh(uint256.NewInt(1), 70), GasLimits: Limits{Execution: 1 << 32}, Data: []byte{0xff, 0, 0xff}},
		{Mode: ModeDefault, Target: &target, Value: new(uint256.Int), Data: []byte{0x01}},
	}
	var contentBytes uint64
	for i := range frames {
		enc, err := rlp.EncodeToBytes(&frames[i])
		if err != nil {
			t.Fatal(err)
		}
		contentBytes += uint64(len(enc))
	}
	want := params.FrameTxIntrinsicGas + params.FrameTxFloorGasPerByte*contentBytes
	have, err := FrameTxFloorGas(frames)
	if err != nil {
		t.Fatal(err)
	}
	if have != want {
		t.Fatalf("floor %d, want %d (%d content bytes)", have, want, contentBytes)
	}
	// Computing the floor materializes no encoding: the one allocation is
	// the handle of the pooled encoder buffer.
	if allocs := testing.AllocsPerRun(100, func() { FrameTxFloorGas(frames) }); allocs > 1 {
		t.Fatalf("floor computation allocates %v times, want at most 1", allocs)
	}
}
