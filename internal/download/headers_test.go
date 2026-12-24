package download

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
)

// headerServer serves b from /ep.mkv only to requests carrying the wanted
// headers, each once. /go redirects there through another host name.
func headerServer(t *testing.T, b []byte) (srv *httptest.Server, asked *atomic.Int64) {
	asked = new(atomic.Int64)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		one := func(k, v string) bool { return reflect.DeepEqual(r.Header.Values(k), []string{v}) }
		ok := one("User-Agent", "Stremio") && one("Referer", "https://x.example/a, b")
		if r.URL.Path == "/go" {
			if !ok || !one("Authorization", "secret") {
				http.Error(w, "headers", http.StatusForbidden)
				return
			}
			http.Redirect(w, r, strings.Replace("http://"+r.Host, "127.0.0.1", "localhost", 1)+"/ep.mkv", http.StatusFound)
			return
		}
		if !ok || r.Header.Get("Authorization") != "" {
			t.Errorf("%s: %v", r.URL, r.Header)
			http.Error(w, "headers", http.StatusForbidden)
			return
		}
		asked.Add(1)
		var never atomic.Bool
		http.ServeContent(throttled{w, &never}, r, "", time.Time{}, bytes.NewReader(b))
	}))
	t.Cleanup(srv.Close)
	return srv, asked
}

var wanted = Source{Headers: map[string]string{
	"User-Agent": "Stremio", "Referer": "https://x.example/a, b", "Authorization": "secret"}}

// The addon's headers go with the download, through a redirect, and with a
// resume after a restart. A login isn't passed on to another host.
func headersSurvive(t *testing.T, d *Downloader, path string) {
	b := bytes.Repeat([]byte("0123456789abcdef"), 8<<16)
	srv, asked := headerServer(t, b)
	d.Add("ep", srv.URL+"/go", path, wanted)
	stopAt(t, d, 0.1)
	before := asked.Load()

	for _, find := range []func(*Downloader){(*Downloader).Load, func(d *Downloader) { d.Scan(filepath.Dir(path)) }} {
		again := testDownloader(t)
		find(again)
		if got := only(again); !reflect.DeepEqual(got.Source, wanted) {
			t.Fatalf("after a restart: %+v", got)
		}
	}
	again := testDownloader(t)
	again.Load()
	again.Resume(only(again).ID)
	waitFor(t, "done", func() bool { s := only(again).State; return s == Done || s == Failed })
	if dl := only(again); dl.State != Done || !dl.Resume {
		t.Fatalf("%s: %v, resumed %v", dl.State, dl.Err, dl.Resume)
	}
	if asked.Load() == before {
		t.Error("nothing asked on resume")
	}
	sameBytes(t, path, b)
}

func TestHeaders(t *testing.T) {
	freshState(t)
	path := filepath.Join(t.TempDir(), "ep.mkv")
	headersSurvive(t, testDownloader(t), path)
}

func TestAria2Headers(t *testing.T) {
	d, path := aria2Setup(t)
	headersSurvive(t, d, path)
}

// One that never started keeps its headers over a restart too.
func TestQueuedKeepsHeaders(t *testing.T) {
	freshState(t)
	d := New()
	d.items = []*Download{{ID: 1, URL: "http://x/ep.mkv", Path: filepath.Join(t.TempDir(), "ep.mkv"), State: Queued, Source: wanted}}
	d.save()
	again := New()
	again.Load()
	if got := only(again); !reflect.DeepEqual(got.Source, wanted) {
		t.Fatalf("%+v", got)
	}
	d.items[0].State = Done
	d.save()
	if b, _ := store.ReadFile(store.DownloadsFile()); bytes.Contains(b, []byte("secret")) {
		t.Error("kept after finishing")
	}
}
