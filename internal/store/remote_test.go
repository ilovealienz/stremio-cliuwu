package store

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"stremio-cliuwu/internal/stremio"
)

func freshHist(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
	old := hist
	hist = &historyStore{}
	t.Cleanup(func() { hist = old })
}

func TestApplyRemote(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()

	n := ApplyRemote([]Remote{
		{ID: "tt1", Name: "Film", Type: "movie", At: now + 10, LastWatched: now - 100,
			VideoID: "tt1", Pos: 600, Dur: 6000, Played: true},
		{ID: "tt2", Name: "Show", Type: "series", At: now + 10, LastWatched: now - 50,
			VideoID: "tt2:1:3", Season: 1, Episode: 3, Known: true, Pos: 30, Dur: 1440, Played: true, Bits: "x"},
		{ID: "tt3", Name: "Other", Type: "other", At: now + 10},
		{ID: "tt4", Name: "Liked", Type: "movie", At: now + 10},
	})
	if n != 2 {
		t.Fatalf("changed %d titles, want 2", n)
	}
	if p, d, w := GetPosition("tt1"); p != 600 || d != 6000 || w {
		t.Fatalf("film = %v %v %v", p, d, w)
	}
	if p, _, _ := GetPositionByEpisode("tt2", 1, 3); p != 30 {
		t.Fatalf("episode pos = %v", p)
	}
	if _, ok := hist.data.Shows["tt4"]; ok {
		t.Error("a Library-only title went into history")
	}
	if b := RemoteBits("tt2"); len(b) != 1 || b[0] != "x" {
		t.Fatal("bits not kept")
	}
	if r := hist.data.Recent; len(r) != 2 || r[0].ShowID != "tt2" || r[1].At != now-100 {
		t.Fatalf("recent = %+v", r)
	}

	// Older than what is here now: left alone.
	if ApplyRemote([]Remote{{ID: "tt1", Type: "movie", At: now + 5, Pos: 1, Dur: 6000, Watched: true}}) != 0 {
		t.Fatal("older account copy applied")
	}
	// Newer: the film is now watched.
	ApplyRemote([]Remote{{ID: "tt1", Type: "movie", At: now + 20, Dur: 6000, Watched: true}})
	if _, _, w := GetPosition("tt1"); !w {
		t.Fatal("newer watched film not applied")
	}
	// A series item not marked watched leaves the episode's tick alone.
	SetWatchedByEpisode(HistoryEntry{ID: "tt2", Type: "series", Season: 1, Episode: 3}, true)
	ApplyRemote([]Remote{{ID: "tt2", Type: "series", At: now + 1000, VideoID: "tt2:1:3",
		Season: 1, Episode: 3, Known: true, Pos: 40, Dur: 1440}})
	if p, _, w := GetPositionByEpisode("tt2", 1, 3); p != 40 || !w {
		t.Fatalf("episode = %v %v", p, w)
	}
}

func TestApplyRemoteRespectsDeletes(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	film := func(at int64) Remote {
		return Remote{ID: "tt1", Type: "movie", At: at, LastWatched: at, VideoID: "tt1", Pos: 5, Dur: 100, Played: true}
	}

	ApplyRemote([]Remote{film(now - 10)})
	ClearShow("tt1")
	if ApplyRemote([]Remote{film(now)}) != 0 {
		t.Fatal("title deleted here came back")
	}
	if ApplyRemote([]Remote{film(now + 1)}) != 1 {
		t.Fatal("a later account change should come back")
	}

	ep := Remote{ID: "tt2", Type: "series", At: now - 5, LastWatched: now - 5, VideoID: "tt2:1:1",
		Season: 1, Episode: 1, Known: true, Pos: 5, Dur: 100, Played: true}
	ApplyRemote([]Remote{ep})
	ClearHistoryEntry(HistoryEntry{ID: "tt2", Season: 1, Episode: 1})
	ep.At = now
	ApplyRemote([]Remote{ep})
	if _, ok := EpisodeStates("tt2")[[2]int{1, 1}]; ok {
		t.Fatal("episode deleted here came back")
	}

	ClearAllHistory()
	ep.At, ep.ID = now, "tt9"
	if ApplyRemote([]Remote{ep}) != 0 {
		t.Fatal("title from before clear-all came back")
	}
}

func TestInsertRecent(t *testing.T) {
	freshHist(t)
	hist.mu.Lock()
	defer hist.mu.Unlock()
	hist.load()
	row := func(id string, at int64) recentEntry { return recentEntry{ShowID: id, At: at} }
	for _, r := range []recentEntry{row("a", 30), row("b", 10), row("c", 20), row("a", 5), row("b", 40)} {
		hist.insertRecent(r)
	}
	var got []string
	for _, r := range hist.data.Recent {
		got = append(got, r.ShowID)
	}
	if want := "b a c"; join(got) != want {
		t.Fatalf("order = %q, want %q", join(got), want)
	}
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out
}

func TestApplyRemoteBits(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	ApplyRemote([]Remote{{ID: "tt2", Type: "series", At: now - 10, Bits: "x"}})
	SetWatchedByEpisode(HistoryEntry{ID: "tt2", Type: "series", Season: 1, Episode: 1}, true) // changed here since
	SetWatchedByEpisode(HistoryEntry{ID: "tt2", Type: "series", Season: 1, Episode: 5}, true)
	ClearHistoryEntry(HistoryEntry{ID: "tt2", Season: 1, Episode: 5}) // deleted here since

	ApplyRemoteBits("tt2", "x", map[[2]int]bool{{1, 1}: false, {1, 2}: true, {1, 3}: false, {1, 5}: true})
	st := EpisodeStates("tt2")
	if !st[[2]int{1, 1}].Watched || !st[[2]int{1, 2}].Watched {
		t.Fatalf("states = %v", st)
	}
	if _, ok := st[[2]int{1, 3}]; ok {
		t.Fatal("unwatched episode with no state got one")
	}
	if _, ok := st[[2]int{1, 5}]; ok {
		t.Fatal("episode deleted here came back")
	}
	if RemoteBits("tt2") != nil {
		t.Fatal("bits not cleared once read")
	}
}

func TestSyncFavs(t *testing.T) {
	freshHist(t)
	ToggleFav(Favourite{ID: "tt1", Name: "Show"})
	ToggleFav(Favourite{ID: "tt1", Name: "Show", Season: 2})
	ToggleFav(Favourite{ID: "tt3", Name: "Other", Season: 1})
	if n, _ := SyncFavs([]Favourite{{ID: "tt1"}, {ID: "tt2", Season: 3}, {ID: "tt3"}}, nil); n != 2 {
		t.Fatalf("added %d, want 2", n)
	}
	if n, _ := SyncFavs(nil, []string{"tt1", "tt2", "tt3"}); n != 3 {
		t.Fatalf("dropped %d, want 3", n)
	}
	fl := LoadFavs().Items
	if len(fl) != 2 || fl[0].Season != 2 || fl[1].Season != 1 {
		t.Fatalf("favs = %+v, want only the seasons", fl)
	}
}

