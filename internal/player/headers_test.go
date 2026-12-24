package player

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"stremio-cliuwu/internal/stremio"
)

// The headers an addon asks for are sent for its stream, seeks included, and
// not for the next file.
func TestRealMpvSendsHeaders(t *testing.T) {
	p := realMpv(t)
	file := clip(t, 300)
	var mu sync.Mutex
	seen := map[string][]http.Header{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = append(seen[r.URL.Path], r.Header.Clone())
		mu.Unlock()
		http.ServeFile(w, r, file)
	}))
	defer srv.Close()

	req := episodeReq(vid(53, 1), srv.URL+"/a.mkv")
	req.Resume = 200
	req.Headers = stremio.Headers{"User-Agent": "Stremio", "Referer": `https://x.example/?a=1,2&b="q"`, "X-Key": "a: b, c"}
	p.play(req)
	waitFor(t, "position past 200", 10*time.Second, func() bool { return p.State().Pos >= 200 })
	p.play(episodeReq(vid(53, 2), srv.URL+"/b.mkv"))
	waitFor(t, "the next file", 10*time.Second, func() bool {
		st := p.State()
		return st.VideoID == vid(53, 2) && st.Duration > 0 && !st.Loading
	})

	mu.Lock()
	defer mu.Unlock()
	if len(seen["/a.mkv"]) == 0 || len(seen["/b.mkv"]) == 0 {
		t.Fatalf("requests: %v", seen)
	}
	for _, h := range seen["/a.mkv"] {
		for k, v := range req.Headers {
			if !reflect.DeepEqual(h.Values(k), []string{v}) {
				t.Errorf("%s: %q, want %q", k, h.Values(k), v)
			}
		}
	}
	for _, h := range seen["/b.mkv"] {
		if h.Get("User-Agent") == "Stremio" || h.Get("Referer") != "" || h.Get("X-Key") != "" {
			t.Errorf("the next file got them too: %v", h)
		}
	}
}
