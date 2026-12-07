package providertraffic

import (
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
)

// Client copies the client, never its shared connection pool. Install just above
// the base transport, inside request compression and fallback wrappers.
func Client(client *http.Client, req *http.Request, account int64, standard bool) *http.Client {
	if client == nil || req == nil {
		return client
	}
	v := scope(req.Context())
	if v == nil {
		if r := current.Load(); r != nil {
			r.unscoped.Add(1)
		}
		return client
	}
	c := *client
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = &transport{base: base, v: v, account: account, standard: standard}
	return &c
}

type transport struct {
	base     http.RoundTripper
	v        *request
	account  int64
	standard bool
}

func encoding(h http.Header) string {
	s := strings.ToLower(h.Get("Content-Encoding"))
	if s == "" {
		for k, values := range h {
			if strings.EqualFold(k, "Content-Encoding") && len(values) > 0 {
				s = strings.ToLower(values[0])
				break
			}
		}
	}
	switch s {
	case "":
		return "identity"
	case "gzip", "identity", "br", "zstd", "deflate":
		return s
	}
	return "other"
}
func auto(req *http.Request, base http.RoundTripper) bool {
	t, ok := base.(*http.Transport)
	if !ok || t.DisableCompression || req.Method != http.MethodPost || req.URL.Scheme != "https" {
		return false
	}
	for k := range req.Header {
		if strings.EqualFold(k, "Accept-Encoding") || strings.EqualFold(k, "Range") || strings.EqualFold(k, "Upgrade") {
			return false
		}
	}
	return true
}

type body struct {
	io.ReadCloser
	m           *meter
	dir         int
	expected    int64
	read        atomic.Int64
	eof, failed atomic.Bool
	once        sync.Once
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.m.add(b.dir, n)
		b.read.Add(int64(n))
	}
	if err == io.EOF {
		b.eof.Store(true)
	} else if err != nil {
		b.failed.Store(true)
	}
	return n, err
}
func (b *body) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() {
		partial := err != nil || b.failed.Load() || (!b.eof.Load() && (b.expected < 0 || b.read.Load() != b.expected))
		if b.expected > 0 && b.read.Load() != b.expected {
			partial = true
		}
		b.m.finish(b.dir == 0, partial)
	})
	return err
}

type lazyGzip struct {
	raw    io.ReadCloser
	gz     *gzip.Reader
	err    error
	closed atomic.Bool
}

func (g *lazyGzip) Read(p []byte) (int, error) {
	if g.closed.Load() {
		return 0, http.ErrBodyReadAfterClose
	}
	if g.err != nil {
		return 0, g.err
	}
	if g.gz == nil {
		g.gz, g.err = gzip.NewReader(g.raw)
		if g.err != nil {
			return 0, g.err
		}
	}
	return g.gz.Read(p)
}
func (g *lazyGzip) Close() error { g.closed.Store(true); return g.raw.Close() }

type decoder struct {
	io.ReadCloser
	m *meter
}

func (d *decoder) Read(p []byte) (int, error) {
	n, err := d.ReadCloser.Read(p)
	d.m.add(2, n)
	return n, err
}

// Decoded attaches only when the existing application decoder has actually
// removed the content encoding. Never consume any additional response bytes.
func Decoded(resp *http.Response, decode func(*http.Response)) {
	if resp == nil {
		decode(resp)
		return
	}
	raw, ok := resp.Body.(*body)
	decode(resp)
	if ok && raw.dir == 1 && resp.Body != nil && resp.Header.Get("Content-Encoding") == "" {
		resp.Body = &decoder{resp.Body, raw.m}
	}
}
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	m := t.v.open(req.Context(), t.account, encoding(req.Header), req.Response != nil)
	if m == nil {
		return t.base.RoundTrip(req)
	}
	out := req.WithContext(req.Context())
	explicit := t.standard && m.r.gzip && auto(req, t.base)
	if explicit {
		out.Header = req.Header.Clone()
		if out.Header == nil {
			out.Header = make(http.Header)
		}
		out.Header.Set("Accept-Encoding", "gzip")
	}
	if req.Body != nil && req.Body != http.NoBody {
		expected := req.ContentLength
		if expected == 0 {
			expected = -1
		}
		out.Body = &body{ReadCloser: req.Body, m: m, expected: expected}
		if get := req.GetBody; get != nil {
			out.GetBody = func() (io.ReadCloser, error) {
				rc, e := get()
				if e != nil || rc == nil || rc == http.NoBody {
					return rc, e
				}
				return &replayed{ReadCloser: rc, v: t.v, req: req, account: t.account}, nil
			}
		}
	} else {
		m.finish(true, false)
	}
	resp, err := t.base.RoundTrip(out)
	if err != nil || resp == nil {
		m.finish(false, true)
		return resp, err
	}
	if resp.Request == out {
		resp.Request = req
	}
	dir := 1
	if resp.Uncompressed {
		dir = 2
	}
	m.mu.Lock()
	m.info.Code = resp.StatusCode
	m.info.Protocol = resp.Proto
	m.info.DownEncoding = encoding(resp.Header)
	m.info.Unknown = resp.Uncompressed
	m.mu.Unlock()
	if resp.Body == nil || resp.Body == http.NoBody || resp.StatusCode == 101 {
		m.finish(false, resp.StatusCode == 101)
		return resp, nil
	}
	raw := &body{ReadCloser: resp.Body, m: m, dir: dir, expected: resp.ContentLength}
	resp.Body = raw
	if explicit && !resp.Uncompressed && strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") && resp.ContentLength != 0 {
		resp.Body = &decoder{&lazyGzip{raw: raw}, m}
		resp.Header.Del("Content-Encoding")
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		resp.Uncompressed = true
	}
	return resp, nil
}

// An internal GetBody replay is only observed on the first actual read.
// Its response stays on the enclosing RoundTrip, so keep it out of failover rankings.
type replayed struct {
	io.ReadCloser
	v       *request
	req     *http.Request
	account int64
	mu      sync.Mutex
	m       *meter
	closed  bool
}

func (r *replayed) Read(p []byte) (int, error) {
	r.mu.Lock()
	if r.m == nil && !r.closed {
		m := r.v.open(r.req.Context(), r.account, encoding(r.req.Header), false)
		if m != nil {
			m.mu.Lock()
			m.info.Retry = "transport_replay"
			m.mu.Unlock()
			m.finish(false, true)
		}
		r.m = m
	}
	m := r.m
	r.mu.Unlock()
	n, e := r.ReadCloser.Read(p)
	if m != nil {
		m.add(0, n)
	}
	return n, e
}
func (r *replayed) Close() error {
	err := r.ReadCloser.Close()
	r.mu.Lock()
	r.closed = true
	m := r.m
	r.mu.Unlock()
	if m != nil {
		m.finish(true, true)
	}
	return err
}
