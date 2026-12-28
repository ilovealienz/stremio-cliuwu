package download

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A connection cut half way says how far it got, one closed before an answer
// says so, and neither passes for a finished file.
func TestCutOffSaysSo(t *testing.T) {
	freshState(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, buf, _ := w.(http.Hijacker).Hijack()
		defer c.Close()
		switch r.URL.Path {
		case "/sized":
			io.WriteString(buf, "HTTP/1.1 200 OK\r\nContent-Length: 4096\r\n\r\n"+strings.Repeat("x", 1024))
		case "/chunked":
			io.WriteString(buf, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n400\r\n"+strings.Repeat("x", 1024)+"\r\n")
		}
		buf.Flush()
	}))
	defer srv.Close()
	for link, want := range map[string]string{
		"/sized":   "ended early at 1.0 KB of 4.0 KB",
		"/chunked": "was cut off",
		"/none":    "closed the connection",
	} {
		d := testDownloader(t)
		path := filepath.Join(t.TempDir(), "a.mkv")
		d.Add("a", srv.URL+link, path, Source{})
		for end := time.Now().Add(10 * time.Second); d.Pending() > 0 && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
		if dl := only(d); dl.State != Failed || !strings.Contains(dl.Err.Error(), want) {
			t.Errorf("%s: %v, %v", link, dl.State, dl.Err)
		}
		if fileSize(path) != 0 {
			t.Errorf("%s: kept as finished", link)
		}
	}
}
