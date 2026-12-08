package providertraffic

import (
	"context"
	"github.com/google/uuid"
	"net/http"
	"sync"
)

// Socket is owned by a single upstream connection. Never hold its lock across
// network I/O. The pool can keep a read pending while the next turn starts.
type Socket struct {
	mu     sync.Mutex
	active *meter
}

func DialClient(c *http.Client) (*http.Client, *Socket) {
	if !Enabled() {
		return c, nil
	}
	s := new(Socket)
	return wrapWebSocket(c, s), s
}
func (s *Socket) record(idle *meter, dir, n int) {
	if s == nil {
		idle.add(dir, n)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		s.active.add(dir, n)
	} else {
		idle.add(dir, n)
	}
}

// One logical turn may be sent repeatedly, including on a fresh connection
// after account failover. Keep only the current turn, never a conversation map.
type wsState struct {
	turn    int
	current *request
	retry   bool
	status  int
}

func RetryWS(ctx context.Context, status int) {
	if v := scope(ctx); v != nil {
		v.mu.Lock()
		if v.stream.current != nil {
			v.stream.retry = true
			v.stream.status = status
		}
		v.mu.Unlock()
	}
}
func (s *Socket) Start(ctx context.Context, account int64, turn int) func(bool) {
	v := scope(ctx)
	if s == nil || v == nil || turn < 1 {
		return func(bool) {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		v.r.dropped.Add(1)
		return func(bool) {}
	}
	v.mu.Lock()
	w := &v.stream
	if w.current == nil || (!w.retry && w.turn != turn) {
		w.current = &request{r: v.r, user: v.user, id: uuid.NewString(), session: v.session, route: v.route}
	} else {
		retryCtx := context.WithValue(ctx, contextKey{}, w.current)
		Retry(retryCtx, 0, w.status)
	}
	w.turn, w.retry, w.status = turn, false, 0
	m := w.current.open(ctx, account, "ws_frame_stream", false)
	v.mu.Unlock()
	if m == nil {
		return func(bool) {}
	}
	s.active = m
	return func(partial bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.active != m {
			return
		}
		s.active = nil
		m.finish(false, partial)
	}
}