func TestLocalTitles(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{Name: "Film", ID: "tt1", Type: "movie", VideoID: "tt1"}, 300)
	UpdatePosition("tt1", 600, 6000)
	SetWatchedByEpisode(HistoryEntry{ID: "tt2", Name: "Show", Type: "series", Season: 1, Episode: 1}, true)
	AddHistory(HistoryEntry{Name: "Show", ID: "tt2", Type: "series", Season: 1, Episode: 2, VideoID: "tt2:1:2"}, 300)
	UpdatePosition("tt2:1:2", 100, 1400)
	AddHistory(HistoryEntry{Name: "Clip", ID: "x1", Type: "other", VideoID: "x1"}, 300)
	SetWatchedByEpisode(HistoryEntry{ID: "tt4", Name: "Seen", Type: "movie", VideoID: "tt4"}, true)
	ToggleFav(Favourite{ID: "tt3", Name: "Liked", Type: "series"})
	ToggleFav(Favourite{ID: "tt2", Name: "Show", Type: "series"})

	got := map[string]Local{}
	for _, l := range LocalTitles() {
		got[l.ID] = l
	}
	if len(got) != 4 {
		t.Fatalf("titles = %+v", got)
	}
	if f := got["tt1"]; f.Pos != 600 || f.Dur != 6000 || f.MovieWatched || f.Done || f.Fav {
		t.Errorf("film = %+v", f)
	}
	if s := got["tt2"]; !s.Fav || len(s.Watched) != 1 || s.Watched[0] != [2]int{1, 1} || s.Season != 1 || s.Episode != 2 || s.Pos != 100 {
		t.Errorf("show = %+v", s)
	} else if len(s.WatchedAt) != 1 || s.WatchedAt[0] == 0 {
		t.Errorf("watched at %v", s.WatchedAt)
	}
	if f := got["tt4"]; !f.MovieWatched || !f.Done {
		t.Errorf("finished film = %+v", f)
	}
	if l := got["tt3"]; !l.Fav || l.Name != "Liked" {
		t.Errorf("favourite only = %+v", l)
	}
}

// An episode played here keeps the numbers it had, whatever the id says.
func TestApplyRemoteKnownVideo(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	AddHistory(HistoryEntry{ID: "kitsu:9", Type: "series", Name: "Anime", VideoID: "kitsu:9:14", Season: 2, Episode: 1}, 100)
	ApplyRemote([]Remote{{ID: "kitsu:9", Type: "series", At: now + 10, LastWatched: now + 5, VideoID: "kitsu:9:14",
		Season: 1, Episode: 14, Known: true, Pos: 300, Dur: 1440, Played: true}})
	if p, _, _ := GetPositionByEpisode("kitsu:9", 2, 1); p != 300 {
		t.Errorf("S2E1 pos = %v", p)
	}
	if _, ok := hist.data.Shows["kitsu:9"].Eps["1:14"]; ok {
		t.Error("made up S1E14")
	}
	if r := hist.data.Recent[0]; r.Season != 2 || r.Episode != 1 {
		t.Errorf("recent = %+v", r)
	}
}

func TestAccountAndLocalID(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "kitsu:9", Type: "series", Name: "Anime", VideoID: "tt55:1:2", Season: 1, Episode: 2}, 100)
	AddHistory(HistoryEntry{ID: "kitsu:8", Type: "series", Name: "Other", VideoID: "kitsu:8:3", Season: 1, Episode: 3}, 100)
	if id := AccountID("kitsu:9"); id != "tt55" {
		t.Errorf("AccountID = %q", id)
	}
	if AccountID("kitsu:8") != "" || AccountID("tt55") != "" {
		t.Error("made up an imdb id")
	}
	if LocalID("tt55", "") != "kitsu:9" || LocalID("tt77", "") != "tt77" {
		t.Errorf("LocalID = %q %q", LocalID("tt55", ""), LocalID("tt77", ""))
	}
}

// Pulled under its imdb id on a fresh device, then opened from the anime
// catalog: one title, not two.
func TestFoldPulledAnime(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	ApplyRemote([]Remote{{ID: "tt66", Name: "Anime", Type: "series", At: now - 10, LastWatched: now - 10,
		VideoID: "tt66:1:2", Season: 1, Episode: 2, Known: true, Pos: 300, Dur: 1440, Played: true, Bits: "b"}})
	SyncFavs([]Favourite{{ID: "tt66", Name: "Anime", Type: "series"}}, nil)
	AddHistory(HistoryEntry{ID: "kitsu:6", Type: "series", Name: "Anime", VideoID: "tt66:1:3", Season: 1, Episode: 3}, 100)
	if _, ok := hist.data.Shows["tt66"]; ok {
		t.Fatal("pulled title still listed")
	}
	if !slices.Contains(Aliases("kitsu:6"), "tt66") {
		t.Error("imdb item not noted for deletes")
	}
	if p, _, _ := GetPositionByEpisode("kitsu:6", 1, 2); p != 300 || len(RemoteBits("kitsu:6")) != 1 {
		t.Errorf("S1E2 = %v, bits %q", p, RemoteBits("kitsu:6"))
	}
	for _, r := range hist.data.Recent {
		if r.ShowID == "tt66" {
			t.Errorf("recent row left: %+v", r)
		}
	}
	if p, _, _ := GetPosition("tt66:1:2"); p != 300 {
		t.Errorf("by video = %v", p)
	}
	if LocalID("tt66", "") != "kitsu:6" {
		t.Error("tt66 doesn't map to the anime")
	}
	n := 0
	for _, f := range LoadFavs().Items {
		if f.ID == "tt66" {
			t.Error("favourite kept the imdb id")
		}
		if f.ID == "kitsu:6" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d kitsu favourites", n)
	}
}

func TestLocalIDLatestPart(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "kitsu:1", Type: "series", Name: "Part 1", VideoID: "tt5:1:1", Season: 1, Episode: 1}, 100)
	AddHistory(HistoryEntry{ID: "kitsu:2", Type: "series", Name: "Part 2", VideoID: "tt5:2:1", Season: 2, Episode: 1}, 100)
	hist.data.Shows["kitsu:1"].SeenAt = 100
	for range 20 {
		if id := LocalID("tt5", ""); id != "kitsu:2" {
			t.Fatalf("LocalID = %q, want the part played last", id)
		}
	}
	if id := LocalID("tt5", "tt5:1:1"); id != "kitsu:1" {
		t.Errorf("LocalID by episode = %q, want the part that played it", id)
	}
}

func TestFoldKeepsDeletes(t *testing.T) {
	defer SetOwner("")
	for _, acc := range []string{"", "a"} {
		SetOwner(acc)
		freshHist(t)
		now := time.Now().Unix()
		ApplyRemote([]Remote{{ID: "tt67", Name: "A", Type: "series", At: now - 10, LastWatched: now - 10,
			VideoID: "tt67:1:2", Season: 1, Episode: 2, Known: true, Pos: 300, Dur: 1440, Played: true}})
		hist.mu.Lock()
		hist.gone("tt67 1:1", now)
		hist.mu.Unlock()
		AddHistory(HistoryEntry{ID: "kitsu:7", Type: "series", Name: "A", VideoID: "tt67:1:3", Season: 1, Episode: 3}, 100)
		hist.mu.Lock()
		defer hist.mu.Unlock()
		if !hist.deleted("kitsu:7 1:1", now) || hist.data.Gone["tt67 1:1"]+hist.data.By[acc].Gone["tt67 1:1"] != 0 {
			t.Errorf("gone = %v", hist.data.Gone)
		}
	}
}

