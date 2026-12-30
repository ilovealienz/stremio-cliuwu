package download

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// offline makes every new connection fail while on, and cuts the open ones.
type offline struct {
	on    atomic.Bool
	dials atomic.Int32
	srv   *httptest.Server
}

func (o *offline) set(on bool) {
	o.on.Store(on)
	if on {
		o.srv.CloseClientConnections()
	}
}

// flakyNet serves size bytes per path, slowly enough to be cut part way.
func flakyNet(t *testing.T, body []byte) *offline {
	o := &offline{}
	o.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(slowWriter{w}, r, "a.mkv", time.Unix(1, 0), bytes.NewReader(body))
	}))
	tr := downloadClient.Transport.(*http.Transport)
	saved := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		o.dials.Add(1)
		if o.on.Load() {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ENETUNREACH}
		}
		return saved(ctx, network, addr)
	}
	t.Cleanup(func() {
		tr.DialContext = saved
		tr.CloseIdleConnections()
		o.srv.Close()
	})
	return o
}

type slowWriter struct{ http.ResponseWriter }

func (w slowWriter) Write(b []byte) (int, error) {
	time.Sleep(5 * time.Millisecond)
	n, err := w.ResponseWriter.Write(b)
	w.ResponseWriter.(http.Flusher).Flush()
	return n, err
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

// The internet goes while one of three downloads runs: all of them finish by
// themselves once it's back.
func TestQueueOutlivesLostInternet(t *testing.T) {
	freshState(t)
	body := bytes.Repeat([]byte("0123456789abcdef"), 128<<10) // 2 MB
	o := flakyNet(t, body)
	dir := t.TempDir()
	d := testDownloader(t)
	for _, n := range []string{"a", "b", "c"} {
		d.Add(n, o.srv.URL+"/"+n+".mkv", filepath.Join(dir, n+".mkv"), Source{})
	}
	until(t, "the first bytes", func() bool { return d.Snapshot()[0].Done > 256<<10 })
	o.set(true)
	was := o.dials.Load()
	until(t, "many tries", func() bool { return o.dials.Load() > was+12 })
	for _, dl := range d.Snapshot() {
		if dl.State != Queued && dl.State != Active {
			t.Fatalf("%s: %v (%v) while offline", dl.Label, dl.State, dl.Err)
		}
	}
	o.set(false)
	until(t, "the queue", func() bool { return d.Pending() == 0 })
	for _, dl := range d.Snapshot() {
		got, _ := os.ReadFile(dl.Path)
		if dl.State != Done || !bytes.Equal(got, body) {
			t.Errorf("%s: %v (%v), %d bytes", dl.Label, dl.State, dl.Err, len(got))
		}
	}
	if !d.Snapshot()[0].Resume {
		t.Error("the first started over")
	}
}

// A download waiting to try again can be stopped, removed and tried now.
func TestWaitingDownloadTakesKeys(t *testing.T) {
	freshState(t)
	saved := retryIn
	retryIn = []time.Duration{time.Hour}
	t.Cleanup(func() { retryIn = saved })
	o := flakyNet(t, []byte("whole file"))
	o.set(true)
	path := filepath.Join(t.TempDir(), "a.mkv")
	d := testDownloader(t)
	d.Add("a", o.srv.URL+"/a.mkv", path, Source{})
	waiting := func() bool { return only(d).Waiting }

	until(t, "a wait", waiting)
	if !d.Cancel(only(d).ID) || only(d).State != Cancelled {
		t.Fatalf("not stopped: %v", only(d).State)
	}
	d.Resume(only(d).ID)
	until(t, "another wait", waiting)
	o.set(false)
	if !d.Resume(only(d).ID) {
		t.Fatal("enter did nothing")
	}
	if dl := waitSettled(t, d); dl.State != Done {
		t.Fatalf("got %v (%v)", dl.State, dl.Err)
	}
}

// One server that can't be reached doesn't hold up the rest for good.
func TestDeadServerLetsOthersPast(t *testing.T) {
	freshState(t)
	o := flakyNet(t, []byte("whole file"))
	dir := t.TempDir()
	d := testDownloader(t)
	d.Add("dead", "http://nowhere.invalid/a.mkv", filepath.Join(dir, "a.mkv"), Source{})
	d.Add("good", o.srv.URL+"/b.mkv", filepath.Join(dir, "b.mkv"), Source{})
	until(t, "the good one", func() bool { return d.Snapshot()[1].State == Done })
	d.Remove(d.Snapshot()[0].ID)
}

func TestLostTellsNetworkFromLink(t *testing.T) {
	for _, err := range []error{errors.New("stopped after 10 redirects"), errors.New("x509: bad certificate"), context.Canceled} {
		var le lostErr
		if errors.As(lost(&url.Error{Op: "Get", URL: "https://a.test/KEY", Err: err}), &le) {
			t.Errorf("%v would be tried again", err)
		}
	}
	var le lostErr
	if !errors.As(lost(&url.Error{Op: "Get", Err: &net.DNSError{IsNotFound: true}}), &le) || !le.silent {
		t.Error("a failed lookup isn't taken as offline")
	}
}

func TestAria2TellsNetworkFromLink(t *testing.T) {
	for st, want := range map[aria2Status]bool{
		{ErrorCode: "2"}:  true,
		{ErrorCode: "6"}:  true,
		{ErrorCode: "19"}: true,
		{ErrorCode: "1", ErrorMsg: "No URI available."}:                                          true,
		{ErrorCode: "1", ErrorMsg: "Network problem has occurred. cause:Network is unreachable"}: true,
		{ErrorCode: "1", ErrorMsg: "Download aborted."}:                                          false,
		{ErrorCode: "22", ErrorMsg: "No URI available."}:                                         false,
		{ErrorCode: "3"}: false,
		{ErrorCode: "9"}: false,
	} {
		if got := errors.As(aria2Error(st), new(lostErr)); got != want {
			t.Errorf("%+v: tried again %v, want %v", st, got, want)
		}
	}
}
