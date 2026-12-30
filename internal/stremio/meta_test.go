package stremio

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// world answers addon requests by host and path, and counts them.
type world struct {
	mu     sync.Mutex
	routes map[string]any // "host/path" -> JSON body; missing is a 404
	hits   map[string]int
}

func (w *world) RoundTrip(r *http.Request) (*http.Response, error) {
	key := r.URL.Host + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	w.mu.Lock()
	w.hits[key]++
	body, ok := w.routes[key]
	w.mu.Unlock()
	rec := httptest.NewRecorder()
	if !ok {
		rec.WriteHeader(http.StatusNotFound)
		return rec.Result(), nil
	}
	json.NewEncoder(rec).Encode(body)
	return rec.Result(), nil
}

func (w *world) count(key string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hits[key]
}

func useWorld(t *testing.T, routes map[string]any) *world {
	w := &world{routes: routes, hits: map[string]int{}}
	saved := HTTPClient.Transport
	HTTPClient.Transport = w
	clearCaches()
	t.Cleanup(func() {
		HTTPClient.Transport = saved
		clearCaches()
	})
	return w
}

// clearCaches empties every response cache, so no test sees another's
// results — including an earlier run of itself under -count.
func clearCaches() { ClearCaches() }

func manifestAddon(host string, m string) Addon {
	var man Manifest
	if err := json.Unmarshal([]byte(m), &man); err != nil {
		panic(err)
	}
	return Addon{TransportURL: "https://" + host + "/manifest.json", Manifest: man}
}

// Manifests declare resources as bare names or as objects with types and id
// prefixes; both have to route the same way.
func TestResourceRouting(t *testing.T) {
	cinemeta := manifestAddon("cinemeta.test", `{"name":"Cinemeta","resources":["catalog",{"name":"meta","types":["movie","series"],"idPrefixes":["tt"]}]}`)
	kitsu := manifestAddon("kitsu.test", `{"name":"Kitsu","resources":[{"name":"meta","types":["anime","series"],"idPrefixes":["kitsu:"]},"catalog"]}`)
	streams := manifestAddon("torrentio.test", `{"name":"Torrentio","resources":["stream"],"types":["movie","series"]}`)

	cases := []struct {
		a            Addon
		res, typ, id string
		want         bool
	}{
		{cinemeta, "meta", "movie", "tt0111161", true},
		{cinemeta, "meta", "series", "kitsu:1", false},
		{cinemeta, "meta", "anime", "tt1", false},
		{kitsu, "meta", "series", "kitsu:1", true},
		{kitsu, "meta", "movie", "kitsu:1", false},
		{streams, "stream", "series", "kitsu:1:2", true}, // bare name: no limits
		{streams, "meta", "movie", "tt1", false},
	}
	for _, c := range cases {
		if got := c.a.SupportsResource(c.res, c.typ, c.id); got != c.want {
			t.Errorf("%s %s %s %s = %v, want %v", c.a.Manifest.Name, c.res, c.typ, c.id, got, c.want)
		}
	}
	if !streams.HasStreams() || cinemeta.HasStreams() {
		t.Error("HasStreams wrong")
	}
}