// Kept as the anime, then opened again by its imdb id: still one title.
func TestImdbOpenGoesToAnime(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "tt33", Type: "series", Name: "A", Source: "show", VideoID: "tt33:1:1", Season: 1, Episode: 1}, 100)
	AddHistory(HistoryEntry{ID: "kitsu:3", Type: "series", Name: "A", Source: "anime", VideoID: "tt33:1:2", Season: 1, Episode: 2}, 100)
	AddHistory(HistoryEntry{ID: "tt33", Type: "series", Name: "A", Source: "show", VideoID: "tt33:1:3", Season: 1, Episode: 3}, 100)
	SetWatchedByEpisode(HistoryEntry{ID: "tt33", Type: "series", Name: "A", Source: "show", VideoID: "tt33:1:4", Season: 1, Episode: 4}, true)
	SetSeasonWatched(stremio.Meta{ID: "tt33", Name: "A", Type: "series", Source: "show"}, 2, []stremio.Video{{ID: "tt33:2:1", Season: 2, Episode: 1}}, nil, true)
	if _, ok := hist.data.Shows["tt33"]; ok {
		t.Fatal("a second title under the imdb id")
	}
	if sh := hist.data.Shows["kitsu:3"]; len(sh.Eps) != 5 || sh.Source != "anime" {
		t.Errorf("anime = %d eps, source %q", len(sh.Eps), sh.Source)
	}
	if _, _, w := GetPositionByEpisode("tt33", 1, 4); !w || len(EpisodeStates("tt33")) != 5 {
		t.Error("imdb page doesn't show the anime's episodes")
	}
	// A show of its own under an imdb id is left alone.
	AddHistory(HistoryEntry{ID: "tt44", Type: "series", Name: "B", VideoID: "tt44:1:1", Season: 1, Episode: 1}, 100)
	if _, ok := hist.data.Shows["tt44"]; !ok {
		t.Error("plain show moved")
	}
}

func TestAnimeApart(t *testing.T) {
	freshHist(t)
	AnimeApart.Store(true)
	t.Cleanup(func() { AnimeApart.Store(false) })
	AddHistory(HistoryEntry{ID: "tt33", Type: "series", Name: "A", Source: "show", VideoID: "tt33:1:1", Season: 1, Episode: 1}, 100)
	AddHistory(HistoryEntry{ID: "kitsu:3", Type: "series", Name: "A", Source: "anime", VideoID: "tt33:1:2", Season: 1, Episode: 2}, 100)
	AddHistory(HistoryEntry{ID: "tt33", Type: "series", Name: "A", Source: "show", VideoID: "tt33:1:3", Season: 1, Episode: 3}, 100)
	if a, b := hist.data.Shows["tt33"], hist.data.Shows["kitsu:3"]; a == nil || b == nil || len(a.Eps) != 2 || len(b.Eps) != 1 {
		t.Fatal("not kept apart")
	}
	if id := LocalID("tt33", "tt33:9:9"); id != "tt33" {
		t.Errorf("unknown episode pulls into %s", id)
	}
	if id := LocalID("tt33", "tt33:1:2"); id != "kitsu:3" {
		t.Errorf("episode played as anime pulls into %s", id)
	}
}

// What the account lacks may be what it never heard of: a pull never unticks.
func TestPullNeverUnticks(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	SetWatchedByEpisode(HistoryEntry{ID: "tt2", Type: "series", Season: 1, Episode: 1}, true)
	ApplyRemote([]Remote{{ID: "tt2", Type: "series", At: now + 100, Bits: "y",
		VideoID: "tt2:1:2", Season: 1, Episode: 2, Known: true, Pos: 30, Dur: 1440, Played: true}})
	ApplyRemoteBits("tt2", "y", map[[2]int]bool{{1, 1}: false, {1, 2}: false})
	if !EpisodeStates("tt2")[[2]int{1, 1}].Watched {
		t.Error("episode unticked by a newer account copy")
	}

	ApplyRemote([]Remote{{ID: "tt1", Type: "movie", At: now + 10, VideoID: "tt1", Dur: 6000, Watched: true}})
	ApplyRemote([]Remote{{ID: "tt1", Type: "movie", At: now + 20, VideoID: "tt1", Pos: 100, Dur: 6000, Played: true}})
	if p, _, w := GetPosition("tt1"); !w || p != 100 {
		t.Errorf("film = %v %v, want still watched, at 100", p, w)
	}
}

// A play elsewhere moves the row, and keeps what was known of it.
func TestPulledRowKeepsItsDetails(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "tt1", Name: "S", Type: "series", Season: 1, Episode: 2, VideoID: "tt1:1:2", EpTitle: "Pilot",
		EpisodeTotal: 9, NextVideoID: "tt1:1:3", NextSeason: 1, NextEpisode: 3}, 0)
	later := time.Now().Add(time.Hour).Unix()
	ApplyRemote([]Remote{{ID: "tt1", Name: "S", Type: "series", At: later, LastWatched: later, VideoID: "tt1:1:2",
		Season: 1, Episode: 2, Known: true, Pos: 300, Dur: 1440, Played: true}})
	e := LoadHistory().Items[0]
	if e.EpTitle != "Pilot" || e.EpisodeTotal != 9 || e.NextVideoID != "tt1:1:3" || e.WatchedAt.Unix() != later || e.Position != 300 {
		t.Errorf("row = %+v", e)
	}
}

// An anime played signed in takes in its imdb twin watched signed out, which
// signing out must then leave.
func TestFoldKeepsOwner(t *testing.T) {
	freshHist(t)
	defer SetOwner("")
	AddHistory(HistoryEntry{ID: "tt5", Name: "A", Type: "series", Season: 1, Episode: 1, VideoID: "tt5:1:1"}, 0)
	SetOwner("me")
	AddHistory(HistoryEntry{ID: "kitsu:5", Name: "A", Type: "series", Source: "anime", Season: 1, Episode: 2, VideoID: "tt5:1:2"}, 0)
	DropAccount("me", func(string) bool { return true })
	if len(EpisodeStates("kitsu:5")) != 2 {
		t.Error("what was watched signed out went with the account")
	}
}

// A film deleted here stays deleted when only its Library entry changes.
func TestDeletedFilmStaysOnLibraryChange(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	film := Remote{ID: "tt6", Name: "F", Type: "movie", VideoID: "tt6", At: now - 100, LastWatched: now - 100, Watched: true, Played: true}
	for _, del := range []func(){func() { ClearShow("tt6") }, func() { ClearHistoryEntry(LoadHistory().Items[0]) }} {
		ApplyRemote([]Remote{film})
		if len(LoadHistory().Items) != 1 {
			t.Fatal("film not pulled")
		}
		del()
		again := film
		again.At = now + 100
		ApplyRemote([]Remote{again})
		if n := len(HistoryShows()); n != 0 {
			t.Error("deleted film came back")
		}
		again.LastWatched = now + 200
		again.At = now + 200
		if ApplyRemote([]Remote{again}); len(HistoryShows()) != 1 {
			t.Error("film watched since the delete is missing")
		}
		freshHist(t)
	}
}

