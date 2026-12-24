package download

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsClip(t *testing.T) {
	const mb = 1 << 20
	for _, c := range []struct {
		size, said int64
		want       bool
	}{
		{3 * mb, 700 * mb, true}, {3 * mb, 0, false}, {0, 700 * mb, false},
		{40 * mb, 12000 * mb, false}, // a short episode, the pack's size
		{10 * mb, 80 * mb, false},
	} {
		if got := (Source{Size: c.said}).isClip(c.size); got != c.want {
			t.Errorf("%d of %d: %v", c.size, c.said, got)
		}
	}
}

// clipServer serves b, or an error clip while sick, with or without saying
// how long it is.
func clipServer(t *testing.T, b []byte, sized bool) (url string, sick *atomic.Bool) {
	sick = new(atomic.Bool)
	clip := bytes.Repeat([]byte("clip"), 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		body := b
		if sick.Load() {
			body = clip
		}
		if !sized {
			w.(http.Flusher).Flush()
			w.Write(body)
			return
		}
		var never atomic.Bool
		http.ServeContent(throttled{w, &never}, r, "", time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/ep.mkv", sick
}

func settled(d *Downloader) func() bool {
	return func() bool { s := only(d).State; return s == Done || s == Failed }
}

// An error clip isn't kept as the episode, doesn't cost a good partial, and
// enter fetches the real file once it's there.
func clipRefused(t *testing.T, d *Downloader) {
	b := bytes.Repeat([]byte("0123456789abcdef"), 8<<16)
	said := Source{Size: int64(len(b))}

	for _, sized := range []bool{true, false} {
		url, sick := clipServer(t, b, sized)
		sick.Store(true)
		path := filepath.Join(t.TempDir(), "ep.mkv")
		d.Add("ep", url, path, said)
		id := len(d.Snapshot()) - 1
		waitFor(t, "an answer", func() bool { s := d.Snapshot()[id].State; return s == Done || s == Failed })
		if dl := d.Snapshot()[id]; !errors.Is(dl.Err, errClip) {
			t.Fatalf("sized %v: %s, %v", sized, dl.State, dl.Err)
		}
		if left, _ := os.ReadDir(filepath.Dir(path)); len(left) > 0 {
			t.Fatalf("sized %v: left %v", sized, left)
		}
		sick.Store(false)
		d.Resume(d.Snapshot()[id].ID)
		waitFor(t, "the real file", func() bool { s := d.Snapshot()[id].State; return s == Done || s == Failed })
		sameBytes(t, path, b)
	}
}

func clipKeepsPartial(t *testing.T, d *Downloader, path string) {
	b := bytes.Repeat([]byte("0123456789abcdef"), 8<<16)
	url, sick := clipServer(t, b, true)
	d.Add("ep", url, path, Source{Size: int64(len(b))})
	stopAt(t, d, 0.1)
	sick.Store(true)
	d.Resume(only(d).ID)
	waitFor(t, "an answer", settled(d))
	if dl := only(d); !errors.Is(dl.Err, errClip) {
		t.Fatalf("%s, %v", dl.State, dl.Err)
	}
	sick.Store(false)
	d.Resume(only(d).ID)
	waitFor(t, "done", settled(d))
	if !only(d).Resume {
		t.Error("the partial was thrown away")
	}
	sameBytes(t, path, b)
}

func TestClipRefused(t *testing.T) {
	freshState(t)
	clipRefused(t, testDownloader(t))
}

func TestClipKeepsPartial(t *testing.T) {
	freshState(t)
	path := filepath.Join(t.TempDir(), "ep.mkv")
	clipKeepsPartial(t, testDownloader(t), path)
}

// A server that answers a resume past the clip's end with the clip anyway.
func TestClipInPlaceOfRange(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusPartialContent} {
		freshState(t)
		path := filepath.Join(t.TempDir(), "ep.mkv")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if code == http.StatusPartialContent {
				w.Header().Set("Content-Range", "bytes 0-3/4")
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(code)
			w.Write([]byte("clip"))
		}))
		defer srv.Close()
		os.WriteFile(partPath(path), []byte("half a file"), 0600)
		writePartInfo(path, partInfo{URL: srv.URL, Total: 500 << 20})
		d := testDownloader(t)
		d.Add("ep", srv.URL, path, Source{Size: 500 << 20})
		waitFor(t, "an answer", settled(d))
		if dl := only(d); !errors.Is(dl.Err, errClip) || fileSize(partPath(path)) == 0 {
			t.Errorf("%d: %v, partial %d bytes", code, dl.Err, fileSize(partPath(path)))
		}
	}
}

func TestAria2ClipRefused(t *testing.T) {
	d, _ := aria2Setup(t)
	clipRefused(t, d)
}

func TestAria2ClipKeepsPartial(t *testing.T) {
	d, path := aria2Setup(t)
	clipKeepsPartial(t, d, path)
}
