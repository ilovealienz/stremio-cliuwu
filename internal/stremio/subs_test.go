package stremio

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSubsPaths(t *testing.T) {
	q := SubsQuery{MediaType: "series", VideoID: "tt1:2:3"}
	if p := q.paths(); len(p) != 1 || p[0] != "/subtitles/series/tt1:2:3.json" {
		t.Fatalf("no hints: %v", p)
	}
	q.Hash, q.Size, q.Filename = "abc123", 1234, "Show S02E03 [1080p].mkv"
	p := q.paths()
	want := "/subtitles/series/tt1:2:3/videoHash=abc123&videoSize=1234&filename=Show%20S02E03%20%5B1080p%5D.mkv.json"
	if len(p) != 2 || p[0] != want || p[1] != "/subtitles/series/tt1:2:3.json" {
		t.Fatalf("with hints: %v", p)
	}
	if got := (SubsQuery{VideoID: "tt9"}).path(false); got != "/subtitles/movie/tt9.json" {
		t.Errorf("default type: %s", got)
	}
}

func TestGetSubtitles(t *testing.T) {
	os := manifestAddon("os.test", `{"name":"OpenSubtitles","resources":["subtitles"],"types":["movie","series"]}`)
	aio := manifestAddon("aio.test", `{"name":"AIO","resources":[{"name":"subtitles","types":["series"],"idPrefixes":["tt"]}]}`)
	streamsOnly := manifestAddon("tio.test", `{"name":"Torrentio","resources":["stream"]}`)
	w := useWorld(t, map[string]any{
		// hash-matched answer and the plain one, with an overlap
		"os.test/subtitles/series/tt1:1:1/videoHash=h.json": map[string]any{"subtitles": []any{
			map[string]any{"id": "1", "url": "https://s/1.srt", "lang": "eng", "SubtitleFileName": "Exact.Release.srt"},
		}},
		"os.test/subtitles/series/tt1:1:1.json": map[string]any{"subtitles": []any{
			map[string]any{"id": "1", "url": "https://s/1.srt", "lang": "eng"},
			map[string]any{"id": "2", "url": "https://s/2.srt", "lang": "fre"},
			map[string]any{"id": "x", "url": "", "lang": "eng"},
		}},
		"aio.test/subtitles/series/tt1:1:1.json": map[string]any{"subtitles": []any{
			map[string]any{"id": "3", "url": "https://s/3.srt", "lang": "en"},
			map[string]any{"id": "4", "url": "https://s/4.srt", "lang": "pt-BR"},
		}},
	})
	addons := []Addon{os, aio, streamsOnly}
	if n := len(SubtitleAddons(addons, "series", "tt1:1:1")); n != 2 {
		t.Fatalf("subtitle addons = %d", n)
	}

	got, _ := GetSubtitles(addons, SubsQuery{MediaType: "series", VideoID: "tt1:1:1", Hash: "h"}, "fre, eng")
	var order []string
	for _, s := range got {
		order = append(order, s.ID+"/"+LangName(s.Lang)+"/"+s.Addon)
	}
	// French first (first preference), then English by addon order, then the
	// rest; the hash-matched copy of 1 wins over the plain one.
	if strings.Join(order, " ") != "2/French/OpenSubtitles 1/English/OpenSubtitles 3/English/AIO 4/Portuguese/AIO" {
		t.Fatalf("order = %v", order)
	}
	if got[1].Label() != "Exact.Release.srt" {
		t.Errorf("hash-matched result not kept: %q", got[1].Label())
	}

	GetSubtitles(addons, SubsQuery{MediaType: "series", VideoID: "tt1:1:1", Hash: "h"}, "eng")
	if n := w.count("os.test/subtitles/series/tt1:1:1.json"); n != 1 {
		t.Errorf("cached result asked again: %d", n)
	}

	// Nothing found isn't cached.
	GetSubtitles(addons, SubsQuery{MediaType: "series", VideoID: "tt2:1:1"}, "eng")
	GetSubtitles(addons, SubsQuery{MediaType: "series", VideoID: "tt2:1:1"}, "eng")
	if n := w.count("os.test/subtitles/series/tt2:1:1.json"); n != 2 {
		t.Errorf("empty result cached: asked %d times", n)
	}
}

