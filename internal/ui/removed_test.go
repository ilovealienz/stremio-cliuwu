package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// twoLibraries is two addons: one has lib1, the other nothing.
type twoLibraries struct{}

func (twoLibraries) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	switch {
	case strings.HasSuffix(r.URL.Path, "/manifest.json"):
		json.NewEncoder(rec).Encode(map[string]any{"id": r.URL.Host, "name": r.URL.Host, "resources": []any{"meta"}, "types": []any{"other"}})
	case r.URL.Host == "lib.test" && strings.HasSuffix(r.URL.Path, "/meta/other/lib1.json"):
		return smokeAddons{}.RoundTrip(httptest.NewRequest("GET", "https://smoke.test/meta/other/lib1.json", nil))
	default:
		rec.WriteHeader(http.StatusNotFound)
	}
	return rec.Result(), nil
}

// A favourite outlives its addon, and opens again once an addon has it, be it
// the same one set up with another key.
func TestFavouriteOfRemovedAddon(t *testing.T) {
	r := smokeApp(t, 120, 30)
	stremio.HTTPClient.Transport = twoLibraries{}
	store.SaveAddonRefs(stremio.AddonList{Items: []stremio.AddonRef{
		{URL: "https://none.test/manifest.json"}, {URL: "https://lib.test/OLD/manifest.json"}}})
	fav := store.Favourite{ID: "lib1", Name: "A Pack", Type: "other", Base: "https://lib.test/OLD"}
	store.ToggleFav(fav)
	t.Cleanup(func() { store.RemoveFav(fav) })

	r.keys("A")
	r.waitView("lib.test")
	r.keys("down", "d")
	r.waitView("remove https://lib.test")
	r.keys("y")
	r.settle()
	r.keys("esc", "f")
	r.waitView("A Pack")
	r.keys("enter")
	r.waitView("none of your addons has it")
	r.keys("esc", "esc")

	if _, err := store.AddAddonRef("https://lib.test/NEW/manifest.json"); err != nil {
		t.Fatal(err)
	}
	r.keys("A")
	r.waitView("lib.test")
	r.settle()
	r.keys("esc", "f", "enter")
	r.waitView("Show S01E03.mkv")
}

type pathLog struct{ got *[]string }

func (l pathLog) RoundTrip(r *http.Request) (*http.Response, error) {
	*l.got = append(*l.got, r.URL.Host+r.URL.Path)
	rec := httptest.NewRecorder()
	rec.WriteString(`{"meta":{"videos":[{"id":"v1"}]}}`)
	return rec.Result(), nil
}

// A library kept as "other" is asked for under the type its addon gives it,
// whether its addon is known or not.
func TestFilesOfLibraryType(t *testing.T) {
	old := stremio.HTTPClient.Transport
	t.Cleanup(func() { stremio.HTTPClient.Transport = old })
	var got []string
	stremio.HTTPClient.Transport = pathLog{&got}
	var m stremio.Manifest
	json.Unmarshal([]byte(`{"types":["library"],"idPrefixes":["aio:"],"resources":["meta"]}`), &m)
	// The same addon set up twice: the second is asked the same way.
	addons := []stremio.Addon{
		{TransportURL: "https://aio.test/manifest.json", Manifest: m},
		{TransportURL: "https://aio2.test/manifest.json", Manifest: m},
	}
	for base, host := range map[string]string{"https://aio.test": "aio.test", "https://aio2.test": "aio2.test", "": "aio.test"} {
		got = nil
		vs, err := FetchFiles(addons, stremio.Meta{ID: "aio:1", Type: "other", Base: base})
		if err != nil || len(vs) != 1 || len(got) != 1 || got[0] != host+"/meta/library/aio:1.json" {
			t.Errorf("base %q: %v %v %v", base, vs, err, got)
		}
	}
}

// linkServer answers streams for library files: aio.test has them, other.test
// would give a wrong one.
type linkServer struct{ asked *[]string }

func (l linkServer) RoundTrip(r *http.Request) (*http.Response, error) {
	*l.asked = append(*l.asked, r.URL.Host+r.URL.Path)
	rec := httptest.NewRecorder()
	if strings.HasPrefix(r.URL.Path, "/stream/library/aio:1:") {
		json.NewEncoder(rec).Encode(map[string]any{"streams": []any{map[string]any{"url": "https://" + r.URL.Host + "/f.mkv"}}})
	} else {
		rec.WriteHeader(http.StatusNotFound)
	}
	return rec.Result(), nil
}

