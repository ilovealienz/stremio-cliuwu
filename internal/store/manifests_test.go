package store

import (
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/stremio"
)

// fakeNet answers on each host it has with that name, and never answers
// anywhere else.
type fakeNet map[string]string

func (n fakeNet) RoundTrip(r *http.Request) (*http.Response, error) {
	name, ok := n[r.URL.Host]
	if !ok {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	rec := httptest.NewRecorder()
	rec.WriteString(`{"id":"x","name":"` + name + `","resources":["stream"]}`)
	return rec.Result(), nil
}

func useNet(t *testing.T, n fakeNet) {
	saved, savedTimeout := stremio.HTTPClient.Transport, stremio.HTTPClient.Timeout
	stremio.HTTPClient.Transport, stremio.HTTPClient.Timeout = n, 200*time.Millisecond
	t.Cleanup(func() {
		stremio.HTTPClient.Transport, stremio.HTTPClient.Timeout = saved, savedTimeout
		stremio.ClearCaches()
	})
	stremio.ClearCaches()
}

func refs(hosts ...string) stremio.AddonList {
	var al stremio.AddonList
	for _, h := range hosts {
		al.Items = append(al.Items, stremio.AddonRef{URL: "https://" + h + "/manifest.json"})
	}
	return al
}

// An addon that answered once still loads when it doesn't answer later.
func TestSavedManifestLoads(t *testing.T) {
	tempData(t)
	useNet(t, fakeNet{"a.test": "A", "b.test": "B"})
	if got := LoadAddons(refs("a.test", "b.test")); got[0].Err != nil || got[1].Err != nil {
		t.Fatalf("first load: %v %v", got[0].Err, got[1].Err)
	}
	fi, err := os.Stat(manifestsFile())
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0600 {
		t.Errorf("mode %v, want 0600: urls carry keys", fi.Mode().Perm())
	}

	useNet(t, fakeNet{"a.test": "A2"}) // b.test stops answering
	got := LoadAddons(refs("a.test", "b.test"))
	if got[0].Manifest.Name != "A2" || got[0].Saved {
		t.Errorf("a.test: %q saved %v", got[0].Manifest.Name, got[0].Saved)
	}
	if got[1].Err != nil || !got[1].Saved || got[1].Manifest.Name != "B" {
		t.Errorf("b.test: %q saved %v err %v", got[1].Manifest.Name, got[1].Saved, got[1].Err)
	}
	b, _ := os.ReadFile(manifestsFile())
	if !strings.Contains(string(b), "A2") {
		t.Error("the newer manifest wasn't saved")
	}
}

// A removed addon's manifest goes, since its url can carry a key.
func TestRemovedAddonForgotten(t *testing.T) {
	tempData(t)
	useNet(t, fakeNet{"a.test": "A", "b.test": "B"})
	LoadAddons(refs("a.test", "b.test"))
	LoadAddons(refs("a.test"))
	b, _ := os.ReadFile(manifestsFile())
	if strings.Contains(string(b), "b.test") {
		t.Errorf("removed addon kept:\n%s", b)
	}
}

// A disabled addon keeps its saved manifest, and a damaged file is ignored.
func TestSavedManifestEdges(t *testing.T) {
	tempData(t)
	useNet(t, fakeNet{"a.test": "A", "b.test": "B"})
	LoadAddons(refs("a.test", "b.test"))
	al := refs("a.test", "b.test")
	al.Items[1].Disabled = true
	LoadAddons(al)
	if b, _ := os.ReadFile(manifestsFile()); !strings.Contains(string(b), "b.test") {
		t.Error("disabled addon forgotten")
	}

	os.WriteFile(manifestsFile(), []byte("{not json"), 0600)
	useNet(t, fakeNet{})
	if got := LoadAddons(refs("a.test")); got[0].Err == nil {
		t.Error("used a damaged file")
	}
}

// Nothing changed, so nothing is written.
func TestSavedManifestNoRewrite(t *testing.T) {
	tempData(t)
	useNet(t, fakeNet{"a.test": "A"})
	LoadAddons(refs("a.test"))
	old := time.Now().Add(-time.Hour)
	os.Chtimes(manifestsFile(), old, old)
	LoadAddons(refs("a.test"))
	if fi, _ := os.Stat(manifestsFile()); fi.ModTime().After(old.Add(time.Minute)) {
		t.Error("rewrote an unchanged file")
	}
}