// Before they were one title, an anime opened both ways was saved as two.
func TestImdbOpenTakesInOldTwin(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	hist.mu.Lock()
	hist.load()
	hist.data.Shows = map[string]*showState{
		"tt71": {Name: "English A", Type: "series", SeenAt: now - 50, Eps: map[string]*epState{
			"1:1": {W: true, P: 1400, D: 1440, T: now - 60}, "1:2": {W: true, T: now - 50}, "1:3": {P: 300, D: 1440, T: now - 50}}},
		"kitsu:71": {Name: "A", Type: "series", Source: "anime", SeenAt: now - 10, Eps: map[string]*epState{
			"1:1": {P: 200, D: 1440, T: now - 20}, "1:4": {P: 500, D: 1440, T: now - 10}}},
	}
	hist.data.Recent = []recentEntry{
		{ShowID: "kitsu:71", Season: 1, Episode: 4, VideoID: "tt71:1:4", At: now - 10},
		{ShowID: "kitsu:71", Season: 1, Episode: 1, VideoID: "tt71:1:1", At: now - 20},
		{ShowID: "tt71", Season: 1, Episode: 3, VideoID: "tt71:1:3", At: now - 50},
		{ShowID: "tt71", Season: 1, Episode: 1, VideoID: "tt71:1:1", At: now - 60},
	}
	hist.reindex()
	hist.mu.Unlock()
	SyncFavs([]Favourite{{ID: "tt71", Name: "A", Type: "series"}}, nil)

	st := EpisodeStates("tt71")
	want := map[[2]int]EpState{{1, 1}: {200, 1440, true}, {1, 2}: {0, 0, true}, {1, 3}: {300, 1440, false}, {1, 4}: {500, 1440, false}}
	if !maps.Equal(st, want) {
		t.Errorf("by imdb id: %v, want %v", st, want)
	}
	if !maps.Equal(EpisodeStates("kitsu:71"), want) {
		t.Errorf("by kitsu id: %v", EpisodeStates("kitsu:71"))
	}
	if h := LoadHistory().Items; len(h) != 3 || h[0].Name != "A" {
		t.Errorf("history = %+v, want one row per episode of A", h)
	}
	if fl := LoadFavs().Items; len(fl) == 0 || fl[len(fl)-1].ID != "kitsu:71" || fl[len(fl)-1].Source != "anime" {
		t.Error("the favourite didn't follow")
	}
}

func TestRemoteBitsByImdbID(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	AddHistory(HistoryEntry{ID: "kitsu:72", Type: "series", Name: "A", VideoID: "tt72:1:1", Season: 1, Episode: 1}, 0)
	ApplyRemote([]Remote{{ID: "kitsu:72", Type: "series", At: now + 10, Bits: "b"}})
	if b := RemoteBits("tt72"); !slices.Equal(b, []string{"b"}) {
		t.Fatalf("bits = %v", b)
	}
	ApplyRemoteBits("tt72", "b", map[[2]int]bool{{1, 2}: true})
	if !EpisodeStates("tt72")[[2]int{1, 2}].Watched {
		t.Error("the account's tick is missing")
	}
}

// The account has it twice, and only the second field can be read.
func TestSecondRemoteBitsAlone(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	ApplyRemote([]Remote{{ID: "kitsu:73", Type: "series", At: now, Bits: "tt73:0:1:1:x"}, {ID: "kitsu:73", Type: "series", At: now + 1, Bits: "kitsu:73:1:1:x"}})
	ApplyRemoteBits("kitsu:73", "kitsu:73:1:1:x", map[[2]int]bool{{1, 1}: true})
	if !EpisodeStates("kitsu:73")[[2]int{1, 1}].Watched {
		t.Error("its tick is missing")
	}
	if b := RemoteBits("kitsu:73"); !slices.Equal(b, []string{"tt73:0:1:1:x"}) {
		t.Errorf("left to read = %v", b)
	}
}

// Three episodes on the TV and into the fourth, which was then carried on
// here before the next pull.
func TestTicksFromThereWithNewerPlayHere(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	AddHistory(HistoryEntry{ID: "tt74", Type: "series", Name: "S", VideoID: "tt74:1:4", Season: 1, Episode: 4}, 0)
	UpdatePosition("tt74:1:4", 900, 1440)
	ApplyRemote([]Remote{{ID: "tt74", Type: "series", At: now - 60, LastWatched: now - 60, VideoID: "tt74:1:4",
		Season: 1, Episode: 4, Known: true, Pos: 300, Dur: 1440, Played: true, Bits: "b"}})
	for _, f := range RemoteBits("tt74") {
		ApplyRemoteBits("tt74", f, map[[2]int]bool{{1, 1}: true, {1, 2}: true, {1, 3}: true, {1, 4}: false})
	}
	st := EpisodeStates("tt74")
	if !st[[2]int{1, 1}].Watched || !st[[2]int{1, 3}].Watched {
		t.Errorf("states = %v, want the TV's three ticks", st)
	}
	if p := st[[2]int{1, 4}].Position; p != 900 {
		t.Errorf("resumes at %v, want where it was left here", p)
	}
}

// A library played on the account by a file this can't place still gets a
// row, once, and not again after it is removed here.
func TestLibraryRowWithoutFile(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	r := Remote{ID: "lib:1", Name: "Pack", Type: "other", Source: "other", Base: "https://lib.test",
		At: now, LastWatched: now, VideoID: "lib:1", Played: true}
	rows := func() int {
		return len(slices.DeleteFunc(LoadHistory().Items, func(e HistoryEntry) bool { return e.ID != "lib:1" }))
	}
	ApplyRemote([]Remote{r})
	if ApplyRemote([]Remote{r}) != 0 {
		t.Error("read in again with nothing new")
	}
	if n := rows(); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
	if e := LoadHistory().Items[0]; e.Type != "other" || e.Base != "https://lib.test" || e.Episode != 0 {
		t.Errorf("row = %+v", e)
	}
	ClearHistoryEntry(LoadHistory().Items[0])
	ApplyRemote([]Remote{r})
	if n := rows(); n != 0 {
		t.Errorf("came back after removal: %d rows", n)
	}

	// Saved before rows were made: the next read adds it.
	hist.mu.Lock()
	hist.show("lib:2", stremio.Meta{Name: "Old", Type: "other", Base: "https://lib.test"}).SeenAt = now
	hist.mu.Unlock()
	r.ID, r.VideoID = "lib:2", "lib:2"
	if ApplyRemote([]Remote{r}); len(LoadHistory().Items) != 1 {
		t.Error("a library saved without a row stays hidden")
	}
}

// One played on the account with nothing to resume, by a file this knows,
// gets a row too, and is listed by title.
func TestLibraryRowKnownFile(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	ApplyRemote([]Remote{{ID: "lib:3", Name: "Pack", Type: "other", Source: "other", Base: "https://lib.test",
		At: now, VideoID: "lib:3:27", Season: 0, Episode: 27, Known: true, Played: true}})
	if h := LoadHistory().Items; len(h) != 1 || h[0].Episode != 27 || h[0].WatchedAt.Unix() != now {
		t.Fatalf("rows = %+v", h)
	}
	if s := HistoryShows(); len(s) != 1 || s[0].ID != "lib:3" {
		t.Errorf("by title = %+v", s)
	}
}