func TestCatalogDiscovery(t *testing.T) {
	a := manifestAddon("cat.test", `{"name":"Cats","catalogs":[
		{"type":"movie","id":"top","name":"Top","extra":[{"name":"search"},{"name":"skip"}]},
		{"type":"series","id":"bygenre","extra":[{"name":"genre","isRequired":true,"options":["Drama","Comedy"]}]},
		{"type":"anime","id":"old","extraSupported":["search"],"extraRequired":["skip"]},
		{"type":"movie","id":"needsid","extra":[{"name":"imdb","isRequired":true}]},
		{"type":"other","id":"lib"}
	]}`)
	broken := manifestAddon("broken.test", `{"name":"Broken","catalogs":[{"type":"movie","id":"x"}]}`)
	broken.Err = http.ErrHandlerTimeout

	refs := Catalogs([]Addon{a, broken})
	var ids []string
	for _, r := range refs {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "top,bygenre,old,lib" {
		t.Fatalf("browsable catalogs = %v", ids)
	}
	if !refs[0].Search || !refs[0].Skip || refs[0].NeedsGenre {
		t.Errorf("top: %+v", refs[0])
	}
	if !refs[1].NeedsGenre || len(refs[1].Genres) != 2 || refs[1].Name != "bygenre" {
		t.Errorf("bygenre: %+v", refs[1])
	}
	if !refs[2].Search {
		t.Error("old-style extraSupported search missed")
	}

	kinds := KindsAvailable([]Addon{a})
	if kinds["movie"] != 1 || kinds["show"] != 1 || kinds["anime"] != 1 || kinds["other"] != 1 {
		t.Errorf("kinds = %v", kinds)
	}
	if got := CatalogsOfKind([]Addon{a}, "show"); len(got) != 1 || got[0].ID != "bygenre" {
		t.Errorf("shows = %v", got)
	}
	var search []string
	for _, r := range SearchCatalogs([]Addon{a, broken}) {
		search = append(search, r.ID)
	}
	if strings.Join(search, ",") != "top,old" {
		t.Errorf("search catalogs = %v", search)
	}
}

func TestCatalogURL(t *testing.T) {
	ref := CatalogRef{Base: "https://a.test", Type: "movie", ID: "top list", Skip: true}
	for _, c := range []struct {
		skip  int
		genre string
		want  string
	}{
		{0, "", "https://a.test/catalog/movie/top%20list.json"},
		{100, "", "https://a.test/catalog/movie/top%20list/skip=100.json"},
		{0, "Sci-Fi & Fantasy", "https://a.test/catalog/movie/top%20list/genre=Sci-Fi%20%26%20Fantasy.json"},
		{50, "Drama", "https://a.test/catalog/movie/top%20list/genre=Drama&skip=50.json"},
	} {
		if got := catalogURL(ref, c.skip, c.genre); got != c.want {
			t.Errorf("skip=%d genre=%q: %s", c.skip, c.genre, got)
		}
	}
	ref.Skip = false
	if got := catalogURL(ref, 100, ""); got != "https://a.test/catalog/movie/top%20list.json" {
		t.Errorf("skip sent to a catalog without skip: %s", got)
	}
}

func TestFetchCatalog(t *testing.T) {
	w := useWorld(t, map[string]any{
		"a.test/catalog/series/top.json": map[string]any{"metas": []any{
			map[string]any{"id": "tt1", "name": "One", "releaseInfo": "2019–2021"},
			map[string]any{"id": 42, "name": "Bad id"}, // wrong type: dropped
			map[string]any{"id": "tt2", "name": "Two", "type": "series", "releaseInfo": "2020"},
		}, "hasMore": true},
	})
	ref := CatalogRef{Base: "https://a.test", Type: "series", ID: "top", Skip: true}
	metas, more, err := FetchCatalog(ref, 0, "")
	if err != nil || !more || len(metas) != 2 {
		t.Fatalf("metas=%v more=%v err=%v", metas, more, err)
	}
	if metas[0].Year != "2019" || metas[0].Source != "show" || metas[0].Type != "series" || metas[0].Base != "https://a.test" {
		t.Errorf("normalised: %+v", metas[0])
	}
	FetchCatalog(ref, 0, "")
	if n := w.count("a.test/catalog/series/top.json"); n != 1 {
		t.Errorf("second fetch hit the network: %d", n)
	}
	if _, _, err := FetchCatalog(CatalogRef{Base: "https://a.test", Type: "movie", ID: "none"}, 0, ""); err == nil {
		t.Error("404 catalog gave no error")
	}
}

func TestSearchMergesAndCaches(t *testing.T) {
	a := manifestAddon("a.test", `{"name":"A","catalogs":[{"type":"movie","id":"m","extra":[{"name":"search"}]}]}`)
	b := manifestAddon("b.test", `{"name":"B","catalogs":[{"type":"movie","id":"m","extra":[{"name":"search"}]},{"type":"series","id":"s","extra":[{"name":"search"}]}]}`)
	w := useWorld(t, map[string]any{
		"a.test/catalog/movie/m/search=the%20thing.json": map[string]any{"metas": []any{
			map[string]any{"id": "tt1", "name": "The Thing (A)"},
		}},
		"b.test/catalog/movie/m/search=the%20thing.json": map[string]any{"metas": []any{
			map[string]any{"id": "tt1", "name": "The Thing (B)"}, // same title: A wins
			map[string]any{"id": "tt2", "name": "The Thing 2"},
		}},
		// series search 404s: the rest still merge
	})
	got, _ := Search([]Addon{a, b}, "  the thing ")
	if len(got) != 2 || got[0].Name != "The Thing (A)" || got[1].ID != "tt2" {
		t.Fatalf("merged = %+v", got)
	}
	Search([]Addon{a, b}, "THE THING")
	if n := w.count("a.test/catalog/movie/m/search=the%20thing.json"); n != 1 {
		t.Errorf("cached search asked again (%d)", n)
	}
	if got, _ := Search([]Addon{a, b}, "   "); got != nil {
		t.Error("blank query searched")
	}
}

func TestSearchByImdbID(t *testing.T) {
	cm := manifestAddon("cinemeta.test", `{"name":"Cinemeta","resources":[{"name":"meta","types":["movie","series"],"idPrefixes":["tt"]}]}`)
	useWorld(t, map[string]any{
		"cinemeta.test/meta/movie/tt0111161.json": map[string]any{"meta": map[string]any{"id": "tt0111161", "name": "The Shawshank Redemption", "releaseInfo": "1994"}},
	})
	for _, q := range []string{"tt0111161", "https://www.imdb.com/title/tt0111161/"} {
		got, _ := Search([]Addon{cm}, q)
		if len(got) != 1 || got[0].Type != "movie" || got[0].Name != "The Shawshank Redemption" || got[0].Source != "movie" {
			t.Errorf("%s: %+v", q, got)
		}
	}
}

// Cinemeta leaves rating and runtime empty on new releases; a later addon
// that has them fills only those gaps.
func TestMetaDetailFillsGaps(t *testing.T) {
	cm := manifestAddon("cinemeta.test", `{"name":"Cinemeta","resources":[{"name":"meta","types":["movie"],"idPrefixes":["tt"]}]}`)
	mf := manifestAddon("mf.test", `{"name":"MediaFusion","resources":[{"name":"meta","types":["movie"],"idPrefixes":["mf:"]}]}`)
	w := useWorld(t, map[string]any{
		"cinemeta.test/meta/movie/tt9.json": map[string]any{"meta": map[string]any{"id": "tt9", "name": "New Film", "description": "From cinemeta"}},
		"mf.test/meta/movie/tt9.json":       map[string]any{"meta": map[string]any{"id": "tt9", "name": "Other Name", "imdbRating": 7.4, "runtime": "101 min"}},
	})
	d, ok := GetMetaDetail([]Addon{cm, mf}, "movie", "tt9", "")
	if !ok || d.Name != "New Film" || d.Description != "From cinemeta" || d.ImdbRating != "7.4" || d.Runtime != "101 min" {
		t.Fatalf("detail = %+v", d)
	}

	// Complete on the first answer: nobody else is asked.
	w.routes["cinemeta.test/meta/movie/tt10.json"] = map[string]any{"meta": map[string]any{"id": "tt10", "name": "Old Film", "imdbRating": "8", "runtime": "90 min"}}
	GetMetaDetail([]Addon{cm, mf}, "movie", "tt10", "")
	if w.count("mf.test/meta/movie/tt10.json") != 0 {
		t.Error("asked a second addon for a complete meta")
	}

	// Nobody has it: cached as missing, so it isn't asked again.
	if _, ok := GetMetaDetail([]Addon{cm}, "movie", "tt404", ""); ok {
		t.Fatal("found a title nobody has")
	}
	GetMetaDetail([]Addon{cm}, "movie", "tt404", "")
	if n := w.count("cinemeta.test/meta/movie/tt404.json"); n != 1 {
		t.Errorf("missing title asked %d times", n)
	}
}

// The addon a title came from is asked first, even one that doesn't declare
// meta for that id.
func TestMetaHintFirst(t *testing.T) {
	cm := manifestAddon("cinemeta.test", `{"name":"Cinemeta","resources":[{"name":"meta","types":["series"],"idPrefixes":["tt"]}]}`)
	got := metaBases([]Addon{cm}, "series", "tt1", "https://lib.test")
	if len(got) != 2 || got[0] != "https://lib.test" || got[1] != "https://cinemeta.test" {
		t.Fatalf("bases = %v", got)
	}
	if got := metaBases([]Addon{cm}, "series", "tt1", "https://cinemeta.test"); len(got) != 1 {
		t.Fatalf("hint listed twice: %v", got)
	}
}

func TestSeriesMeta(t *testing.T) {
	cm := manifestAddon("cinemeta.test", `{"name":"Cinemeta","resources":[{"name":"meta","types":["series"],"idPrefixes":["tt"]}]}`)
	w := useWorld(t, map[string]any{
		"cinemeta.test/meta/series/tt5.json": map[string]any{"meta": map[string]any{"id": "tt5", "name": "Show", "videos": []any{
			map[string]any{"id": "tt5:1:2", "season": 1, "episode": 2, "name": "Second"},
			map[string]any{"id": "tt5:1:1", "season": 1, "episode": 1, "title": "First", "description": "desc"},
			map[string]any{"id": "tt5:0:1", "season": 0, "episode": 1, "title": "Special"},
		}}},
	})
	sm := GetSeriesMeta([]Addon{cm}, Meta{ID: "tt5"})
	if len(sm.Videos) != 3 || sm.Videos[0].Title != "Second" || sm.Videos[1].Overview != "desc" {
		t.Fatalf("videos = %+v", sm.Videos)
	}
	GetSeriesMeta([]Addon{cm}, Meta{ID: "tt5"})
	if w.count("cinemeta.test/meta/series/tt5.json") != 1 {
		t.Error("series meta not cached")
	}

	eps := GetSeasonEpisodes(Meta{ID: "tt5"}, 1, sm, "")
	if len(eps) != 2 || eps[0].Episode != 1 || eps[1].Episode != 2 {
		t.Fatalf("season 1 = %+v", eps)
	}
	if sp := GetSeasonEpisodes(Meta{ID: "tt5"}, 0, sm, ""); len(sp) != 1 || sp[0].Title != "Special" {
		t.Fatalf("specials = %+v", sp)
	}

	// Empty answers aren't cached: the next look asks again.
	GetSeriesMeta([]Addon{cm}, Meta{ID: "tt6"})
	GetSeriesMeta([]Addon{cm}, Meta{ID: "tt6"})
	if n := w.count("cinemeta.test/meta/series/tt6.json"); n != 2 {
		t.Errorf("missing series asked %d times, want 2", n)
	}
}

// OMDb fills missing episode titles, but an episode it lists that the addon
// doesn't have has no id to play and mustn't appear.
func TestSeasonEpisodesOMDb(t *testing.T) {
	w := useWorld(t, map[string]any{
		"www.omdbapi.com/?i=tt5&Season=1&apikey=k": map[string]any{"Episodes": []any{
			map[string]any{"Episode": "1", "Title": "Pilot", "Released": "2020-01-01"},
			map[string]any{"Episode": "2", "Title": "N/A", "Released": "N/A"},
			map[string]any{"Episode": "3", "Title": "Not On The Addon"},
		}},
	})
	sm := SeriesMeta{Videos: []Video{
		{ID: "tt5:1:1", Season: 1, Episode: 1},
		{ID: "tt5:1:2", Season: 1, Episode: 2, Title: "Kept"},
	}}
	eps := GetSeasonEpisodes(Meta{ID: "tt5", Source: "show"}, 1, sm, "k")
	if len(eps) != 2 {
		t.Fatalf("episodes = %+v", eps)
	}
	if eps[0].Title != "Pilot" || eps[0].Released != "2020-01-01" || eps[1].Title != "Kept" {
		t.Fatalf("enriched = %+v", eps)
	}

	// Opening the season again doesn't ask OMDb again.
	GetSeasonEpisodes(Meta{ID: "tt5", Source: "show"}, 1, sm, "k")
	if n := w.count("www.omdbapi.com/?i=tt5&Season=1&apikey=k"); n != 1 {
		t.Errorf("asked OMDb %d times", n)
	}
}

// A hanging OMDb doesn't hold up the list: the addon's episodes show without
// its titles.
func TestSeasonEpisodesSlowOMDb(t *testing.T) {
	saved, savedT := HTTPClient.Transport, omdbTimeout
	HTTPClient.Transport = hang{}
	omdbTimeout = 50 * time.Millisecond
	t.Cleanup(func() { HTTPClient.Transport, omdbTimeout = saved, savedT; clearCaches() })

	sm := SeriesMeta{Videos: []Video{{ID: "tt8:1:1", Season: 1, Episode: 1, Title: "Kept"}}}
	start := time.Now()
	eps := GetSeasonEpisodes(Meta{ID: "tt8", Source: "show"}, 1, sm, "k")
	if len(eps) != 1 || eps[0].Title != "Kept" || time.Since(start) > time.Second {
		t.Fatalf("%v after %v", eps, time.Since(start))
	}
}

type hang struct{}

func (hang) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// A kitsu cour is regrouped into the full show when the addon knows its imdb
// id and the cour is one of the numbered seasons.
func TestKitsuRegroup(t *testing.T) {
	k := manifestAddon("kitsu.test", `{"name":"Kitsu","resources":[{"name":"meta","types":["series","anime"],"idPrefixes":["kitsu:","tt"]}]}`)
	useWorld(t, map[string]any{
		"kitsu.test/meta/series/kitsu:200.json": map[string]any{"meta": map[string]any{"id": "kitsu:200", "imdb_id": "tt77", "videos": []any{
			map[string]any{"id": "kitsu:200:1", "season": 1, "episode": 1},
		}}},
		"kitsu.test/meta/series/tt77.json": map[string]any{"meta": map[string]any{"id": "tt77", "videos": []any{
			map[string]any{"id": "tt77:1:1", "season": 1, "episode": 1, "kitsu_id": "100", "kitsuEpisode": 1},
			map[string]any{"id": "tt77:2:1", "season": 2, "episode": 1, "kitsu_id": "200", "kitsuEpisode": 1},
			map[string]any{"id": "tt77:0:1", "season": 0, "episode": 1, "kitsu_id": "300", "kitsuEpisode": 1},
		}}},
		"kitsu.test/meta/series/kitsu:300.json": map[string]any{"meta": map[string]any{"id": "kitsu:300", "imdb_id": "tt77", "videos": []any{
			map[string]any{"id": "kitsu:300:1", "season": 1, "episode": 1},
		}}},
	})
	sm := GetSeriesMeta([]Addon{k}, Meta{ID: "kitsu:200"})
	if len(sm.Videos) != 3 {
		t.Fatalf("cour not regrouped: %+v", sm.Videos)
	}
	if v := sm.Videos[1]; v.StreamID() != "kitsu:200:1" {
		t.Errorf("stream id = %s, want the kitsu one", v.StreamID())
	}
	// An OVA filed under season 0 keeps its own episodes.
	if sm := GetSeriesMeta([]Addon{k}, Meta{ID: "kitsu:300"}); len(sm.Videos) != 1 {
		t.Fatalf("special regrouped into the show: %+v", sm.Videos)
	}
}

// The whole show's episodes can come with no ids: the part keeps its own.
func TestWholeShowWithoutIDs(t *testing.T) {
	useWorld(t, map[string]any{
		"kitsu.test/meta/series/kitsu:210.json": map[string]any{"meta": map[string]any{"id": "kitsu:210", "imdb_id": "tt78", "videos": []any{
			map[string]any{"id": "kitsu:210:1", "season": 1, "episode": 1},
		}}},
		"kitsu.test/meta/series/tt78.json": map[string]any{"meta": map[string]any{"id": "tt78", "videos": []any{
			map[string]any{"season": 1, "episode": 1, "kitsu_id": "210", "kitsuEpisode": 1},
			map[string]any{"season": 2, "episode": 1, "kitsu_id": "211", "kitsuEpisode": 1},
		}}},
	})
	k := manifestAddon("kitsu.test", `{"name":"Kitsu","resources":[{"name":"meta","types":["series"],"idPrefixes":["kitsu:","tt"]}]}`)
	if sm := GetSeriesMeta([]Addon{k}, Meta{ID: "kitsu:210"}); len(sm.Videos) != 1 || sm.Videos[0].ID != "kitsu:210:1" || sm.Videos[0].Part {
		t.Errorf("episodes = %+v", sm.Videos)
	}
}

func TestFlexString(t *testing.T) {
	var d MetaDetail
	if err := json.Unmarshal([]byte(`{"runtime":120,"imdbRating":"7.1"}`), &d); err != nil || d.Runtime != "120" || d.ImdbRating != "7.1" {
		t.Fatalf("%+v %v", d, err)
	}
	if err := json.Unmarshal([]byte(`{"runtime":null,"imdbRating":[1,2]}`), &d); err != nil || d.Runtime != "" || d.ImdbRating != "" {
		t.Fatalf("%+v %v", d, err)
	}
}

// Few addons send hasMore, so without it a catalog that takes skip has more
// until a page adds nothing.
func TestCatalogWithoutHasMore(t *testing.T) {
	one := []any{map[string]any{"id": "tt1", "name": "One"}}
	useWorld(t, map[string]any{
		"a.test/catalog/movie/top.json":  map[string]any{"metas": one},
		"a.test/catalog/movie/last.json": map[string]any{"metas": one, "hasMore": false},
	})
	for _, c := range []struct {
		id         string
		skip, want bool
	}{{"top", true, true}, {"last", true, false}} {
		ref := CatalogRef{Base: "https://a.test", Type: "movie", ID: c.id, Skip: c.skip}
		if _, more, err := FetchCatalog(ref, 0, ""); err != nil || more != c.want {
			t.Errorf("%s skip=%v: more=%v err=%v", c.id, c.skip, more, err)
		}
	}
	ClearCaches()
	if _, more, _ := FetchCatalog(CatalogRef{Base: "https://a.test", Type: "movie", ID: "top"}, 0, ""); more {
		t.Error("more pages from a catalog without skip")
	}
}

// An addon claims an id only by naming its prefix, for the resource or, for a
// bare resource name, in the manifest itself.
func TestClaims(t *testing.T) {
	bare := manifestAddon("a", `{"types":["series"],"idPrefixes":["aio:"],"resources":["meta"]}`)
	obj := manifestAddon("b", `{"types":["movie"],"resources":[{"name":"meta","types":["movie"],"idPrefixes":["x:"]}]}`)
	any := manifestAddon("c", `{"types":["movie","series"],"resources":["meta"]}`)
	for _, c := range []struct {
		a       Addon
		typ, id string
		want    bool
	}{
		{bare, "series", "aio:1", true},
		{bare, "movie", "aio:1", false},
		{bare, "series", "tt1", false},
		{obj, "movie", "x:9", true},
		{obj, "series", "x:9", false},
		{any, "movie", "aio:1", false},
	} {
		if got := c.a.Claims("meta", c.typ, c.id); got != c.want {
			t.Errorf("%s claims %s %s = %v", c.a.TransportURL, c.typ, c.id, got)
		}
	}
	if b, _ := Claimant([]Addon{any, bare}, "series", "aio:1"); b != "https://a" {
		t.Errorf("Claimant = %q", b)
	}
	// A library file list is kept as "other" whatever the addon calls it.
	if b, kind := Claimant([]Addon{any, obj, bare}, "other", "aio:1"); b != "https://a" || kind != "series" {
		t.Errorf("Claimant other = %q %q", b, kind)
	}
}

// An addon can call a type anything.
func TestOddTypesAreEscaped(t *testing.T) {
	w := useWorld(t, map[string]any{})
	FetchCatalog(CatalogRef{Base: "https://a.test", Type: "100% #1?", ID: "top"}, 0, "")
	if u := "https://a.test/catalog/100%25%20%231%3F/top.json"; catalogURL(CatalogRef{Base: "https://a.test", Type: "100% #1?", ID: "top"}, 0, "") != u || len(w.hits) != 1 {
		t.Errorf("asked %v", w.hits)
	}
}

// Links as copied from imdb's site and phone app open the title too.
func TestImdbLinks(t *testing.T) {
	for _, q := range []string{
		"tt0111161", "imdb.com/title/tt0111161", "https://imdb.com/title/tt0111161/",
		"https://www.imdb.com/title/tt0111161/?ref_=nv_sr_srsg_0", "https://m.imdb.com/title/tt0111161/", "https://www.imdb.com/es/title/tt0111161/",
		"https://www.imdb.com/title/tt0111161/episodes/?season=2",
	} {
		if m := imdbIDRe.FindStringSubmatch(q); m == nil || m[1]+m[2] != "tt0111161" {
			t.Errorf("%q: %v", q, m)
		}
	}
	for _, q := range []string{"tt0111161x", "tt12", "the tt0111161"} {
		if imdbIDRe.MatchString(q) {
			t.Errorf("%q matched", q)
		}
	}
}

// Details without an id of their own still show the second time.
func TestDetailWithoutID(t *testing.T) {
	useWorld(t, map[string]any{"a.test/meta/movie/tt5.json": map[string]any{"meta": map[string]any{"name": "Film", "imdbRating": "7", "runtime": "90 min"}}})
	addons := []Addon{manifestAddon("a.test", `{"id":"a","name":"A","types":["movie"],"resources":["meta"]}`)}
	for i := range 2 {
		if d, ok := GetMetaDetail(addons, "movie", "tt5", ""); !ok || d.Name != "Film" {
			t.Fatalf("look %d: %v %q", i+1, ok, d.Name)
		}
	}
}

// When the whole show can't be fetched just now, its one part isn't kept as
// the answer.
func TestPartOfAnimeNotCached(t *testing.T) {
	part := []any{map[string]any{"id": "tt9:2:1", "season": 1, "episode": 1}}
	whole := []any{
		map[string]any{"id": "tt9:1:1", "season": 1, "episode": 1, "kitsu_id": "8"},
		map[string]any{"id": "tt9:2:1", "season": 2, "episode": 1, "kitsu_id": "9"},
	}
	w := useWorld(t, map[string]any{"k.test/meta/series/kitsu:9.json": map[string]any{"meta": map[string]any{"id": "kitsu:9", "imdb_id": "tt9", "name": "Part", "videos": part}}})
	addons := []Addon{manifestAddon("k.test", `{"id":"k","name":"K","types":["series"],"resources":["meta"]}`)}
	down := true
	HTTPClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if down && strings.Contains(r.URL.Path, "tt9") {
			return nil, errors.New("connection reset")
		}
		return w.RoundTrip(r)
	})
	m := Meta{ID: "kitsu:9", Type: "series"}
	if n := len(GetSeriesMeta(addons, m).Videos); n != 1 {
		t.Fatalf("%d episodes with the show down", n)
	}
	down = false
	ForgetDownAddons()
	w.mu.Lock()
	w.routes["k.test/meta/series/tt9.json"] = map[string]any{"meta": map[string]any{"id": "tt9", "name": "Whole", "videos": whole}}
	w.mu.Unlock()
	if n := len(GetSeriesMeta(addons, m).Videos); n != 2 {
		t.Errorf("%d episodes once it's back", n)
	}
}

