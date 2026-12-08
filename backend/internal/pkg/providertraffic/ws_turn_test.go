package providertraffic

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ws "github.com/coder/websocket"
)

func TestSocketReuseAndRetries(t *testing.T) {
	r, c1 := setup(t)
	c2, done := Begin(context.Background(), 31, "other", "/v1/responses")
	defer done(101)
	now := time.Unix(1800000000, 0)
	r.now = func() time.Time { return now }
	s := new(Socket)
	idle := r.newMeter()
	idle.ws = true
	idle.upClosed = true
	s.record(idle, 0, 9)
	turn := func(c context.Context, s *Socket, acc int64, turn int, partial bool) event {
		t.Helper()
		end := s.Start(c, acc, turn)
		s.record(idle, 0, 30)
		now = now.Add(2 * time.Second)
		s.record(idle, 1, 20)
		end(partial)
		end(false)
		if len(r.priority) != 2 || len(r.q) != 2 {
			t.Fatal("unexpected events", len(r.priority), len(r.q))
		}
		a, z := <-r.priority, <-r.priority
		u, d := <-r.q, <-r.q
		if a.Kind != "attempt" || a.Meta.Protocol != "ws_frame_stream" || z.Kind != "end" || z.Meta.Partial != partial || z.Up != 30 || z.Down != 20 || u.Kind != "ws_second" || d.Kind != "ws_second" || u.User != scope(c).user || u.Attempt != a.Attempt || u.Up != 30 || d.Down != 20 || d.At-u.At != 2000 || u.Request != a.Request {
			t.Fatal(a, z, u, d)
		}
		return a
	}
	a := turn(c1, s, 10, 1, false)
	b := turn(c1, s, 10, 2, true)
	c := turn(c1, s, 10, 2, true)
	RetryWS(c1, 429)
	d := turn(c1, new(Socket), 11, 1, false)
	e := turn(c2, s, 10, 1, false)
	if a.Request == b.Request || b.Request != c.Request || c.Request != d.Request || e.User != 31 || e.Request == a.Request || b.Meta.Retry != "" || c.Meta.Retry != "same" || d.Meta.Retry != "switch" || d.Meta.Cause != 429 || e.Meta.Retry != "" {
		t.Fatal("turn/retry attribution", a, b, c, d, e)
	}
	s.record(idle, 1, 4)
	idle.finish(false, false)
	z := <-r.priority
	if z.Kind != "ws_end" || z.User != 0 || z.Up != 9 || z.Down != 4 || r.count.Load() != 0 {
		t.Fatal("idle", z)
	}
}
func TestSocketCompressedTurns(t *testing.T) {
	r, ctx := setup(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		c, err := ws.Accept(w, q, &ws.AcceptOptions{CompressionMode: ws.CompressionContextTakeover})
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, b, e := c.Read(q.Context())
			if e != nil {
				return
			}
			if c.Write(q.Context(), typ, b) != nil {
				return
			}
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client, s := DialClient(srv.Client())
	c, _, err := ws.Dial(ctx, "wss"+strings.TrimPrefix(srv.URL, "https"), &ws.DialOptions{HTTPClient: client, CompressionMode: ws.CompressionContextTakeover})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	for i := 1; i <= 3; i++ {
		end := s.Start(ctx, 1, i)
		b := bytes.Repeat([]byte("test"), 3000)
		if e := c.Write(ctx, ws.MessageText, b); e != nil {
			t.Fatal(e)
		}
		_, p, e := c.Read(ctx)
		if e != nil || !bytes.Equal(p, b) {
			t.Fatal(e)
		}
		end(false)
		if len(r.priority) != 2 {
			t.Fatal("missing turn")
		}
		a, z := <-r.priority, <-r.priority
		if a.User != 12 || a.Meta.Retry != "" || z.Up < 1 || z.Down < 1 || z.Up >= 12000 || z.Down >= 12000 {
			t.Fatal(a, z)
		}
	}
}
