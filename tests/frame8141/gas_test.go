// Package frame8141 holds cross-fork regression vectors for the BSC port.
package frame8141

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/holiman/uint256"
)

// Keep the wire layout and prices independent of the implementation under test.
// These are fee examples only. They do not constitute valid authorizations.
type encodedFrame struct {
	Mode, Flags uint64
	Target      []byte
	Limits      [2]uint64
	Value       uint64
	Data        []byte
}

type prices struct {
	Intrinsic uint64
	Floor     uint64
}

type gasVector struct {
	Name                  string
	Frames                []string
	DataTokens, RLPTokens uint64
	PtolemyII, Amsterdam  prices
}

func TestFrameGasVectors(t *testing.T) {
	input, err := os.ReadFile("testdata/gas.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []gasVector
	if err := json.Unmarshal(input, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("missing fee examples")
	}
	for _, vector := range vectors {
		t.Run(vector.Name, func(t *testing.T) {
			var dataTokens, rlpTokens, size, execution uint64
			frames := make([]types.Frame, len(vector.Frames))
			for i, frame := range vector.Frames {
				raw, err := hex.DecodeString(frame)
				if err != nil {
					t.Fatal(err)
				}
				if err := rlp.DecodeBytes(raw, &frames[i]); err != nil {
					t.Fatal(err)
				}
				var f encodedFrame
				if err := rlp.DecodeBytes(raw, &f); err != nil {
					t.Fatal(err)
				}
				if f.Value != 0 || f.Limits[1] != 0 {
					t.Fatal("examples assume zero transfer and state limits")
				}
				// Witnesses are a suffix of both data and the encoded frame.
				// Exclude their zeros from the discount without re-encoding.
				var witnessZeros int
				if f.Mode == 3 {
					if len(f.Data) < 64 {
						t.Fatal("incomplete claim")
					}
					witnessZeros = bytes.Count(f.Data[64:], []byte{0})
				}
				tokens := func(b []byte) uint64 {
					return uint64(4*len(b) - 3*(bytes.Count(b, []byte{0})-witnessZeros))
				}
				execution += f.Limits[0]
				dataTokens += tokens(f.Data)
				rlpTokens += tokens(raw)
				size += uint64(len(raw))
			}
			if dataTokens != vector.DataTokens || rlpTokens != vector.RLPTokens {
				t.Fatalf("tokens (data, RLP) = (%d, %d), want (%d, %d)", dataTokens, rlpTokens, vector.DataTokens, vector.RLPTokens)
			}
			cost := 475*uint64(len(vector.Frames)) + 4*dataTokens
			if got := (prices{21000 + cost, 21000 + 10*rlpTokens}); got != vector.PtolemyII {
				t.Errorf("PtolemyII = %+v, want %+v", got, vector.PtolemyII)
			}
			if got := (prices{12000 + cost, 12000 + 64*size}); got != vector.Amsterdam {
				t.Errorf("Amsterdam = %+v, want %+v", got, vector.Amsterdam)
			}
			tx := types.NewTx(&types.FrameTx{
				ChainID: uint256.NewInt(56),
				Frames:  frames,
				Fees:    types.Fees{MaxFee: new(uint256.Int), MaxPriorityFeePerGas: new(uint256.Int)},
			})
			for _, amsterdam := range []bool{false, true} {
				rules := params.Rules{IsInBSC: true, IsPtolemyII: true, IsAmsterdam: amsterdam}
				quote, err := tx.FrameGasQuote(rules, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := vector.PtolemyII
				if amsterdam {
					want = vector.Amsterdam
				}
				if (prices{quote.Intrinsic, quote.Floor}) != want || quote.Execution != max(want.Intrinsic+execution, want.Floor) ||
					quote.State != 0 || quote.MaxGas != quote.Execution {
					t.Fatalf("Amsterdam=%t: quote %+v, want %+v plus %d execution", amsterdam, quote, want, execution)
				}
			}
		})
	}
}
