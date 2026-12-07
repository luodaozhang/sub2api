package providertraffic

import (
	"io"
	"net/http"
	"sync"
)

// Count the post-TLS upgraded byte stream. A pooled connection may cross
// users, so never transfer the identity of its original dialer to later turns.
func WebSocketClient(client *http.Client) *http.Client {
	r := current.Load()
	if r == nil {
		return client
	}
	if client == nil {
		client = http.DefaultClient
	}
	c := *client
	rt := c.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	c.Transport = upgrade{rt, r}
	return &c
}

type upgrade struct {
	base http.RoundTripper
	r    *recorder
}

func (t upgrade) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err == nil && resp != nil && resp.StatusCode == 101 {
		if rw, ok := resp.Body.(io.ReadWriteCloser); ok {
			m := t.r.newMeter()
			if m != nil {
				m.ws = true
				m.upClosed = true
				m.info.Protocol = "ws_frame_stream"
				t.r.active.Store(m, true)
				resp.Body = &frames{ReadWriteCloser: rw, m: m}
			}
		}
	}
	return resp, err
}

type frames struct {
	io.ReadWriteCloser
	m    *meter
	once sync.Once
}

func (f *frames) Read(b []byte) (int, error) {
	n, e := f.ReadWriteCloser.Read(b)
	f.m.add(1, n)
	return n, e
}
func (f *frames) Write(b []byte) (int, error) {
	n, e := f.ReadWriteCloser.Write(b)
	f.m.add(0, n)
	return n, e
}
func (f *frames) Close() error {
	e := f.ReadWriteCloser.Close()
	f.once.Do(func() { f.m.finish(false, e != nil) })
	return e
}
