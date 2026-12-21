package bsc

import (
	"errors"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/p2p"
)

type failingSendRW struct {
	err error
}

func (rw *failingSendRW) ReadMsg() (p2p.Msg, error) {
	return p2p.Msg{}, rw.err
}

func (rw *failingSendRW) WriteMsg(p2p.Msg) error {
	return rw.err
}

func TestDispatchRequestCleansUpOnSendError(t *testing.T) {
	sendErr := errors.New("write broken pipe")
	peer := &Peer{
		rw:   &failingSendRW{err: sendErr},
		term: make(chan struct{}),
	}
	d := NewDispatcher(peer)

	req := &Request{
		code:      GetBlocksByRangeMsg,
		want:      BlocksByRangeMsg,
		requestID: 42,
		data:      &GetBlocksByRangePacket{RequestId: 42, Count: 1},
		timeout:   time.Second,
	}

	_, err := d.DispatchRequest(req)
	if !errors.Is(err, sendErr) {
		t.Fatalf("expected send error %v, got %v", sendErr, err)
	}

	d.mu.Lock()
	remaining := len(d.requests)
	d.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected d.requests to be empty after send error, got %d leaked entries", remaining)
	}
}
