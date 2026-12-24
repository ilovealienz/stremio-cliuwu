package download

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A download that finishes while another program has its file open waits for
// it rather than failing.
func TestFinishWhileFileIsOpen(t *testing.T) {
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "2097152")
		w.Write(make([]byte, 1048576))
		w.(http.Flusher).Flush()
		<-gate
		w.Write(make([]byte, 1048576))
	}))
	defer srv.Close()
	freshState(t)

	path := filepath.Join(t.TempDir(), "ep.mkv")
	d := testDownloader(t)
	d.Add("ep", srv.URL+"/ep.mkv", path, Source{})
	var f *os.File
	for i := 0; i < 200 && f == nil; i++ {
		time.Sleep(10 * time.Millisecond)
		f, _ = os.Open(partPath(path))
	}
	if f == nil {
		t.Fatal("never started")
	}
	close(gate)
	time.Sleep(time.Second)
	f.Close()

	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if s := d.Snapshot()[0]; s.State == Done || s.State == Failed {
			break
		}
	}
	if s := d.Snapshot()[0]; s.State != Done {
		t.Fatalf("state %v: %v", s.State, s.Err)
	}
	if fileSize(path) != 2097152 {
		t.Errorf("%d bytes", fileSize(path))
	}
}