// Another device's tick shows here on the episode the account is at, and on
// one part played here since, but not on one unticked here since.
func TestTicksOnPlayedEpisodes(t *testing.T) {
	freshHist(t)
	at := time.Now().Unix() - 1000
	ApplyRemote([]Remote{{ID: "tt1", Name: "Show", Type: "series", At: at, LastWatched: at,
		VideoID: "tt1:1:1", Season: 1, Episode: 1, Known: true, Bits: "x", Played: true}})
	hist.data.Shows["tt1"].Eps["1:2"] = &epState{P: 300, D: 1440, T: at + 5}
	hist.data.Shows["tt1"].Eps["1:3"] = &epState{D: 1440, T: at + 5}
	ApplyRemoteBits("tt1", "x", map[[2]int]bool{{1, 1}: true, {1, 2}: true, {1, 3}: true})
	for ep, want := range map[int]bool{1: true, 2: true, 3: false} {
		if _, _, w := GetPositionByEpisode("tt1", 1, ep); w != want {
			t.Errorf("episode %d watched = %v, want %v", ep, w, want)
		}
	}
	if p, _, _ := GetPositionByEpisode("tt1", 1, 2); p != 300 {
		t.Errorf("episode 2 lost its position: %v", p)
	}

	film := &showState{Type: "movie", Eps: map[string]*epState{"0:0": {P: 300, D: 6000, T: at + 5}}}
	hist.data.Shows["tt2"] = film
	ApplyRemote([]Remote{{ID: "tt2", Type: "movie", At: at, VideoID: "tt2", Watched: true}})
	if e := film.Eps["0:0"]; !e.W || e.P != 300 {
		t.Errorf("film part played here since = %+v", e)
	}
	film.Eps["0:0"] = &epState{D: 6000, T: at + 5}
	ApplyRemote([]Remote{{ID: "tt2", Type: "movie", At: at, VideoID: "tt2", Watched: true}})
	if film.Eps["0:0"].W {
		t.Error("film unticked here since was ticked again")
	}
}

// Deleting a show's only row leaves the account's other ticks to be read.
func TestDeleteRowKeepsUnreadTicks(t *testing.T) {
	freshHist(t)
	at := time.Now().Unix()
	ApplyRemote([]Remote{{ID: "tt1", Name: "Show", Type: "series", At: at, LastWatched: at,
		VideoID: "tt1:1:2", Season: 1, Episode: 2, Known: true, Bits: "x", Played: true}})
	ClearHistoryEntry(HistoryEntry{ID: "tt1", Season: 1, Episode: 2})
	ApplyRemoteBits("tt1", "x", map[[2]int]bool{{1, 1}: true, {1, 2}: true})
	if _, _, w := GetPositionByEpisode("tt1", 1, 1); !w {
		t.Error("the other episode's tick went too")
	}
	if _, _, w := GetPositionByEpisode("tt1", 1, 2); w {
		t.Error("the deleted episode's tick came back")
	}
}

// Opened again and left part way, a tick keeps the time it was made.
func TestReplayKeepsTickTime(t *testing.T) {
	freshHist(t)
	film := HistoryEntry{ID: "tt1", Name: "F", Type: "movie", VideoID: "tt1"}
	ep := HistoryEntry{ID: "tt2", Name: "S", Type: "series", Season: 1, Episode: 1, VideoID: "tt2:1:1"}
	was := time.Now().Unix() - 1000
	for _, e := range []HistoryEntry{film, ep} {
		AddHistory(e, 0)
		UpdatePosition(e.VideoID, 5900, 6000)
		hist.data.Shows[e.ID].Eps[epKey(e.Season, e.Episode)].T = was
	}
	at := func() (film, ep int64) {
		for _, l := range LocalTitles() {
			if l.ID == "tt1" && l.MovieWatched {
				film = l.MovieAt
			}
			if l.ID == "tt2" && len(l.WatchedAt) == 1 {
				ep = l.WatchedAt[0]
			}
		}
		return film, ep
	}
	for _, e := range []HistoryEntry{film, ep} {
		AddHistory(e, 0)
		UpdatePosition(e.VideoID, 600, 6000)
		UpdatePosition(e.VideoID, 601, 6000)
	}
	if f, e := at(); f != was || e != was {
		t.Errorf("part way: ticked at %d and %d, want %d", f, e, was)
	}
	for _, e := range []HistoryEntry{film, ep} {
		UpdatePosition(e.VideoID, 5900, 6000)
	}
	if f, e := at(); f <= was || e <= was {
		t.Errorf("watched again: ticked at %d and %d", f, e)
	}
}

// An anime whose rows have aged out of the list is still found by its imdb id.
func TestImdbLinkOutlivesTheList(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "kitsu:9", Name: "A", Type: "series", Season: 1, Episode: 1, VideoID: "tt9:1:1"}, 0)
	NoteAlias("kitsu:9", "tt9")
	hist.mu.Lock()
	hist.data.Recent = nil
	hist.reindex()
	hist.mu.Unlock()
	if id := LocalID("tt9", ""); id != "kitsu:9" {
		t.Errorf("tt9 is %s here", id)
	}
	if id := AccountID("kitsu:9"); id != "tt9" {
		t.Errorf("kitsu:9 is %q there", id)
	}
}

func TestApplyRemoteNext(t *testing.T) {
	freshHist(t)
	rows := func(id string) (n int) {
		hist.mu.Lock()
		defer hist.mu.Unlock()
		for _, r := range hist.data.Recent {
			if r.ShowID == id {
				n++
			}
		}
		return n
	}
	now := time.Now().Unix()
	next := func(id string, at, seen int64) Remote {
		return Remote{ID: id, Name: "Show", Type: "series", Source: "show", At: at, LastWatched: seen,
			VideoID: id + ":1:2", Season: 1, Episode: 2, Known: true, Next: true}
	}
	// Finished here: its row leads there already.
	AddHistory(HistoryEntry{ID: "tt7301", Name: "Show", Type: "series", Source: "show", Season: 1, Episode: 1,
		VideoID: "tt7301:1:1", NextVideoID: "tt7301:1:2", NextSeason: 1, NextEpisode: 2, Position: 1430, Duration: 1440, Watched: true}, 100)
	ApplyRemote([]Remote{next("tt7301", now+60, now)})
	if n := rows("tt7301"); n != 1 {
		t.Errorf("%d rows for a show finished here", n)
	}
	// Deleted here, then changed there without being watched.
	AddHistory(HistoryEntry{ID: "tt7302", Name: "Show", Type: "series", Source: "show", Season: 1, Episode: 1,
		VideoID: "tt7302:1:1", Position: 600, Duration: 1440}, 100)
	ClearShow("tt7302")
	ApplyRemote([]Remote{next("tt7302", now+60, now-60)})
	if n := rows("tt7302"); n != 0 {
		t.Errorf("%d rows for a deleted show", n)
	}
	ApplyRemote([]Remote{next("tt7302", now+120, now+100)})
	if n := rows("tt7302"); n != 1 {
		t.Errorf("%d rows after watching it again there", n)
	}
	// Saved by a version without these rows: read again, it gets one.
	hist.mu.Lock()
	hist.show("tt7303", stremio.Meta{Name: "Show", Type: "series"}).Eps[epKey(1, 2)] = &epState{T: now + 60}
	hist.mu.Unlock()
	ApplyRemote([]Remote{next("tt7303", now+60, now)})
	if n := rows("tt7303"); n != 1 {
		t.Errorf("%d rows for a show saved without one", n)
	}
}