// A search one addon missed isn't kept: searching again asks it again.
func TestSearchAsksAFailedAddonAgain(t *testing.T) {
	mk := func(host string) Addon {
		return manifestAddon(host, `{"types":["movie"],"resources":["catalog"],"catalogs":[{"type":"movie","id":"top","extra":[{"name":"search"}]}]}`)
	}
	found := func(id string) any {
		return map[string]any{"metas": []any{map[string]any{"id": id, "name": id}}}
	}
	w := useWorld(t, map[string]any{"b.test/catalog/movie/top/search=x.json": found("tt2")})
	addons := []Addon{mk("a.test"), mk("b.test")}

	down := &downHost{host: "a.test", next: w}
	HTTPClient.Transport = down
	if m, err := Search(addons, "x"); err != nil || len(m) != 1 {
		t.Fatalf("%+v %v", m, err)
	}
	HTTPClient.Transport = w
	w.routes["a.test/catalog/movie/top/search=x.json"] = found("tt1")
	if m, _ := Search(addons, "x"); len(m) != 2 {
		t.Fatalf("still without the addon that failed: %+v", m)
	}

	// One that answers it has no such page is not asked each time.
	delete(w.routes, "a.test/catalog/movie/top/search=x.json")
	ClearCaches()
	Search(addons, "x")
	n := w.count("b.test/catalog/movie/top/search=x.json")
	Search(addons, "x")
	if got := w.count("b.test/catalog/movie/top/search=x.json"); got != n {
		t.Errorf("asked again, %d times", got-n)
	}
}

