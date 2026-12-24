package stremio

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLoadAddons(t *testing.T) {
	useWorld(t, map[string]any{
		"a.test/manifest.json":          map[string]any{"name": "Alpha", "resources": []any{"stream"}},
		"b.test/k=SECRET/manifest.json": map[string]any{"id": "org.b", "resources": []any{"stream"}}, // no name
		"c.test/manifest.json":          "not an object",
		"d.test/manifest.json":          map[string]any{"error": "invalid debrid key"},
	})
	al := AddonList{Items: []AddonRef{
		{URL: "https://a.test/manifest.json"},
		{URL: "https://off.test/manifest.json", Disabled: true},
		{URL: "https://b.test/k=SECRET/manifest.json"},
		{URL: "https://c.test/manifest.json"},
		{URL: "https://missing.test/manifest.json"},
		{URL: "https://d.test/manifest.json"},
	}}
	got := LoadAddons(al)
	if len(got) != 5 {
		t.Fatalf("loaded %d, want 5 (disabled skipped, failures kept)", len(got))
	}
	if got[0].Manifest.Name != "Alpha" || got[1].Manifest.Name != "b.test" {
		t.Errorf("names: %q %q", got[0].Manifest.Name, got[1].Manifest.Name)
	}
	if got[2].Err == nil || got[3].Err == nil || got[4].Err == nil {
		t.Errorf("non-manifests and a 404 should fail: %v %v %v", got[2].Err, got[3].Err, got[4].Err)
	}
	ok := OKAddons(got)
	if len(ok) != 2 || ok[1].TransportURL != al.Items[2].URL {
		t.Fatalf("OKAddons = %v", ok)
	}
	for _, a := range got {
		if a.Err != nil && strings.Contains(a.Err.Error(), "SECRET") {
			t.Errorf("error leaks the addon key: %v", a.Err)
		}
	}
}

func TestCleanErr(t *testing.T) {
	inner := errors.New("connection refused")
	err := &url.Error{Op: "Get", URL: "https://torrentio.test/realdebrid=SECRET/manifest.json", Err: inner}
	got := CleanErr(err).Error()
	if strings.Contains(got, "SECRET") || !strings.Contains(got, "torrentio.test") || !errors.Is(CleanErr(err), inner) {
		t.Fatalf("CleanErr = %q", got)
	}
	// The host isn't repeated when the error already names it.
	dns := &url.Error{Op: "Get", URL: "https://x.test/k/manifest.json", Err: errors.New("lookup x.test: no such host")}
	if got := CleanErr(dns).Error(); got != "lookup x.test: no such host" {
		t.Fatalf("CleanErr = %q", got)
	}
	plain := errors.New("plain")
	if CleanErr(plain) != plain {
		t.Fatal("non-url error changed")
	}
}

// An addon that's slow or down loads from its saved manifest; one that
// answers that it's wrong still fails, and one that answers isn't replaced.
func TestLoadAddonsWithSaved(t *testing.T) {
	saved, savedTimeout := HTTPClient.Transport, HTTPClient.Timeout
	HTTPClient.Transport, HTTPClient.Timeout = savedWorld{}, 300*time.Millisecond
	t.Cleanup(func() { HTTPClient.Transport, HTTPClient.Timeout = saved, savedTimeout; ClearCaches() })
	ClearCaches()

	addr := func(host string) string { return "https://" + host + "/manifest.json" }
	hosts := []string{"slow.test", "broken.test", "gone.test", "page.test", "up.test", "new.test", "busy.test", "denied.test"}
	var al AddonList
	old := map[string]Manifest{}
	for _, h := range hosts {
		al.Items = append(al.Items, AddonRef{URL: addr(h)})
		if h != "new.test" {
			old[addr(h)] = Manifest{ID: h, Name: "saved " + h}
		}
	}
	got := LoadAddonsWith(al, old)
	for i, want := range []struct {
		name  string
		saved bool
		fails bool
	}{
		{"saved slow.test", true, false},   // timed out
		{"saved broken.test", true, false}, // 500
		{"", false, true},                  // 404: the url is wrong
		{"", false, true},                  // answered, but not a manifest
		{"Up", false, false},               // answered: the new one wins
		{"", false, true},                  // down with nothing saved
		{"saved busy.test", true, false},   // 429: rate limited
		{"", false, true},                  // 401: the key is wrong
	} {
		a := got[i]
		if (a.Err != nil) != want.fails || a.Saved != want.saved || (!want.fails && a.Manifest.Name != want.name) {
			t.Errorf("%s: name %q saved %v err %v", hosts[i], a.Manifest.Name, a.Saved, a.Err)
		}
	}
}

// savedWorld hangs on slow.test and new.test, fails with a 500 on
// broken.test, a 404 on gone.test, a 429 on busy.test and a 401 on
// denied.test, and answers on page.test with something that isn't a manifest.
type savedWorld struct{}

func (savedWorld) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	switch r.URL.Host {
	case "slow.test", "new.test":
		<-r.Context().Done()
		return nil, r.Context().Err()
	case "broken.test":
		rec.WriteHeader(http.StatusInternalServerError)
	case "gone.test":
		rec.WriteHeader(http.StatusNotFound)
	case "busy.test":
		rec.WriteHeader(http.StatusTooManyRequests)
	case "denied.test":
		rec.WriteHeader(http.StatusUnauthorized)
	case "page.test":
		rec.WriteString(`{"error":"invalid key"}`)
	default:
		rec.WriteString(`{"id":"up","name":"Up","resources":["stream"]}`)
	}
	return rec.Result(), nil
}

// An addon on this machine is asked like any other. The Stremio app's own
// server isn't.
func TestLocalhostAddons(t *testing.T) {
	var got []string
	saved := HTTPClient.Transport
	HTTPClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.URL.Host)
		rec := httptest.NewRecorder()
		rec.WriteString(`{"streams":[{"url":"http://x/1"}]}`)
		return rec.Result(), nil
	})
	t.Cleanup(func() { HTTPClient.Transport = saved; ClearStreams() })
	for host, asked := range map[string]bool{
		"localhost:3000": true, "127.0.0.1:7000": true, "[::1]:7000": true, "localhost": true,
		"127.0.0.1:11470": false, "localhost:11470": false,
	} {
		ClearStreams()
		got = nil
		s, _ := GetStreams([]Addon{testAddon(host)}, "movie", "tt1")
		if (len(got) == 1) != asked || (len(s) == 1) != asked {
			t.Errorf("%s: asked %v, %d streams", host, got, len(s))
		}
	}
	for in, want := range map[string]string{
		"localhost:3000/manifest.json":               "http://localhost:3000/manifest.json",
		"stremio://127.0.0.1:7000/abc/manifest.json": "http://127.0.0.1:7000/abc/manifest.json",
		"https://localhost:3000/manifest.json":       "https://localhost:3000/manifest.json",
		"localhost.example.com/manifest.json":        "https://localhost.example.com/manifest.json",
	} {
		if u, err := NormalizeManifestURL(in); err != nil || u != want {
			t.Errorf("%s: %s %v", in, u, err)
		}
	}
}
