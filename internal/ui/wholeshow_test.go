package ui

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// partAddon has an anime as two kitsu parts, and answers its imdb id with the
// whole show under the first part's id.
type partAddon struct{}

func (partAddon) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	id, name := "kitsu:7001", "Part One"
	var vs []any
	for s := 1; s <= 2; s++ {
		for e := 1; e <= 3; e++ {
			vs = append(vs, map[string]any{"id": fmt.Sprintf("tt7700:%d:%d", s, e), "season": s, "episode": e,
				"kitsu_id": fmt.Sprintf("700%d", s), "kitsuEpisode": e, "released": "2019-01-01T00:00:00.000Z"})
		}
	}
	if strings.HasSuffix(r.URL.Path, "/kitsu:7002.json") {
		id, name = "kitsu:7002", "Part Two"
		vs = []any{map[string]any{"id": "kitsu:7002:1", "season": 1, "episode": 1}}
	}
	json.NewEncoder(rec).Encode(map[string]any{"meta": map[string]any{"id": id, "name": name, "imdb_id": "tt7700", "videos": vs}})
	return rec.Result(), nil
}

// An anime watched on another device, opened by its second part: the whole
// show opens under the first part's id, with its ticks.
func TestWholeAnimeKeepsAccountTicks(t *testing.T) {
	r := smokeApp(t, 120, 30)
	stremio.HTTPClient.Transport = partAddon{}
	stremio.ClearCaches()
	t.Cleanup(stremio.ClearCaches)
	t.Cleanup(func() { store.ClearShow("kitsu:7001"); store.ClearShow("kitsu:7002") })
	now := time.Now().Unix()
	store.ApplyRemote([]store.Remote{{ID: "tt7700", Name: "Anime", Type: "series", Source: "show", At: now, LastWatched: now,
		VideoID: "tt7700:1:3", Season: 1, Episode: 3, Known: true, Pos: 300, Dur: 1400, Played: true, Bits: "tt7700:1:2:2:eJxjBgAABAAE"}}) // 1:1 and 1:2

	r.do(push(openMeta(stremio.Meta{ID: "kitsu:7002", Type: "series", Name: "Part Two", Source: "anime"}, noSeason)), 0)
	r.waitView("season 1")
	if v := r.view(); !strings.Contains(v, "2/3") {
		t.Errorf("no ticks:\n%s", v)
	}
}

// showAddon is partAddon naming the whole show by its imdb id, as the real one
// does.
type showAddon struct{}

func (showAddon) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/kitsu:7001.json") {
		rec := httptest.NewRecorder()
		rec.WriteString(`{"meta":{"id":"kitsu:7001","name":"Part One","imdb_id":"tt7700","videos":[{"id":"kitsu:7001:1","season":1,"episode":1}]}}`)
		return rec.Result(), nil
	}
	res, err := partAddon{}.RoundTrip(r)
	if err != nil || !strings.HasSuffix(r.URL.Path, "/tt7700.json") {
		return res, err
	}
	b, _ := io.ReadAll(res.Body)
	res.Body = io.NopCloser(strings.NewReader(strings.Replace(string(b), `"id":"kitsu:7001"`, `"id":"tt7700"`, 1)))
	return res, nil
}

// Kept here under its second part, as it came from the account, and opened by
// its first.
func TestWholeAnimeKeepsAnotherPartsTicks(t *testing.T) {
	r := smokeApp(t, 120, 30)
	stremio.HTTPClient.Transport = showAddon{}
	stremio.ClearCaches()
	t.Cleanup(stremio.ClearCaches)
	t.Cleanup(func() { store.ClearShow("kitsu:7001"); store.ClearShow("kitsu:7002") })
	now := time.Now().Unix() + 5 // after the last test cleared it
	store.ApplyRemote([]store.Remote{{ID: "kitsu:7002", Name: "Anime", Type: "series", Source: "anime", At: now, LastWatched: now,
		Bits: "kitsu:7002:2:2:eJxjBgAABAAE"}}) // its 1 and 2
	store.NoteAlias("kitsu:7002", "tt7700")

	r.do(push(openMeta(stremio.Meta{ID: "kitsu:7001", Type: "series", Name: "Part One", Source: "anime"}, noSeason)), 0)
	r.waitView("season 2")
	if v := r.view(); !strings.Contains(v, "2/3") {
		t.Errorf("no ticks:\n%s", v)
	}
}

// halfAddon is partAddon with the whole show failing.
type halfAddon struct{}

func (halfAddon) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/tt7700.json") {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusServiceUnavailable)
		return rec.Result(), nil
	}
	return partAddon{}.RoundTrip(r)
}