// downHost fails every request to host.
type downHost struct {
	host string
	next http.RoundTripper
}

func (d *downHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == d.host {
		return nil, errors.New("connection refused")
	}
	return d.next.RoundTrip(r)
}

// OMDb gives a day without a time, often the day before in UTC. It doesn't
// make an episode still to come count as out.
func TestOMDbDateKeepsEpisodeUnaired(t *testing.T) {
	soon := time.Now().Add(3 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	yesterday := time.Now().Add(-24 * time.Hour).UTC().Format("2006-01-02")
	useWorld(t, map[string]any{
		"www.omdbapi.com/?i=tt5&Season=1&apikey=k": map[string]any{"Episodes": []any{
			map[string]any{"Episode": "1", "Title": "Finale", "Released": yesterday},
		}},
	})
	sm := SeriesMeta{Videos: []Video{{ID: "tt5:1:1", Season: 1, Episode: 1, Released: soon}}}
	eps := GetSeasonEpisodes(Meta{ID: "tt5", Source: "show"}, 1, sm, "k")
	if len(eps) != 1 || VideoAired(eps[0]) || eps[0].Title != "Finale" {
		t.Fatalf("%+v", eps)
	}
}

type netDown struct{ down *bool }

func (n netDown) RoundTrip(r *http.Request) (*http.Response, error) {
	if *n.down {
		return nil, errors.New("network is unreachable")
	}
	rec := httptest.NewRecorder()
	if strings.Contains(r.URL.Path, "tt1234567") {
		rec.WriteString(`{"meta":{"id":"tt1234567","name":"Dark","releaseInfo":"2017-2020"}}`)
	} else {
		rec.WriteHeader(http.StatusNotFound)
	}
	return rec.Result(), nil
}

// An id searched for while offline isn't one nobody has: it says why, and is
// asked again once the network is back.
func TestIDSearchedOffline(t *testing.T) {
	saved, down := HTTPClient.Transport, true
	HTTPClient.Transport = netDown{&down}
	t.Cleanup(func() { HTTPClient.Transport = saved; ClearCaches() })
	ClearCaches()
	addons := []Addon{manifestAddon("up.test", `{"id":"u","resources":["meta"],"types":["series"]}`)}

	if m, err := Search(addons, "tt1234567"); len(m) != 0 || err == nil {
		t.Errorf("offline: %v, %v; want an error", m, err)
	}
	down = false
	if m, err := Search(addons, "tt1234567"); len(m) != 1 || err != nil {
		t.Fatalf("back online: %v, %v", m, err)
	}
	if m, err := Search(addons, "tt7654321"); len(m) != 0 || err != nil {
		t.Errorf("one nobody has: %v, %v", m, err)
	}
	if _, kept := CacheMetaDetail.Get("series:tt7654321"); !kept {
		t.Error("one nobody has would be asked for each time")
	}
}

// Found by id, a title has the year it has when found by name.
func TestIDSearchYear(t *testing.T) {
	saved, down := HTTPClient.Transport, false
	HTTPClient.Transport = netDown{&down}
	t.Cleanup(func() { HTTPClient.Transport = saved; ClearCaches() })
	ClearCaches()
	addons := []Addon{manifestAddon("up.test", `{"id":"u","resources":["meta"],"types":["series"]}`)}
	if m, _ := Search(addons, "tt1234567"); len(m) != 1 || m[0].Year != "2017" || m[0].Source != "show" {
		t.Errorf("found %+v", m)
	}
}

// With only one part of an anime loaded, its episodes say so. With the whole
// show loaded, they are found there by their kitsu id.
func TestKitsuPartOnly(t *testing.T) {
	k := manifestAddon("kitsu.test", `{"name":"Kitsu","resources":[{"name":"meta","types":["series","anime"],"idPrefixes":["kitsu:","tt"]}]}`)
	part := map[string]any{"meta": map[string]any{"id": "kitsu:200", "imdb_id": "tt77", "videos": []any{
		map[string]any{"id": "kitsu:200:1", "season": 1, "episode": 1},
	}}}
	for _, whole := range []map[string]any{
		{"kitsu.test/meta/series/kitsu:200.json": part},
		{"kitsu.test/meta/series/kitsu:200.json": part, "kitsu.test/meta/series/tt77.json": map[string]any{"meta": map[string]any{"id": "tt77", "videos": []any{}}}},
	} {
		useWorld(t, whole)
		if sm := GetSeriesMeta([]Addon{k}, Meta{ID: "kitsu:200"}); len(sm.Videos) != 1 || !sm.Videos[0].Part {
			t.Errorf("not a part: %+v", sm.Videos)
		}
	}
	useWorld(t, map[string]any{"kitsu.test/meta/series/kitsu:200.json": part,
		"kitsu.test/meta/series/tt77.json": map[string]any{"meta": map[string]any{"id": "tt77", "videos": []any{
			map[string]any{"id": "tt77:1:1", "season": 1, "episode": 1, "kitsu_id": "100", "kitsuEpisode": 1},
			map[string]any{"id": "tt77:2:1", "season": 2, "episode": 1, "kitsu_id": "200", "kitsuEpisode": 1},
		}}}})
	sm := GetSeriesMeta([]Addon{k}, Meta{ID: "kitsu:200"})
	if v, ok := sm.Kitsu("kitsu:200:1"); !ok || v.Season != 2 || v.Part {
		t.Errorf("found %+v %v", v, ok)
	}
	if _, ok := sm.Kitsu("kitsu:200:9"); ok {
		t.Error("found an episode that isn't there")
	}
}

// An anime entry opened by another site's id gets its whole show too.
func TestWholeShowByMalID(t *testing.T) {
	a := manifestAddon("kitsu.test", `{"name":"Kitsu","resources":[{"name":"meta","types":["series"],"idPrefixes":["kitsu:","mal:","tt"]}]}`)
	useWorld(t, map[string]any{
		"kitsu.test/meta/series/mal:9.json": map[string]any{"meta": map[string]any{"id": "kitsu:201", "imdb_id": "tt79", "videos": []any{
			map[string]any{"id": "kitsu:201:1", "season": 1, "episode": 1},
		}}},
		"kitsu.test/meta/series/tt79.json": map[string]any{"meta": map[string]any{"id": "tt79", "videos": []any{
			map[string]any{"id": "tt79:1:1", "season": 1, "episode": 1, "kitsu_id": "200", "kitsuEpisode": 1},
			map[string]any{"id": "tt79:2:1", "season": 2, "episode": 1, "kitsu_id": "201", "kitsuEpisode": 1},
		}}}})
	if sm := GetSeriesMeta([]Addon{a}, Meta{ID: "mal:9"}); sm.ID != "tt79" || len(sm.Videos) != 2 {
		t.Errorf("got %s with %d episodes", sm.ID, len(sm.Videos))
	}
}
