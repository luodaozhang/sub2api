package providertraffic

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/google/uuid"
	"strings"
	"sync"
	"time"
)

type contextKey struct{}
type request struct {
	stream                     wsState
	r                          *recorder
	user                       int64
	id, session, route, client string
	mu                         sync.Mutex
	last                       string
	account, number            int64
	pending                    bool
	cause                      int
}

func scope(ctx context.Context) *request {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(contextKey{}).(*request)
	return v
}
func Enabled() bool { return current.Load() != nil }
func Begin(ctx context.Context, user int64, session, route string) (context.Context, func(int)) {
	r := current.Load()
	if r == nil || user < 1 {
		return ctx, func(int) {}
	}
	v := &request{r: r, user: user, id: uuid.NewString(), route: strings.Clone(route)}
	if session != "" {
		h := hmac.New(sha256.New, r.key)
		h.Write([]byte(session))
		v.session = hex.EncodeToString(h.Sum(nil)[:16])
	}
	if cid, ok := ctx.Value(ctxkey.ClientRequestID).(string); ok {
		if u, err := uuid.Parse(cid); err == nil {
			v.client = u.String()
		}
	}
	start := r.now().UnixMilli()
	return context.WithValue(ctx, contextKey{}, v), func(code int) {
		v.mu.Lock()
		n := v.number
		v.mu.Unlock()
		r.emit(event{Kind: "request", At: start, User: user, Request: v.id, Meta: &metadata{Session: v.session, Route: v.route, Client: v.client, Code: code, Number: n}})
	}
}

// A scheduling decision alone never produces a retry fact. Consume it only
// when a subsequent outbound attempt actually reaches the transport.
func Retry(ctx context.Context, account int64, status int) {
	v := scope(ctx)
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.last != "" && (v.account == account || account == 0) {
		v.pending = true
		v.cause = status
	}
}

type meter struct {
	r                              *recorder
	mu                             sync.Mutex
	id, req                        string
	user                           int64
	ws                             bool
	second                         int64
	bytes, totals                  [3]int64
	info                           metadata
	upClosed, downClosed, finished bool
	started                        time.Time
}

const maxActive = 32768

func (r *recorder) newMeter() *meter {
	if r.count.Add(1) > maxActive {
		r.count.Add(-1)
		r.dropped.Add(1)
		return nil
	}
	return &meter{r: r, id: uuid.NewString(), started: r.now()}
}
func (v *request) open(ctx context.Context, account int64, encoding string, redirect bool) *meter {
	m := v.r.newMeter()
	if m == nil {
		return nil
	}
	m.req = v.id
	m.user = v.user
	model, _ := ctx.Value(ctxkey.Model).(string)
	if len(model) > 128 || strings.IndexFunc(model, func(c rune) bool { return c < 33 || c > 126 }) >= 0 {
		model = ""
	}
	v.mu.Lock()
	v.number++
	meta := metadata{Account: account, Model: strings.Clone(model), Number: v.number, Session: v.session, Route: v.route, UpEncoding: encoding}
	if encoding == "ws_frame_stream" {
		meta.Protocol = encoding
		m.upClosed = true
	}
	if redirect {
		meta.Retry = "redirect"
	} else if v.pending {
		meta.Prev = v.last
		meta.Cause = v.cause
		meta.Retry = "same"
		if v.account != account {
			meta.Retry = "switch"
		}
		v.pending = false
	} else if v.number > 1 {
		meta.Retry = "other"
	}
	v.last = m.id
	v.account = account
	v.mu.Unlock()
	m.info = meta
	m.r.emit(event{Kind: "attempt", At: m.started.UnixMilli(), User: m.user, Request: m.req, Attempt: m.id, Meta: &meta})
	m.r.active.Store(m, true)
	return m
}
func (m *meter) add(dir, n int) {
	if n <= 0 {
		return
	}
	now := m.r.now().Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.finished {
		return
	}
	if m.second != now {
		m.flushLocked()
		m.second = now
	}
	m.bytes[dir] += int64(n)
	m.totals[dir] += int64(n)
}
func (m *meter) flushLocked() {
	if m.bytes == [3]int64{} {
		return
	}
	kind := "second"
	if m.ws || m.info.Protocol == "ws_frame_stream" {
		kind = "ws_second"
	}
	m.r.emit(event{Kind: kind, At: m.second * 1000, User: m.user, Request: m.req, Attempt: m.id, Up: m.bytes[0], Down: m.bytes[1], Decoded: m.bytes[2]})
	m.bytes = [3]int64{}
}
func (m *meter) finish(up, partial bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.finished {
		return
	}
	if up {
		m.upClosed = true
	} else {
		m.downClosed = true
	}
	m.info.Partial = m.info.Partial || partial
	if !m.upClosed || !m.downClosed {
		return
	}
	m.finished = true
	m.flushLocked()
	m.r.active.Delete(m)
	m.r.count.Add(-1)
	info := m.info
	kind := "end"
	if m.ws {
		kind = "ws_end"
	}
	m.r.emit(event{Kind: kind, At: m.r.now().UnixMilli(), User: m.user, Request: m.req, Attempt: m.id, Up: m.totals[0], Down: m.totals[1], Decoded: m.totals[2], Meta: &info})
}