// A film with a kitsu or tmdb id is asked for by its imdb id where the addon
// has nothing under its own.
func TestGetSubtitlesByImdbID(t *testing.T) {
	sub := func(id string) any {
		return map[string]any{"subtitles": []any{map[string]any{"id": id, "url": "https://s/" + id + ".srt", "lang": "eng"}}}
	}
	w := useWorld(t, map[string]any{
		"meta.test/meta/movie/kitsu:176.json":               map[string]any{"meta": map[string]any{"id": "kitsu:176", "name": "Film", "imdb_id": "tt245429"}},
		"meta.test/meta/movie/tmdb:9.json":                  map[string]any{"meta": map[string]any{"id": "tmdb:9", "name": "No imdb id"}},
		"bare.test/subtitles/movie/tt245429.json":           sub("bare"),
		"tt.test/subtitles/movie/tt245429/videoHash=h.json": sub("hash"),
		"tt.test/subtitles/movie/tt245429.json":             sub("tt"),
		"own.test/subtitles/movie/kitsu:176.json":           sub("own"),
		"own.test/subtitles/movie/tt245429.json":            sub("twice"),
	})
	addons := []Addon{
		manifestAddon("meta.test", `{"name":"Meta","types":["movie"],"resources":["meta"]}`),
		manifestAddon("bare.test", `{"name":"Bare","types":["movie"],"resources":["subtitles"],"idPrefixes":["tt"]}`),
		manifestAddon("tt.test", `{"name":"TT","resources":[{"name":"subtitles","types":["movie"],"idPrefixes":["tt"]}]}`),
		manifestAddon("own.test", `{"name":"Own","resources":["subtitles"]}`),
	}
	ids := func(q SubsQuery) string {
		var out []string
		subs, _ := GetSubtitles(addons, q, "eng")
		for _, s := range subs {
			out = append(out, s.ID)
		}
		return strings.Join(out, " ")
	}
	if got := ids(SubsQuery{MediaType: "movie", VideoID: "kitsu:176", Hash: "h"}); got != "bare hash tt own" {
		t.Errorf("kitsu film: %q", got)
	}
	if n := w.count("tt.test/subtitles/movie/kitsu:176.json"); n != 0 {
		t.Errorf("asked an addon %d times for an id it doesn't take", n)
	}
	if got := ids(SubsQuery{MediaType: "movie", VideoID: "tmdb:9"}); got != "" {
		t.Errorf("film with no imdb id: %q", got)
	}
	ids(SubsQuery{MediaType: "movie", VideoID: "tt9"})
	if n := w.count("meta.test/meta/movie/tt9.json"); n != 0 {
		t.Errorf("looked up a film that already has its imdb id")
	}
}

// limited answers 429 for one path.
type limited struct {
	*world
	path string
}

func (l limited) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host+r.URL.EscapedPath() == l.path {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusTooManyRequests)
		return rec.Result(), nil
	}
	return l.world.RoundTrip(r)
}

// A list that's short because an addon failed is reported and asked for again.
func TestGetSubtitlesAddonDown(t *testing.T) {
	sub := func(id string) any {
		return map[string]any{"subtitles": []any{map[string]any{"id": id, "url": "https://s/" + id + ".srt", "lang": "eng"}}}
	}
	w := useWorld(t, map[string]any{
		"meta.test/meta/movie/kitsu:1.json":   map[string]any{"meta": map[string]any{"id": "kitsu:1", "name": "Film", "imdb_id": "tt1"}},
		"a.test/subtitles/movie/kitsu:1.json": sub("a"),
		"b.test/subtitles/movie/tt1.json":     sub("b"),
	})
	addons := []Addon{
		manifestAddon("meta.test", `{"name":"Meta","types":["movie"],"resources":["meta"]}`),
		manifestAddon("a.test", `{"name":"A","resources":["subtitles"]}`),
		manifestAddon("b.test", `{"name":"B","resources":["subtitles"]}`),
	}
	q := SubsQuery{MediaType: "movie", VideoID: "kitsu:1"}
	for _, c := range []struct {
		down         string
		subs, failed int
	}{
		{"meta.test/meta/movie/kitsu:1.json", 1, 0},
		{"b.test/subtitles/movie/tt1.json", 1, 1},
		{"b.test/subtitles/movie/kitsu:1.json", 2, 0}, // answered by imdb id
	} {
		HTTPClient.Transport = limited{w, c.down}
		if subs, failed := GetSubtitles(addons, q, "eng"); len(subs) != c.subs || failed != c.failed {
			t.Errorf("%s down: %d subtitles, %d failed", c.down, len(subs), failed)
		}
	}
	n := w.count("a.test/subtitles/movie/kitsu:1.json")
	if subs, _ := GetSubtitles(addons, q, "eng"); len(subs) != 2 || w.count("a.test/subtitles/movie/kitsu:1.json") != n {
		t.Error("the whole list wasn't kept")
	}
}

func TestMergeSubtitles(t *testing.T) {
	shipped := []Subtitle{{URL: "u1", Lang: "eng", Rank: 0}}
	found := []Subtitle{{URL: "u1", Lang: "eng", Rank: 3}, {URL: "u2", Lang: "jpn", Rank: 1}, {URL: "u3", Lang: "en", Rank: 2}}
	got := MergeSubtitles(shipped, found, "jpn")
	if len(got) != 3 || got[0].URL != "u2" || got[1].URL != "u1" || got[2].URL != "u3" {
		t.Fatalf("merged = %+v", got)
	}
}

func TestLangName(t *testing.T) {
	for in, want := range map[string]string{
		"eng": "English", " EN ": "English", "English": "English", "en-GB": "English",
		"pt_BR": "Portuguese", "es-419": "Spanish", "": "unknown", "klingon": "klingon",
	} {
		if got := LangName(in); got != want {
			t.Errorf("LangName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := PreferredLangs("eng, en, English, jpn,, "); strings.Join(got, ",") != "English,Japanese" {
		t.Errorf("PreferredLangs = %v", got)
	}
	ref := LangReference()
	if len(ref) == 0 || !strings.HasPrefix(ref[0], "Arabic") || !strings.Contains(strings.Join(ref, "\n"), "English") {
		t.Errorf("reference = %v", ref[:3])
	}
}

func TestSubtitleLabel(t *testing.T) {
	cases := []struct {
		s    Subtitle
		want string
	}{
		{Subtitle{SubtitleFileName: "a.srt", MovieReleaseName: "b", ID: "c"}, "a.srt"},
		{Subtitle{MovieReleaseName: " b ", ID: "c"}, "b"},
		{Subtitle{ID: "c"}, "c"},
		{Subtitle{}, "subtitle"},
	}
	for _, c := range cases {
		if got := c.s.Label(); got != c.want {
			t.Errorf("Label = %q, want %q", got, c.want)
		}
	}
}