// Season 2 watched by its part while the whole show failed resumes as season
// 2, not at the same episode of season 1.
func TestResumePartOnceWholeLoads(t *testing.T) {
	r := halfShow(t)
	r.keys("enter")
	waitStreams(r)
	s, ok := r.a.top().(*streamScreen)
	if !ok {
		t.Fatalf("no streams:\n%s", r.view())
	}
	e := historyEntry(s.target)
	store.AddHistory(e, 100)
	store.UpdatePosition(e.VideoID, 600, 1440)
	r.do(popRoot(), 0)

	stremio.HTTPClient.Transport = partAddon{}
	stremio.ClearCaches()
	row := store.ContinueTarget().Entry
	row.Episode = 2 // the video says which it is, not the numbers
	if m := FetchTargetInfo(row)().(targetInfoMsg); m.Video.ID != "tt7700:2:1" {
		t.Errorf("home shows %+v", m.Video)
	}
	r.do(push(resumeScreen(store.ContinueTarget().Entry)), 0)
	waitStreams(r)
	if s, ok := r.a.top().(*streamScreen); !ok || s.target.VideoID != "tt7700:2:1" || s.target.Resume != 600 {
		t.Errorf("resumed something else:\n%s", r.view())
	}
	if st := store.EpisodeStates("kitsu:7002"); st[[2]int{2, 1}].Position != 600 || len(st) != 1 {
		t.Errorf("episodes = %v", st)
	}
}

// Ticked then, it is numbered as season 2 before anything goes up.
func TestPartNumberedBeforeSync(t *testing.T) {
	for key, syncs := range map[string]func(){
		"w": func() { firstSync()() },
		"W": func() { syncNow(nil, account.Current().Key, false) },
	} {
		r := halfShow(t)
		r.keys(key)
		if st := store.EpisodeStates("kitsu:7002"); !st[[2]int{1, 1}].Watched {
			t.Fatalf("%s: episodes = %v", key, st)
		}
		stremio.HTTPClient.Transport = partAddon{}
		stremio.ClearCaches()
		syncs()
		if st := store.EpisodeStates("kitsu:7002"); !st[[2]int{2, 1}].Watched || len(st) != 1 {
			t.Errorf("%s: episodes = %v", key, st)
		}
		store.ClearShow("kitsu:7002")
	}
}

// halfShow opens part two's episodes with the whole show failing.
func halfShow(t *testing.T) *run {
	r := smokeApp(t, 120, 30)
	stremio.HTTPClient.Transport = halfAddon{}
	stremio.ClearCaches()
	old := metaAddons.Swap(&ctx.addons)
	t.Cleanup(func() { metaAddons.Store(old) })
	t.Cleanup(stremio.ClearCaches)
	t.Cleanup(func() { store.ClearShow("kitsu:7001"); store.ClearShow("kitsu:7002") })
	r.do(push(openMeta(stremio.Meta{ID: "kitsu:7002", Type: "series", Name: "Part Two", Source: "anime"}, noSeason)), 0)
	r.waitView("season 1")
	r.keys("enter")
	return r
}

func waitStreams(r *run) {
	for i := 0; i < 100; i++ {
		if _, ok := r.a.top().(*streamScreen); ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
		r.drain()
	}
}

// growAddon has an anime of two kitsu entries. Until grown, the imdb show has
// only the first, as before a new season is added.
type growAddon struct{ grown *bool }

func (g growAddon) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	id, vs := "tt7800", []any{}
	for s := 1; s <= 2 && (s == 1 || *g.grown); s++ {
		for e := 1; e <= 3; e++ {
			vs = append(vs, map[string]any{"id": fmt.Sprintf("tt7800:%d:%d", s, e), "season": s, "episode": e,
				"kitsu_id": fmt.Sprintf("780%d", s), "kitsuEpisode": e, "released": "2019-01-01T00:00:00.000Z"})
		}
	}
	for _, k := range []string{"7801", "7802"} {
		if strings.HasSuffix(r.URL.Path, "/kitsu:"+k+".json") {
			id, vs = "kitsu:"+k, nil
			for e := 1; e <= 3; e++ {
				vs = append(vs, map[string]any{"id": fmt.Sprintf("kitsu:%s:%d", k, e), "season": 1, "episode": e, "released": "2019-01-01T00:00:00.000Z"})
			}
		}
	}
	json.NewEncoder(rec).Encode(map[string]any{"meta": map[string]any{"id": id, "name": id, "imdb_id": "tt7800", "videos": vs}})
	return rec.Result(), nil
}

