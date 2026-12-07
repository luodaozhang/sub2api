package providertraffic

import (
	"bytes"
	"compress/gzip"
	"context"
	ws "github.com/coder/websocket"
	"github.com/google/uuid"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func setup(t *testing.T) (*recorder, context.Context) {
	t.Helper()
	r := &recorder{key: []byte("unit-test-secret"), gzip: true, now: time.Now, q: make(chan event, 256), priority: make(chan event, 256)}
	current.Store(r)
	t.Cleanup(func() { current.Store(nil) })
	ctx, done := Begin(context.Background(), 12, "private-session", "/v1/responses")
	t.Cleanup(func() { done(200) })
	if scope(ctx).session == "" || scope(ctx).session == "private-session" {
		t.Fatal("invalid session masking")
	}
	return r, ctx
}
func TestCompressedSSE(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, enabled := range []bool{false, true} {
			r, ctx := setup(t)
			r.gzip = enabled
			data := bytes.Repeat([]byte("data: hi\n\n"), 1000)
			var buf bytes.Buffer
			z := gzip.NewWriter(&buf)
			_, _ = z.Write(data)
			_ = z.Close()
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Header.Get("Accept-Encoding") != "gzip" || req.Header.Get("Content-Encoding") != "zstd" {
					t.Error("encoding changed")
				}
				if b, _ := io.ReadAll(req.Body); string(b) != "encoded" {
					t.Error("body changed")
				}
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write(buf.Bytes())
			}))
			s.EnableHTTP2 = h2
			s.StartTLS()
			req, _ := http.NewRequestWithContext(ctx, "POST", s.URL, strings.NewReader("encoded"))
			req.Header.Set("Content-Encoding", "zstd")
			res, err := Client(s.Client(), req, 55, true).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			Decoded(res, func(*http.Response) {})
			got, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			s.Close()
			if err != nil || !bytes.Equal(got, data) || !res.Uncompressed || res.Header.Get("Content-Encoding") != "" || (res.ProtoMajor == 2) != h2 || req.Header.Get("Accept-Encoding") != "" {
				t.Fatalf("incorrect response %v", err)
			}
			select {
			case e := <-r.priority:
				if e.Kind != "attempt" {
					t.Fatal(e.Kind)
				}
			default:
				t.Fatal("no attempt")
			}
			select {
			case e := <-r.priority:
				if e.Kind != "end" || e.Up != 7 || e.Decoded != int64(len(data)) || e.Meta.Unknown == enabled || e.Meta.Partial || e.Meta.UpEncoding != "zstd" || enabled && e.Down != int64(buf.Len()) || !enabled && e.Down != 0 {
					t.Fatalf("event=%+v info=%+v", e, e.Meta)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("not closed")
			}
		}
	}
}
func TestRetryTimeAndIsolation(t *testing.T) {
	r, ctx := setup(t)
	now := time.Unix(1796659198, 0)
	r.now = func() time.Time { return now }
	v := scope(ctx)
	for i, acct := range []int64{10, 10, 11} {
		m := v.open(ctx, acct, "identity", false)
		m.add(0, 8)
		m.finish(true, false)
		m.finish(false, false)
		e := <-r.priority
		end := <-r.priority
		s := <-r.q
		if e.Meta.Retry != []string{"", "same", "switch"}[i] || s.At != now.UnixMilli() || s.Up != 8 || e.Attempt != end.Attempt || s.Attempt != e.Attempt || e.User != 12 {
			t.Fatal("retry facts", e, s)
		}
		Retry(ctx, acct, 429)
		now = now.Add(2 * time.Second)
	}
	if len(r.q)+len(r.priority) != 0 || r.count.Load() != 0 {
		t.Fatal("decision counted as send")
	}
	other, _ := Begin(ctx, 99, "", "/v1/messages")
	m := scope(other).open(other, 11, "identity", false)
	if m.info.Retry != "" || m.user != 99 || m.req == v.id {
		t.Fatal("identity leak")
	}
	m.add(1, 3)
	now = now.Add(time.Second)
	r.flushSeconds(false)
	m.add(1, 7)
	m.finish(true, false)
	m.finish(false, false)
	if (<-r.q).Down != 3 || (<-r.q).Down != 7 {
		t.Fatal("cross second mismatch")
	}
}
func TestLimits(t *testing.T) {
	r, ctx := setup(t)
	r.q = make(chan event, 1)
	r.priority = make(chan event, 1)
	for i := 0; i < 50; i++ {
		m := scope(ctx).open(ctx, 55, "identity", false)
		m.add(0, 4)
		m.finish(true, false)
		m.finish(false, true)
	}
	if r.lost.Load() != 49 || r.dropped.Load() != 148 || r.count.Load() != 0 {
		t.Fatal("queue limits")
	}
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.test", nil)
	if Client(c, req, 1, true) != c {
		t.Fatal("unmarked traffic intercepted")
	}
	r.count.Store(maxActive)
	if scope(ctx).open(ctx, 1, "identity", false) != nil {
		t.Fatal("active cap")
	}
}
func TestConcurrency(t *testing.T) {
	r, ctx := setup(t)
	m := scope(ctx).open(ctx, 32, "identity", false)
	var wg sync.WaitGroup
	for j := 0; j < 4; j++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				m.add(0, 1)
				r.flushSeconds(false)
			}
		}()
	}
	wg.Wait()
	m.finish(true, false)
	m.finish(false, false)
	m.finish(false, false)
	<-r.priority
	e := <-r.priority
	if e.Up != 4000 || len(r.priority) > 0 {
		t.Fatal("lost or duplicate")
	}
}
func TestWSS(t *testing.T) {
	r, _ := setup(t)
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, e := ws.Accept(w, req, &ws.AcceptOptions{CompressionMode: ws.CompressionContextTakeover})
		if e != nil {
			t.Error(e)
			return
		}
		defer c.CloseNow()
		typ, b, e := c.Read(req.Context())
		if e == nil {
			_ = c.Write(req.Context(), typ, b)
		}
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, e := ws.Dial(ctx, "wss"+strings.TrimPrefix(s.URL, "https"), &ws.DialOptions{HTTPClient: WebSocketClient(s.Client()), CompressionMode: ws.CompressionContextTakeover})
	if e != nil {
		t.Fatal(e)
	}
	data := bytes.Repeat([]byte("ping"), 3000)
	if e = c.Write(ctx, ws.MessageText, data); e != nil {
		t.Fatal(e)
	}
	_, p, e := c.Read(ctx)
	if e != nil || !bytes.Equal(p, data) {
		t.Fatal(e)
	}
	_ = c.CloseNow()
	select {
	case ev := <-r.priority:
		if ev.Kind != "ws_end" || ev.User != 0 || ev.Up <= 0 || ev.Down <= 0 || ev.Up >= int64(len(data)) || ev.Down >= int64(len(data)) {
			t.Fatal(ev)
		}
	case <-ctx.Done():
		t.Fatal("no ws close")
	}
}
func TestNoBodyAndEligibility(t *testing.T) {
	_, ctx := setup(t)
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://example.test", nil)
	if !auto(req, &http.Transport{}) || auto(req, &http.Transport{DisableCompression: true}) {
		t.Fatal("auto")
	}
	for _, k := range []string{"Range", "Upgrade", "accept-encoding"} {
		req.Header[k] = []string{""}
		if auto(req, &http.Transport{}) {
			t.Fatal(k)
		}
		delete(req.Header, k)
	}
	req.Method = "HEAD"
	if auto(req, &http.Transport{}) {
		t.Fatal("HEAD")
	}
	if _, err := uuid.Parse(scope(ctx).id); err != nil {
		t.Fatal(err)
	}
}
