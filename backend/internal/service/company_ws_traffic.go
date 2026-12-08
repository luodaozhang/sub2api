package service

import (
	"context"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/providertraffic"
)

func startProviderTurn(ctx context.Context, ws any, account int64, turn int) func(bool) {
	if c, ok := ws.(*coderOpenAIWSClientConn); ok && c != nil {
		return c.traffic.Start(ctx, account, turn)
	}
	return func(bool) {}
}

// Passthrough uses distinct read and write goroutines. response.create begins
// the turn, the relay terminal callback detaches it before accepting another.
type relayTraffic struct {
	mu      sync.Mutex
	start   func(int) func(bool)
	done    func(bool)
	turn    int
	stopped bool
}

func (r *relayTraffic) begin() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	if r.done != nil {
		r.done(true)
	}
	r.turn++
	r.done = r.start(r.turn)
}
func (r *relayTraffic) finish(stop bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if stop {
		r.stopped = true
	}
	if r.done != nil {
		r.done(stop)
		r.done = nil
	}
}