// A film finished last: home goes on with the show next up on Stremio, as its
// list does, not with an older one that has a place.
func TestNextFromStremioBeforeOlder(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	ApplyRemote([]Remote{
		{ID: "tt7401", Name: "Film", Type: "movie", Source: "movie", At: now, LastWatched: now, VideoID: "tt7401", Watched: true, Played: true},
		{ID: "tt7402", Name: "Show", Type: "series", Source: "show", At: now - 60, LastWatched: now - 60,
			VideoID: "tt7402:1:2", Season: 1, Episode: 2, Known: true, Played: true, Start: true},
		{ID: "tt7403", Name: "Older", Type: "movie", Source: "movie", At: now - 120, LastWatched: now - 120, VideoID: "tt7403", Pos: 900, Dur: 6000, Played: true},
	})
	l := ContinueList(5)
	if len(l) != 2 || l[0].Entry.ID != "tt7402" {
		t.Fatalf("list: %+v", l)
	}
	if c := ContinueTarget(); c == nil || c.Entry.ID != "tt7402" {
		t.Errorf("home offers %+v, want the show", c)
	}
}

// Left part way here and finished on another device: home goes on from there.
func TestNextAfterFinishedElsewhere(t *testing.T) {
	now := time.Now().Unix()
	for _, c := range []struct {
		name string
		seen int64 // when it was watched there
		want string
	}{
		{"finished there since", now + 60, "tt7305:1:2"},
		{"played here since", now - 60, "tt7305:1:1"},
	} {
		freshHist(t)
		AddHistory(HistoryEntry{ID: "tt7305", Name: "Show", Type: "series", Source: "show", Season: 1, Episode: 1,
			VideoID: "tt7305:1:1", NextVideoID: "tt7305:1:2", NextSeason: 1, NextEpisode: 2}, 100)
		UpdatePosition("tt7305:1:1", 600, 1440)
		ApplyRemote([]Remote{{ID: "tt7305", Name: "Show", Type: "series", Source: "show", At: now + 60, LastWatched: c.seen,
			VideoID: "tt7305:1:2", Season: 1, Episode: 2, Known: true, Next: true, Start: true, Bits: "tt7305:1:1:1:eJxiAAQAAP//AAIAAg=="}})
		if got := ContinueTarget(); got == nil || got.Entry.VideoID != c.want {
			t.Errorf("%s: home offers %+v, want %s", c.name, got, c.want)
		}
		if p, _, _ := GetPosition("tt7305:1:1"); p != 600 {
			t.Errorf("%s: place here is %v, want 600", c.name, p)
		}
	}
}

// Part watched here, and only next to watch there: the place stays.
func TestNextThereKeepsPlaceHere(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "tt7304", Name: "Show", Type: "series", Source: "show", Season: 1, Episode: 2, VideoID: "tt7304:1:2"}, 100)
	UpdatePosition("tt7304:1:2", 600, 1440)
	at := time.Now().Unix() + 60
	ApplyRemote([]Remote{{ID: "tt7304", Name: "Show", Type: "series", Source: "show", At: at, LastWatched: at,
		VideoID: "tt7304:1:2", Season: 1, Episode: 2, Known: true, Played: true, Start: true}})
	if p, d, _ := GetPosition("tt7304:1:2"); p != 600 || d != 1440 {
		t.Errorf("at %v of %v, want 600 of 1440", p, d)
	}
}

// History saved before next-up rows is read again from the account.
func TestOldSyncedReadAgain(t *testing.T) {
	freshHist(t)
	os.MkdirAll(filepath.Dir(histFile()), 0700)
	os.WriteFile(histFile(), []byte(fmt.Sprintf(`{"version":%d,"shows":{},"synced":true}`, historyVer)), 0600)
	if Synced() {
		t.Fatal("not read again")
	}
	SaveSynced()
	hist = &historyStore{}
	if !Synced() {
		t.Fatal("read again every time")
	}
}

// A show with only ticks from the account not read yet is in the by-title
// view too.
func TestShowsWithNothingReadYet(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	ApplyRemote([]Remote{
		{ID: "tt7402", Name: "Ticked", Type: "series", At: now, Bits: "tt7402:1:1:1:eJxiAAQAAP//AAIAAg=="},
	})
	got := map[string]bool{}
	for _, sh := range HistoryShows() {
		got[sh.ID] = sh.Ticked
	}
	if ticked, ok := got["tt7402"]; !ok || !ticked {
		t.Errorf("ticked there: %v %v", ok, ticked)
	}
}

// An episode deleted here doesn't bring its show back empty.
func TestDeletedEpisodeLeavesNoEmptyShow(t *testing.T) {
	freshHist(t)
	now := time.Now().Unix()
	r := Remote{ID: "tt3", Type: "series", At: now - 5, LastWatched: now - 5, VideoID: "tt3:2:1",
		Season: 2, Episode: 1, Known: true, Pos: 50, Dur: 1000, Played: true}
	ApplyRemote([]Remote{r})
	ClearHistoryEntry(HistoryEntry{ID: "tt3", Season: 2, Episode: 1})
	r.At, r.Pos, r.Dur = now, 0, 0
	ApplyRemote([]Remote{r})
	if Has("tt3") {
		t.Error("the show is back with nothing in it")
	}
}

// Watched with the clock ahead: once it is right again, that isn't newer than
// all that happens on the account.
func TestPlayedWithClockAhead(t *testing.T) {
	freshHist(t)
	LoadHistory()
	now := time.Now().Unix()
	hist.data.Shows["tt1"] = &showState{Name: "Show", Type: "series", SeenAt: now + 1e6, Eps: map[string]*epState{
		"1:1": {W: true, T: now - 500}, "1:2": {P: 600, D: 1440, T: now + 1e6}, "1:3": {W: true, T: now + 1e6}}}
	l := LocalTitles()[0]
	if l.At != now-500 || l.LastWatched != 0 || l.Episode != 1 || l.Pos != 0 {
		t.Errorf("for the account: %+v", l)
	}
	for i, at := range l.WatchedAt {
		if at > now {
			t.Errorf("%v watched at %d", l.Watched[i], at)
		}
	}
	ApplyRemote([]Remote{{ID: "tt1", Name: "Show", Type: "series", At: now, LastWatched: now,
		VideoID: "tt1:1:2", Season: 1, Episode: 2, Known: true, Pos: 900, Dur: 1440, Played: true}})
	if p, _, _ := GetPositionByEpisode("tt1", 1, 2); p != 900 {
		t.Errorf("position = %v, want the account's", p)
	}
	Settle(func(id string) int64 { return now - 60 })
	if e := hist.data.Shows["tt1"].Eps["1:3"]; e.T != now-60 || !e.W || hist.data.Shows["tt1"].latest() > now {
		t.Errorf("not settled: %+v", e)
	}
}

// Part way through here, then put in the Library on another device that never
// played it: the resume point stays.
func TestLibraryChangeKeepsPosition(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "tt1", Name: "F", Type: "movie", Source: "movie", VideoID: "tt1"}, 0)
	UpdatePosition("tt1", 900, 6000)
	ApplyRemote([]Remote{{ID: "tt1", Type: "movie", At: time.Now().Unix() + 60, Library: true}})
	if p, d, _ := GetPosition("tt1"); p != 900 || d != 6000 {
		t.Errorf("at %v of %v, want 900 of 6000", p, d)
	}
}