// An anime watched by its kitsu entry keeps its ticks when its imdb show gets
// another season, and so opens as the whole show.
func TestTicksStayWhenShowGrows(t *testing.T) {
	for season, id := range map[int]string{1: "kitsu:7801", 2: "kitsu:7802"} {
		r := smokeApp(t, 120, 30)
		grown := false
		stremio.HTTPClient.Transport = growAddon{&grown}
		stremio.ClearCaches()
		show := stremio.Meta{ID: id, Type: "series", Name: "Part", Source: "anime"}
		r.do(push(openMeta(show, noSeason)), 0)
		r.waitView("season 1")
		r.keys("enter")
		r.keys("w")
		r.do(popRoot(), 0)

		grown = true
		stremio.ClearCaches()
		r.do(push(openMeta(show, noSeason)), 0)
		r.waitView("season 2")
		if st := store.EpisodeStates("tt7800"); !st[[2]int{season, 1}].Watched || len(st) != 1 {
			t.Errorf("season %d: episodes = %v\n%s", season, st, r.view())
		}
		r.do(popRoot(), 0)
		store.ClearShow(id)
		store.ClearShow("tt7800")
		stremio.ClearCaches()
	}
}

// tmdbAddon has a show under an id of its own, with imdb episodes.
type tmdbAddon struct{}

func (tmdbAddon) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rec.WriteString(`{"meta":{"id":"tmdb:7800","name":"Show","imdb_id":"tt7800","videos":[
		{"id":"tt7800:1:1","season":1,"episode":1},{"id":"tt7800:1:2","season":1,"episode":2},{"id":"tt7800:1:3","season":1,"episode":3},
		{"id":"tt7800:2:1","season":2,"episode":1},{"id":"tt7800:2:2","season":2,"episode":2}]}}`)
	return rec.Result(), nil
}

// A show watched on another device comes in under its imdb id. Opened from an
// addon with ids of its own it has its ticks, and stays one title.
func TestAddonShowKeepsAccountTicks(t *testing.T) {
	for _, id := range []string{"tmdb:7800", "tt7800"} { // such an addon can answer the imdb id too
		t.Run(id, func(t *testing.T) {
			r := smokeApp(t, 120, 30)
			stremio.HTTPClient.Transport = tmdbAddon{}
			stremio.ClearCaches()
			t.Cleanup(stremio.ClearCaches)
			t.Cleanup(func() { store.ClearShow("tmdb:7800"); store.ClearShow("tt7800") })
			now := time.Now().Unix() + 5 // after the last test cleared it
			store.ApplyRemote([]store.Remote{{ID: "tt7800", Name: "Show", Type: "series", Source: "show", At: now, LastWatched: now,
				VideoID: "tt7800:1:3", Season: 1, Episode: 3, Known: true, Pos: 300, Dur: 1400, Played: true, Bits: "tt7800:1:2:2:eJxjBgAABAAE"}}) // 1:1 and 1:2

			r.do(push(openMeta(stremio.Meta{ID: id, Type: "series", Name: "Show", Source: "show"}, noSeason)), 0)
			r.waitView("season 1")
			if v := r.view(); !strings.Contains(v, "2/3") {
				t.Errorf("no ticks:\n%s", v)
			}
			if store.ToggleWatchedByEpisode(store.HistoryEntry{ID: "tmdb:7800", Type: "series", Season: 1, Episode: 1, VideoID: "tt7800:1:1"}) {
				t.Error("ticked what was ticked")
			}
			if st := store.EpisodeStates("tt7800"); st[[2]int{1, 1}].Watched || !st[[2]int{1, 2}].Watched || store.Has("tmdb:7800") {
				t.Errorf("episodes = %v, second title %v", st, store.Has("tmdb:7800"))
			}
		})
	}
}

// oldAnimeNet is Cinemeta and the kitsu addon with one show, and an account.
type oldAnimeNet struct {
	down  bool // the kitsu addon
	items map[string]json.RawMessage
}

