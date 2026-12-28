package stremio

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// quietConn stops delivering once dead is set, as after a network change.
type quietConn struct {
	net.Conn
	dead *atomic.Bool
}

func (c quietConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	for err == nil && c.dead.Load() {
		n, err = c.Conn.Read(p)
	}
	return n, err
}

// A connection gone dead is dropped, not used for every request until the
// system gives up on it.
func TestDeadConnectionIsDropped(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Proto) }))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	saved := *PingHTTP2
	defer func() { *PingHTTP2 = saved }()
	PingHTTP2.SendPingTimeout, PingHTTP2.PingTimeout = 100*time.Millisecond, 100*time.Millisecond

	tr := HTTPClient.Transport.(*http.Transport).Clone()
	defer tr.CloseIdleConnections()
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	var cur atomic.Pointer[atomic.Bool]
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := net.Dial(network, addr)
		dead := &atomic.Bool{}
		cur.Store(dead)
		return quietConn{c, dead}, err
	}
	get := func() (string, error) {
		r, err := (&http.Client{Transport: tr, Timeout: 500 * time.Millisecond}).Get(srv.URL)
		if err != nil {
			return "", err
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		return string(b), err
	}
	if p, err := get(); p != "HTTP/2.0" {
		t.Fatalf("first request: %q, %v", p, err)
	}
	cur.Load().Store(true)
	var err error
	for range 6 {
		if _, err = get(); err == nil {
			return
		}
	}
	t.Fatalf("still failing: %v", err)
}