// Paused, the position is saved over and over. That isn't watching it, or
// what another device did meanwhile would look older.
func TestPausedIsNotNewer(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{Name: "Film", ID: "tt91", Type: "movie", VideoID: "tt91"}, 300)
	UpdatePosition("tt91", 600, 6000)
	then := time.Now().Unix() - 9000
	hist.data.Shows["tt91"].SeenAt = then
	hist.data.Shows["tt91"].Eps["0:0"].T = then
	UpdatePosition("tt91", 600, 6000)
	ApplyRemote([]Remote{{ID: "tt91", Type: "movie", VideoID: "tt91", At: then + 5000, LastWatched: then + 5000, Pos: 3000, Dur: 6000, Played: true}})
	if pos, _, _ := GetPosition("tt91"); pos != 3000 {
		t.Fatalf("at %v, want the other device's 3000", pos)
	}
}

// Ticked in one go, a season's episodes share a time: the last one is where
// the show is, not the one that sorts last as text.
func TestWholeSeasonTickedEndsOnItsLast(t *testing.T) {
	freshHist(t)
	at := time.Now().Unix()
	eps := map[string]*epState{}
	for i := 1; i <= 12; i++ {
		eps[epKey(1, i)] = &epState{W: true, T: at}
	}
	hist.mu.Lock()
	hist.load()
	hist.data.Shows["tt9"] = &showState{Name: "Show", Type: "series", Eps: eps}
	hist.mu.Unlock()
	if l := LocalTitles()[0]; l.Season != 1 || l.Episode != 12 {
		t.Errorf("at S%dE%d, want S1E12", l.Season, l.Episode)
	}
	hist.mu.Lock()
	eps["10:1"] = &epState{W: true, T: at}
	hist.mu.Unlock()
	if l := LocalTitles()[0]; l.Season != 10 || l.Episode != 1 {
		t.Errorf("at S%dE%d, want S10E1", l.Season, l.Episode)
	}
}

// Season 2 of an anime, watched as season 1 of its kitsu part while the whole
// show didn't load, takes the show's numbers once it does.
func TestWhole(t *testing.T) {
	freshHist(t)
	const id = "kitsu:52"
	var vs []stremio.Video
	for s, k := range []string{"51", "52"} {
		for e := 1; e <= 3; e++ {
			vs = append(vs, stremio.Video{ID: fmt.Sprintf("tt52:%d:%d", s+1, e), Season: s + 1, Episode: e, KitsuID: k, KitsuEpisode: e, Released: "2019-01-01T00:00:00.000Z"})
		}
	}
	AddHistory(HistoryEntry{ID: id, Type: "series", VideoID: "tt52:1:3", Season: 1, Episode: 3}, 100)
	SetWatchedByEpisode(HistoryEntry{ID: id, Type: "series", VideoID: id + ":1", Season: 1, Episode: 1, Part: true}, true)
	AddHistory(HistoryEntry{ID: id, Type: "series", VideoID: id + ":2", Season: 1, Episode: 2, Part: true}, 100)
	UpdatePosition(id+":2", 600, 1440)

	if ids := PartIDs(); len(ids) != 1 || ids[0] != id {
		t.Fatalf("parts = %v", ids)
	}
	Whole(id, []stremio.Video{{ID: id + ":1", Season: 1, Episode: 1, Part: true}})
	if len(PartIDs()) != 1 {
		t.Fatal("numbered by the part itself")
	}
	Whole(id, vs)
	st := EpisodeStates(id)
	if len(st) != 3 || !st[[2]int{2, 1}].Watched || st[[2]int{2, 2}].Position != 600 {
		t.Errorf("episodes = %+v", st)
	}
	if _, ok := st[[2]int{1, 3}]; !ok {
		t.Error("an episode numbered by the show moved")
	}
	c := ContinueTarget()
	if c == nil || c.Entry.VideoID != "tt52:2:2" || c.Entry.Season != 2 || c.Entry.Episode != 2 {
		t.Errorf("continues with %+v", c)
	}
	if p, _, _ := GetPosition("tt52:2:2"); p != 600 {
		t.Errorf("by video = %v", p)
	}
	if len(PartIDs()) != 0 || !slices.Contains(Aliases(id), "tt52") {
		t.Errorf("parts %v, aliases %v", PartIDs(), Aliases(id))
	}
}

// Finished on another device, a film watched after it: home goes on with the
// show, as it does there. One taken out of Continue Watching there isn't
// offered.
func TestHomeUnderAFinishedFilm(t *testing.T) {
	for _, idle := range []bool{false, true} {
		freshHist(t)
		now := time.Now().Unix()
		ApplyRemote([]Remote{
			{ID: "tt7401", Name: "Show", Type: "series", Source: "show", At: now - 90, LastWatched: now - 90, VideoID: "tt7401:1:2",
				Season: 1, Episode: 2, Known: true, Next: !idle, Start: !idle, Idle: idle, Played: idle},
			{ID: "tt7402", Name: "Film", Type: "movie", Source: "movie", At: now - 60, LastWatched: now - 60, VideoID: "tt7402", Watched: true, Played: true},
		})
		c := ContinueTarget()
		if idle && c != nil {
			t.Errorf("home offers %+v, taken out there", c.Entry)
		}
		if !idle && (c == nil || c.Entry.VideoID != "tt7401:1:2") {
			t.Errorf("home offers %+v, want the show", c)
		}
		if n := len(ContinueList(5)); idle != (n == 0) {
			t.Errorf("taken out %v: the panel has %d", idle, n)
		}
		if n := len(LoadHistory().Items); n != 2 {
			t.Errorf("%d rows in history, want 2", n)
		}
	}
}

// An anime watched by its kitsu entries' own lists joins its imdb show once
// that has more than an entry does.
func TestWholeJoinsOwnLists(t *testing.T) {
	freshHist(t)
	var vs []stremio.Video
	add := func(k string, first, season, n int) {
		for e := 1; e <= n; e++ {
			vs = append(vs, stremio.Video{ID: fmt.Sprintf("tt53:%d:%d", season, e), Season: season, Episode: e, KitsuID: k, KitsuEpisode: first + e - 1, Released: "2019-01-01T00:00:00.000Z"})
		}
	}
	add("53", 1, 1, 12) // one entry over two seasons
	add("53", 13, 2, 13)
	add("54", 1, 3, 3)
	add("55", 1, 0, 1)
	tick := func(id, video string, ep int) {
		SetWatchedByEpisode(HistoryEntry{ID: id, Name: id, Type: "series", VideoID: video, Season: 1, Episode: ep}, true)
	}
	tick("kitsu:53", "kitsu:53:12", 12)
	tick("kitsu:53", "kitsu:53:13", 13)
	tick("kitsu:54", "kitsu:54:1", 1)
	tick("kitsu:55", "kitsu:55", 1)
	saveFavs(FavouriteList{Items: []Favourite{{ID: "kitsu:54", Name: "B", Type: "series"}}})
	own := map[string]bool{}
	for _, l := range LocalTitles() {
		own[l.ID] = l.Own
	}
	if !own["kitsu:53"] || !own["kitsu:54"] {
		t.Errorf("own numbers: %v", own)
	}

	for range 2 { // numbered once only
		if id := Whole("kitsu:53", vs); id != "kitsu:53" {
			t.Errorf("became %s", id)
		}
	}
	st := EpisodeStates("tt53")
	if len(st) != 3 || !st[[2]int{1, 12}].Watched || !st[[2]int{2, 1}].Watched || !st[[2]int{3, 1}].Watched {
		t.Errorf("episodes = %v", st)
	}
	if st := EpisodeStates("kitsu:55"); !st[[2]int{1, 1}].Watched {
		t.Error("the special joined too")
	}
	if id := Whole("kitsu:54", vs); id != "kitsu:53" || len(HistoryShows()) != 2 {
		t.Errorf("second entry: %s", id)
	}
	if f := LoadFavs().Items; len(f) != 1 || f[0].ID != "kitsu:53" {
		t.Errorf("favourites = %+v", f)
	}
	for _, l := range LocalTitles() {
		if l.ID == "kitsu:53" && l.Own {
			t.Error("still its own numbers")
		}
	}
}