func (f *oldAnimeNet) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	send := func(v any) { json.NewEncoder(rec).Encode(map[string]any{"result": v}) }
	switch {
	case r.URL.Host == "kitsu.example" && f.down:
		rec.WriteHeader(503)
	case r.URL.Host == "kitsu.example":
		return showAddon{}.RoundTrip(r)
	case r.URL.Host == "cine.example":
		res, err := showAddon{}.RoundTrip(r)
		b, _ := io.ReadAll(res.Body)
		res.Body = io.NopCloser(strings.NewReader(strings.ReplaceAll(string(b), "kitsu", "x")))
		return res, err
	case strings.HasSuffix(r.URL.Path, "/datastoreMeta"):
		send([]any{})
	case strings.HasSuffix(r.URL.Path, "/datastoreGet"):
		send([]any{})
	case strings.HasSuffix(r.URL.Path, "/datastorePut"):
		var body struct{ Changes []json.RawMessage }
		json.NewDecoder(r.Body).Decode(&body)
		for _, c := range body.Changes {
			var h struct {
				ID string `json:"_id"`
			}
			json.Unmarshal(c, &h)
			f.items[h.ID] = c
		}
		send(map[string]any{"success": true})
	default:
		send(map[string]any{"_id": "u1", "email": "a@b.c"})
	}
	return rec.Result(), nil
}

// History from 0.6.9.6 has an anime under its imdb id. With the setting on
// kitsu it goes up under its kitsu entries, not under the imdb id as well.
func TestOldAnimeUploadsUnderKitsu(t *testing.T) {
	addon := func(host, prefix string) (a stremio.Addon) {
		a.TransportURL = "https://" + host + "/manifest.json"
		json.Unmarshal([]byte(`{"id":"`+host+`","types":["series"],"resources":[{"name":"meta","types":["series"],"idPrefixes":[`+prefix+`]}]}`), &a.Manifest)
		return a
	}
	addons := []stremio.Addon{addon("cine.example", `"tt"`), addon("kitsu.example", `"kitsu","tt"`)}
	saved := stremio.HTTPClient.Transport
	t.Cleanup(func() { stremio.HTTPClient.Transport = saved })
	for _, c := range []struct {
		name  string
		kitsu bool
		down  bool
		with  []stremio.Addon
		want  string
	}{
		{"kitsu", true, false, addons, "[kitsu:7001 kitsu:7002]"},
		{"imdb", false, false, addons, "[tt7700]"},
		{"kitsu addon down", true, true, addons, "[]"}, // goes up next time
		{"no kitsu addon", true, false, addons[:1], "[tt7700]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &oldAnimeNet{down: c.down, items: map[string]json.RawMessage{}}
			stremio.HTTPClient.Transport = f
			stremio.ClearCaches()
			store.ClearAllHistory()
			account.Kitsu.Store(c.kitsu)
			t.Cleanup(func() {
				account.SignOut(false)
				account.Kitsu.Store(false)
				store.ClearAllHistory()
				stremio.ClearCaches()
			})
			stremio.GetSeriesMeta(addons, stremio.Meta{ID: "tt7700", Type: "series"}) // cinemeta's, kept
			for s := 1; s <= 2; s++ {
				store.SetWatchedByEpisode(store.HistoryEntry{Name: "Anime", ID: "tt7700", Type: "series", Source: "anime",
					Season: s, Episode: 1, VideoID: fmt.Sprintf("tt7700:%d:1", s)}, true)
			}
			if err := account.SignIn(account.Session{Key: "k", Email: "a@b.c", Linked: true}); err != nil {
				t.Fatal(err)
			}
			_, err := account.Upload(store.LocalTitles(), episodesFrom(c.with))
			if (err != nil) != c.down {
				t.Errorf("upload: %v", err)
			}
			if got := fmt.Sprint(slices.Sorted(maps.Keys(f.items))); got != c.want {
				t.Errorf("went up as %s, want %s", got, c.want)
			}
		})
	}
}

// Such a show opens on the season it was left in, not the first one with
// something unwatched.
func TestAddonShowOpensOnItsSeason(t *testing.T) {
	r := smokeApp(t, 120, 30)
	stremio.HTTPClient.Transport = tmdbAddon{}
	stremio.ClearCaches()
	t.Cleanup(stremio.ClearCaches)
	t.Cleanup(func() { store.ClearShow("tmdb:7800"); store.ClearShow("tt7800") })
	now := time.Now().Unix() + 10
	store.ApplyRemote([]store.Remote{{ID: "tt7800", Name: "Show", Type: "series", Source: "show", At: now, LastWatched: now,
		VideoID: "tt7800:2:2", Season: 2, Episode: 2, Known: true, Pos: 300, Dur: 1400, Played: true}})
	r.do(push(openMeta(stremio.Meta{ID: "tmdb:7800", Type: "series", Name: "Show", Source: "show"}, noSeason)), 0)
	r.waitView("season 2")
	s, ok := r.a.top().(*seasonScreen)
	if !ok || s.seasons[s.list.Selected()] != 2 {
		t.Errorf("not on season 2:\n%s", r.view())
	}
}
