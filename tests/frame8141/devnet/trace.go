package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/params"
)

type frameTrace struct {
	GasUsage *tracing.TxGasUsage
	Payer    common.Address
	Failed   bool
	Frames   []struct {
		FrameIndex                                   int
		Mode, Status, ExecutionGasUsed, StateGasUsed uint64
		Caller, Origin, Target                       common.Address
		BatchStart                                   *int
		RolledBack                                   bool
		Call                                         json.RawMessage
	}
	StructLogs []struct{ FrameIndex *int }
}

func checkTrace(ctx context.Context, c *ethclient.Client, tx *types.Transaction, r *types.Receipt, amsterdam bool) error {
	hash := tx.Hash()
	sender := *tx.FrameSender()
	var calls frameTrace
	for _, tracer := range []string{"callTracer", ""} {
		opts := map[string]string{}
		if tracer != "" {
			opts["tracer"] = tracer
		}
		var t frameTrace
		if err := c.Client().CallContext(ctx, &t, "debug_traceTransaction", hash, opts); err != nil {
			return err
		}
		if (t.GasUsage != nil) != amsterdam || t.Payer != *r.Payer || t.Failed != (r.Status == 0) || len(t.Frames) != len(r.FrameReceipts) {
			return fmt.Errorf("%s trace header mismatch", tracer)
		}
		for i, f := range t.Frames {
			frame := tx.Frames()[i]
			receipt := r.FrameReceipts[i]
			caller := params.FrameTxEntryPoint
			if frame.Mode == types.ModeSender {
				caller = sender
			}
			if f.FrameIndex != i || f.Mode != frame.Mode || f.Caller != caller || f.Origin != caller || f.Target != frame.ResolvedTarget(sender) ||
				f.Status != receipt.Status || f.ExecutionGasUsed != receipt.GasUsed || f.StateGasUsed != receipt.StateGasUsed {
				return fmt.Errorf("%s frame %d mismatch", tracer, i)
			}
			if (f.Status == 2 || frame.Mode == types.ModeProof) && len(f.Call) > 0 {
				return fmt.Errorf("unexpected call frame %d", i)
			}
			if r.Status == 0 && i >= 3 && i <= 5 && (f.BatchStart == nil || *f.BatchStart != 3 || f.RolledBack != (i != 5)) {
				return fmt.Errorf("batch metadata frame %d", i)
			}
		}
		if tracer == "" {
			if len(t.StructLogs) == 0 {
				return errors.New("missing opcode log")
			}
			for _, op := range t.StructLogs {
				if op.FrameIndex == nil || *op.FrameIndex < 0 || *op.FrameIndex >= len(t.Frames) || t.Frames[*op.FrameIndex].Status == 2 {
					return errors.New("invalid opcode attribution")
				}
			}
		} else {
			calls = t
		}
	}
	var pre struct {
		Pre, Post map[common.Address]json.RawMessage
	}
	if err := c.Client().CallContext(ctx, &pre, "debug_traceTransaction", hash, map[string]any{"tracer": "prestateTracer", "tracerConfig": map[string]bool{"diffMode": true}}); err != nil {
		return err
	}
	if pre.Pre[sender] == nil || pre.Pre[*r.Payer] == nil || pre.Post[recipient] == nil {
		return errors.New("prestate diff missing participant")
	}
	for method, id := range map[string]any{"debug_traceBlockByNumber": hexutil.EncodeBig(r.BlockNumber), "debug_traceBlockByHash": r.BlockHash} {
		var block []struct {
			TxHash common.Hash
			Result frameTrace
			Error  string
		}
		if err := c.Client().CallContext(ctx, &block, method, id, map[string]string{"tracer": "callTracer"}); err != nil {
			return err
		}
		for _, item := range block {
			if item.Error != "" {
				return fmt.Errorf("%s: %s", method, item.Error)
			}
		}
		if int(r.TransactionIndex) >= len(block) || block[r.TransactionIndex].TxHash != hash || !reflect.DeepEqual(block[r.TransactionIndex].Result, calls) {
			return fmt.Errorf("%s transaction trace mismatch", method)
		}
	}
	return nil
}