// One with no imdb show, pulled while its addon was down, is done waiting
// once its own list loads.
func TestWholeNoImdb(t *testing.T) {
	freshHist(t)
	SetWatchedByEpisode(HistoryEntry{ID: "kitsu:56", Type: "series", VideoID: "kitsu:56:2", Season: 1, Episode: 2, Part: true}, true)
	Whole("kitsu:56", []stremio.Video{{ID: "kitsu:56:1", Season: 1, Episode: 1}, {ID: "kitsu:56:2", Season: 1, Episode: 2}})
	if st := EpisodeStates("kitsu:56"); len(PartIDs()) != 0 || !st[[2]int{1, 2}].Watched {
		t.Errorf("parts %v, episodes %v", PartIDs(), st)
	}
}

// A delete holds for the account it was made on, and one made signed out for
// those synced here before it. Neither hides what another account has.
func TestDeletesGoByAccount(t *testing.T) {
	defer SetOwner(curOwner())
	at := time.Now().Unix() - 100
	there := []Remote{
		{ID: "tt1", Type: "movie", At: at, LastWatched: at, VideoID: "tt1", Pos: 50, Dur: 100, Played: true},
		{ID: "tt2", Type: "series", At: at, LastWatched: at, VideoID: "tt2:1:1", Season: 1, Episode: 1, Known: true, Pos: 50, Dur: 100, Played: true},
	}
	each := func() {
		ClearShow("tt1")
		ClearHistoryEntry(HistoryEntry{ID: "tt2", Season: 1, Episode: 1})
	}
	reread := func() { hist.Flush(); hist = &historyStore{} }
	// sync signs in and takes in the account, and counts the rows after.
	sync := func(acc string) int {
		SetOwner(acc)
		ApplyRemote(there)
		n := len(LoadHistory().Items)
		Stamp(max(hist.data.Stamp, 0) + 1)
		reread()
		return n
	}
	drop := func() { // what a sign-out with "remove" leaves, deletes and all
		hist.load()
		hist.data.Shows, hist.data.Recent = map[string]*showState{}, nil
		hist.touch()
		SetOwner("")
	}
	for name, del := range map[string]func(){"all": ClearAllHistory, "each": each} {
		want := func(what string, got, want int) {
			t.Helper()
			if got != want {
				t.Errorf("%s: %s: %d rows, want %d", name, what, got, want)
			}
		}

		freshHist(t)
		SetOwner("")
		ApplyRemote(there) // the same titles, watched here
		del()
		reread()
		want("deleted before any account", sync("a"), 2)

		freshHist(t)
		sync("a")
		del()
		drop()
		want("deleted on a, then b", sync("b"), 2)
		drop()
		want("back to a", sync("a"), 0)
		drop()
		want("b again", sync("b"), 2)
		Retag("a", "a2")
		drop()
		want("a under a new tag", sync("a2"), 0)

		freshHist(t)
		sync("a")
		SetOwner("")
		del()
		want("deleted signed out, a again", sync("a"), 0)
		drop()
		want("then b, new here", sync("b"), 2)
		SetOwner("")
		del()
		want("deleted signed out, b again", sync("b"), 0)

		for _, c := range []struct {
			name   string
			stamp  int64
			synced bool
			want   int
		}{{"no accounts yet", 0, false, 2}, {"synced before it was noted by whom", 5, true, 0}} {
			freshHist(t)
			SetOwner("")
			ApplyRemote(there)
			hist.data.Stamp, hist.data.Synced = c.stamp, c.synced
			del()
			reread()
			want("a file with "+c.name, sync("a"), c.want)
		}
	}
}

// History from 0.6.9.6, cleared before the first sign-in: the account's ticks,
// read once the show is opened, are still taken in, and so is all of it at the
// next sign-in.
func TestClearedBeforeFirstSignIn(t *testing.T) {
	defer SetOwner(curOwner())
	freshHist(t)
	SetOwner("")
	now := time.Now().Unix()
	hist.load()
	hist.data = historyFile{Version: historyVer, Shows: map[string]*showState{}, Cleared: now - 10}
	SetOwner("a")
	there := []Remote{{ID: "tt1", Type: "series", At: now - 100, LastWatched: now - 100, VideoID: "tt1:1:2", Season: 1, Episode: 2, Known: true, Pos: 50, Dur: 100, Played: true, Bits: "tt1:x"}}
	ApplyRemote(there)
	SaveSynced()
	Stamp(1)
	ApplyRemoteBits("tt1", "tt1:x", map[[2]int]bool{{1, 1}: true})
	if !EpisodeStates("tt1")[[2]int{1, 1}].Watched {
		t.Error("the tick is missing")
	}
	DropAccount("a", func(string) bool { return true })
	if ApplyRemote(there); !Has("tt1") {
		t.Error("missing after signing in again")
	}
}

// An episode only just opened isn't finished: home offers it under a finished
// film, not the one after it.
func TestHomeKeepsAnEpisodeJustOpened(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "tt7501", Name: "Show", Type: "series", Source: "show", Season: 1, Episode: 4, VideoID: "tt7501:1:4",
		EpisodeTotal: 9, NextVideoID: "tt7501:1:5", NextSeason: 1, NextEpisode: 5}, 0)
	UpdatePosition("tt7501:1:4", 2, 1440)
	AddHistory(HistoryEntry{ID: "tt7502", Name: "Film", Type: "movie", Source: "movie", VideoID: "tt7502"}, 0)
	UpdatePosition("tt7502", 7200, 7200)
	if c := ContinueTarget(); c == nil || c.Entry.VideoID != "tt7501:1:4" || c.NextUp {
		t.Errorf("home offers %+v, want episode 4", c)
	}
}

// A show taken out of the Library isn't home's top row, even as the only one.
func TestHomeTopRowLeavesOutShowTakenOut(t *testing.T) {
	freshHist(t)
	r := Remote{ID: "tt7601", Name: "Show", Type: "series", At: 200, LastWatched: 100, VideoID: "tt7601:1:3", Season: 1, Episode: 3, Known: true, Played: true, Left: true}
	ApplyRemote([]Remote{r})
	if c := ContinueTarget(); c != nil {
		t.Errorf("home offers %+v", c.Entry)
	}
	r.At, r.Since, r.Left, r.Pos, r.Dur = 300, 200, false, 60, 1440
	ApplyRemote([]Remote{r})
	if c := ContinueTarget(); c == nil || c.Position != 60 {
		t.Errorf("home offers %+v once it is back in", c)
	}
}
