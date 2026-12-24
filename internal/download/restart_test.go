package download

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
)

// A link that now leads to a file of another size starts over, rather than
// joining two files together.
func TestResumeOfAnotherFile(t *testing.T) {
	freshState(t)
	body := bytes.Repeat([]byte("B"), 3000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "x.mkv", time.Time{}, bytes.NewReader(body))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "x.mkv")
	dl := &Download{ID: 1, URL: srv.URL, Path: path}
	d := New()

	for _, c := range []struct {
		total int64
		want  error
	}{{5000, errMismatch}, {3000, nil}, {0, nil}} {
		deleteFiles(path)
		os.Remove(path)
		os.WriteFile(partPath(path), body[:1000], 0644)
		writePartInfo(path, partInfo{URL: srv.URL, Total: c.total})
		if err := d.fetch(dl); !errors.Is(err, c.want) {
			t.Fatalf("was %d bytes: %v", c.total, err)
		}
		if c.want != nil {
			if err := d.fetch(dl); err != nil { // enter starts over
				t.Fatal(err)
			}
		}
		if b, _ := os.ReadFile(path); !bytes.Equal(b, body) {
			t.Fatalf("was %d bytes: got %d bytes that aren't the file", c.total, len(b))
		}
	}
}

// Downloads still waiting their turn are there after a restart.
func TestQueueSurvivesRestart(t *testing.T) {
	freshState(t)
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100000")
		w.Write([]byte("hello"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	d := testDownloader(t)
	for _, n := range []string{"1", "2"} {
		d.Add("ep "+n, srv.URL+"/"+n, filepath.Join(dir, n+".mkv"), Source{})
	}
	t.Cleanup(func() {
		for _, it := range d.Snapshot() {
			d.Remove(it.ID)
		}
	})

	again := New()
	again.Load()
	var waiting Download
	for _, it := range again.Snapshot() {
		if it.Label == "ep 2" {
			waiting = it
		}
	}
	if waiting.URL != srv.URL+"/2" || waiting.State != Cancelled {
		t.Fatalf("after a restart: %+v", again.Snapshot())
	}
}

// A stop that lands once the last byte is in leaves a finished download.
func TestStopAfterTheLastByte(t *testing.T) {
	freshState(t)
	path := filepath.Join(t.TempDir(), "x.mkv")
	os.WriteFile(partPath(path), []byte("video"), 0644)
	writePartInfo(path, partInfo{URL: "http://x.test/x", Total: 5})
	d := New()
	d.items = []*Download{{ID: 1, URL: "http://x.test/x", Path: path, State: Queued}}
	d.cancel[1] = true
	d.worker()
	if it := d.Snapshot()[0]; it.State != Done || fileSize(path) != 5 {
		t.Fatalf("%v, %d bytes", it.State, fileSize(path))
	}
}

// A list that can't be read is kept rather than saved over.
func TestUnreadableIndexIsKept(t *testing.T) {
	freshState(t)
	os.MkdirAll(store.DownloadsFile(), 0700) // root can read any file, but not a folder
	New().Load()
	if left, _ := filepath.Glob(store.DownloadsFile() + ".corrupt-*"); len(left) != 1 {
		t.Fatalf("moved aside: %v", left)
	}
}

// A partial whose sidecar another program has open isn't started over: its
// bytes stay for when the sidecar can be read again.
func TestHeldSidecarKeepsPartial(t *testing.T) {
	freshState(t)
	body := bytes.Repeat([]byte("B"), 3000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "x.mkv", time.Time{}, bytes.NewReader(body))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "x.mkv")
	os.WriteFile(partPath(path), body[:1000], 0644)
	os.MkdirAll(infoPath(path), 0700) // reads fail, as when held
	d := New()
	if err := d.fetch(&Download{ID: 1, URL: srv.URL, Path: path}); !errors.Is(err, errHeld) {
		t.Fatalf("fetch = %v", err)
	}
	if b, _ := os.ReadFile(partPath(path)); len(b) != 1000 {
		t.Fatalf("partial now %d bytes", len(b))
	}

	// Listed after a restart too, to carry on from.
	b, _ := json.Marshal(downloadIndex{Items: []downloadRecord{{Label: "x", Path: path, URL: srv.URL}}})
	os.MkdirAll(filepath.Dir(store.DownloadsFile()), 0700)
	os.WriteFile(store.DownloadsFile(), b, 0600)
	again := New()
	again.Load()
	if s := again.Snapshot(); len(s) != 1 || s[0].URL != srv.URL || s[0].State != Cancelled {
		t.Fatalf("after a restart: %+v", s)
	}

	os.Remove(infoPath(path))
	writePartInfo(path, partInfo{URL: srv.URL, Total: 3000})
	if err := d.fetch(&Download{ID: 1, URL: srv.URL, Path: path}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, body) {
		t.Fatalf("got %d bytes", len(b))
	}
}
