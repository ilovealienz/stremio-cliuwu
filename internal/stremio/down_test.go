package stremio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"
)

// downWorld answers on up.test, never answers on down.test, and fails at once
// with a 500 on broken.test.
type downWorld struct{}

func (downWorld) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	switch r.URL.Host {
	case "down.test":
		<-r.Context().Done()
		return nil, r.Context().Err()
	case "broken.test":
		rec.WriteHeader(http.StatusInternalServerError)
	default:
		rec.WriteString(`{"streams":[{"name":"ok","url":"http://x/1"}]}`)
	}
	return rec.Result(), nil
}

// An addon that doesn't answer costs the timeout once, not once per episode.
func TestDownAddonIsSkipped(t *testing.T) {
	saved, savedTimeout := HTTPClient.Transport, HTTPClient.Timeout
	HTTPClient.Transport, HTTPClient.Timeout = downWorld{}, 300*time.Millisecond
	t.Cleanup(func() { HTTPClient.Transport, HTTPClient.Timeout = saved, savedTimeout; ClearCaches() })
	ClearCaches()
	addon := func(host string) Addon {
		return manifestAddon(host, `{"id":"`+host+`","resources":["stream"],"types":["series"]}`)
	}
	addons := []Addon{addon("up.test"), addon("down.test"), addon("broken.test")}
	fetch := func(id string) (time.Duration, int, int) {
		t0 := time.Now()
		s, failed := GetStreams(addons, "series", id)
		return time.Since(t0), len(s), failed
	}

	if d, n, failed := fetch("tt1:1:1"); d < 250*time.Millisecond || n != 1 || failed != 2 {
		t.Fatalf("first episode: %v, %d streams, %d failed", d, n, failed)
	}
	if d, n, failed := fetch("tt1:1:2"); d > 100*time.Millisecond || n != 1 || failed != 2 {
		t.Fatalf("next episode waited on the down addon: %v, %d streams, %d failed", d, n, failed)
	}
	if _, ok := addonDown.Get("https://broken.test"); ok {
		t.Fatal("a quick failure marked the addon down")
	}
	ForgetDownAddons() // R
	if d, _, _ := fetch("tt1:1:3"); d < 250*time.Millisecond {
		t.Fatal("R didn't ask the down addon again")
	}
}

type endless struct{}

func (endless) RoundTrip(r *http.Request) (*http.Response, error) {
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte(`{"streams":[{"name":"`))
		chunk := bytes.Repeat([]byte("a"), 1<<16)
		for {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
	}()
	return &http.Response{StatusCode: 200, Body: pr, Header: http.Header{}}, nil
}

// A reply that never ends stops at the cap instead of filling memory.
func TestEndlessReplyIsCut(t *testing.T) {
	saved := HTTPClient.Transport
	HTTPClient.Transport = endless{}
	t.Cleanup(func() { HTTPClient.Transport = saved })
	var resp struct{ Streams []Stream }
	err := GetJSON("https://endless.test/stream/movie/tt1.json", &resp)
	if err == nil || !errors.Is(err, errTooBig) {
		t.Fatalf("got %v", err)
	}
}

func TestCleanErrSaysWhatHappened(t *testing.T) {
	wrap := func(err error) error {
		return CleanErr(&url.Error{Op: "Get", URL: "https://addon.test/manifest.json", Err: err})
	}
	dns := &net.DNSError{Err: "no such host", Name: "addon.test", IsNotFound: true}
	refused := &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	for err, want := range map[error]string{
		dns:                      "can't find addon.test — offline, or the address is wrong",
		refused:                  "addon.test refused the connection",
		context.DeadlineExceeded: "addon.test didn't answer in time",
	} {
		got := wrap(err)
		if got.Error() != want || !errors.Is(got, err) && !isTimeout(got) {
			t.Errorf("%v: got %q", err, got)
		}
	}
	if !isTimeout(wrap(context.DeadlineExceeded)) {
		t.Fatal("a cleaned timeout no longer reads as one")
	}
}

// An addon that redirects doesn't tell the next host its own url, which can
// hold a key. A Referer the stream asked for stays.
func TestRedirectKeepsTheUrlPrivate(t *testing.T) {
	var got []string
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Referer")
		io.WriteString(w, `{"id":"x"}`)
	}))
	defer next.Close()
	addon := httptest.NewServer(http.RedirectHandler(next.URL, http.StatusFound))
	defer addon.Close()

	if a := FetchAddon(addon.URL + "/SECRET/manifest.json"); a.Err != nil || len(got) != 0 {
		t.Errorf("err %v, Referer %q", a.Err, got)
	}
	req, _ := http.NewRequest("GET", addon.URL+"/SECRET", nil)
	req.Header.Set("Referer", "https://site.example/")
	res, err := HTTPClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if len(got) != 1 || got[0] != "https://site.example/" {
		t.Errorf("asked-for Referer became %q", got)
	}

	loop := httptest.NewServer(http.RedirectHandler("/", http.StatusFound))
	defer loop.Close()
	if err := GetJSON(loop.URL, new(any)); err == nil {
		t.Error("a redirect loop ended without an error")
	}
}

func TestErrorsAreFitToShow(t *testing.T) {
	err := GetJSON("https://x.test/SECRET/100%/manifest.json", new(any))
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("bad url: %v", err)
	}
	err = CleanErr(&url.Error{Op: "Get", URL: "http://a%c2%9b2J.test/", Err: syscall.ECONNREFUSED})
	if s := err.Error(); s != CleanText(s) {
		t.Errorf("control characters from a host: %q", s)
	}
}

func TestReplyOfTinyValuesIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"streams":[`+strings.Repeat("0,", 7<<20)+`0]}`)
	}))
	defer srv.Close()
	var resp struct{ Streams []Stream }
	if err := GetJSON(srv.URL, &resp); !errors.Is(err, errTooBig) {
		t.Errorf("err %v, %d streams", err, len(resp.Streams))
	}
}