// A library listing its files without links, as AIOStreams does, has its
// own addon asked for a file's link when it is played or downloaded.
func TestFileLinksAskedFor(t *testing.T) {
	savedT, savedCtx := stremio.HTTPClient.Transport, ctx
	t.Cleanup(func() { stremio.HTTPClient.Transport, ctx = savedT, savedCtx; stremio.ClearStreams() })
	var asked []string
	stremio.HTTPClient.Transport = linkServer{&asked}
	var lib, other stremio.Manifest
	json.Unmarshal([]byte(`{"types":["library"],"idPrefixes":["aio:"],"resources":["meta","stream"]}`), &lib)
	json.Unmarshal([]byte(`{"types":["library"],"resources":["stream"]}`), &other)
	ctx = &appCtx{cfg: &store.Config{}, addons: []stremio.Addon{
		{TransportURL: "https://other.test/manifest.json", Manifest: other},
		{TransportURL: "https://aio.test/manifest.json", Manifest: lib}}}

	s := &fileListScreen{meta: stremio.Meta{ID: "aio:1", Type: "other", Base: "https://aio.test"},
		videos: []FileVideo{{ID: "aio:1:1"}, {ID: "aio:1:2"}, {ID: "aio:1:3", Streams: []stremio.Stream{{URL: "https://x/3.mkv"}}}}}
	ran := 0
	var run func(tea.Cmd)
	run = func(c tea.Cmd) {
		switch m := c().(type) {
		case tea.BatchMsg:
			for _, c := range m {
				if c != nil {
					run(c)
				}
			}
		case linksMsg:
			s.Update(m)
		}
	}
	run(s.withLinks([]int{1, 2}, func() tea.Cmd { ran++; return nil }))
	if ran != 1 || s.videos[1].URL() != "https://aio.test/f.mkv" || s.videos[0].URL() != "" || s.videos[2].URL() != "https://x/3.mkv" {
		t.Errorf("ran %d, links %q %q %q", ran, s.videos[0].URL(), s.videos[1].URL(), s.videos[2].URL())
	}
	if len(asked) != 1 || asked[0] != "aio.test/stream/library/aio:1:2.json" {
		t.Errorf("asked %v", asked)
	}
	if s.withLinks([]int{1, 2}, func() tea.Cmd { ran++; return nil }); ran != 2 {
		t.Error("asked again for links it has")
	}
}

// A folder downloads without the file no addon has a link for, which is asked
// for once.
func TestFolderWithAFileWithoutLink(t *testing.T) {
	var asked []string
	saved := stremio.HTTPClient.Transport
	stremio.HTTPClient.Transport = linkServer{&asked}
	t.Cleanup(func() { stremio.HTTPClient.Transport = saved; stremio.ClearStreams() })
	var lib stremio.Manifest
	json.Unmarshal([]byte(`{"types":["library"],"idPrefixes":["aio:"],"resources":["meta","stream"]}`), &lib)
	useCtx(t, &appCtx{cfg: &store.Config{DownloadDir: t.TempDir()}, downloader: download.New(),
		addons: []stremio.Addon{{TransportURL: "https://aio.test/manifest.json", Manifest: lib}}})
	s := newFileListScreen(stremio.Meta{ID: "aio:1", Type: "other", Name: "Pack", Base: "https://aio.test"})
	s.Update(filesMsg{id: s.id, videos: []FileVideo{
		{ID: "aio:1:1", Title: "P/a.mkv", Streams: []stremio.Stream{{URL: "http://127.0.0.1:1/a.mkv"}}},
		{ID: "aio:2:1", Title: "P/b.mkv"}}})

	cmd := s.downloadAll()
	for n := 0; ; n++ {
		b, ok := cmd().(tea.BatchMsg)
		if !ok {
			break
		}
		if n == 3 {
			t.Fatalf("still asking, after %d requests", len(asked))
		}
		_, cmd = s.Update(b[1]())
	}
	if len(asked) != 1 {
		t.Errorf("asked %v", asked)
	}
	ds := ctx.downloader.Snapshot()
	if len(ds) != 1 || ds[0].Label != "a.mkv" {
		t.Fatalf("queued %+v", ds)
	}
	ctx.downloader.Cancel(ds[0].ID)
}
