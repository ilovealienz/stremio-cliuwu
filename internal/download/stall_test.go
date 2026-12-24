package download

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// dripServer sends chunks every gap, and goes quiet at stallAt.
func dripServer(t *testing.T, size, chunk, stallAt int, gap time.Duration) *httptest.Server {
	quit := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(size))
		buf := make([]byte, chunk)
		for sent := 0; sent < size; sent += chunk {
			if stallAt > 0 && sent >= stallAt {
				select {
				case <-r.Context().Done():
				case <-quit:
				}
				return
			}
			w.Write(buf)
			w.(http.Flusher).Flush()
			time.Sleep(gap)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(quit) })
	return srv
}

func withStall(t *testing.T, d time.Duration) {
	old := stallTimeout
	stallTimeout = d
	t.Cleanup(func() { stallTimeout = old })
}

func waitSettled(t *testing.T, d *Downloader) Download {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if dl := d.Snapshot()[0]; dl.State != Queued && dl.State != Active {
			return dl
		}
	}
	t.Fatal("download never settled")
	return Download{}
}

func TestStalledDownloadFails(t *testing.T) {
	freshState(t)
	withStall(t, 300*time.Millisecond)
	srv := dripServer(t, 1<<20, 64<<10, 256<<10, 0)
	path := filepath.Join(t.TempDir(), "ep.mkv")
	d := testDownloader(t)
	d.Add("ep", srv.URL+"/ep.mkv", path, Source{})

	dl := waitSettled(t, d)
	if dl.State != Failed || !errors.Is(dl.Err, errStalled) {
		t.Fatalf("got %v (%v), want failed with errStalled", dl.State, dl.Err)
	}
	if fileSize(partPath(path)) == 0 {
		t.Error("partial file gone, so it can't resume")
	}
	if _, ok := readPartInfo(path); !ok {
		t.Error("sidecar gone, so it can't resume")
	}
}

func TestSlowDownloadIsNotStalled(t *testing.T) {
	freshState(t)
	withStall(t, time.Second)
	srv := dripServer(t, 640<<10, 16<<10, 0, 50*time.Millisecond) // 2s, past the timeout
	path := filepath.Join(t.TempDir(), "ep.mkv")
	d := testDownloader(t)
	d.Add("ep", srv.URL+"/ep.mkv", path, Source{})

	if dl := waitSettled(t, d); dl.State != Done {
		t.Fatalf("got %v (%v), want done", dl.State, dl.Err)
	}
}
