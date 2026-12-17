package store

import (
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
	if n := SyncFavs([]Favourite{{ID: "tt1"}, {ID: "tt2", Season: 3}, {ID: "tt3"}}, nil); n != 2 {
		t.Fatalf("added %d, want 2", n)
	}
	if n := SyncFavs(nil, []string{"tt1", "tt2", "tt3"}); n != 3 {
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
	ToggleFav(Favourite{ID: "tt3", Name: "Liked", Type: "series"})
	ToggleFav(Favourite{ID: "tt2", Name: "Show", Type: "series"})

	got := map[string]Local{}
	for _, l := range LocalTitles() {
		got[l.ID] = l
	}
	if len(got) != 3 {
		t.Fatalf("titles = %+v", got)
	}
	if f := got["tt1"]; f.Pos != 600 || f.Dur != 6000 || f.MovieWatched || f.Fav {
		t.Errorf("film = %+v", f)
	}
	if s := got["tt2"]; !s.Fav || len(s.Watched) != 1 || s.Watched[0] != [2]int{1, 1} || s.Season != 1 || s.Episode != 2 || s.Pos != 100 {
		t.Errorf("show = %+v", s)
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
	if !hist.deleted("kitsu:7 1:1", now) || hist.data.Gone["tt67 1:1"] != 0 {
		t.Errorf("gone = %v", hist.data.Gone)
	}
}

// Kept as the anime, then opened again by its imdb id: still one title.
func TestImdbOpenGoesToAnime(t *testing.T) {
	freshHist(t)
	AddHistory(HistoryEntry{ID: "tt33", Type: "series", Name: "A", Source: "show", VideoID: "tt33:1:1", Season: 1, Episode: 1}, 100)
	AddHistory(HistoryEntry{ID: "kitsu:3", Type: "series", Name: "A", Source: "anime", VideoID: "tt33:1:2", Season: 1, Episode: 2}, 100)
	AddHistory(HistoryEntry{ID: "tt33", Type: "series", Name: "A", Source: "show", VideoID: "tt33:1:3", Season: 1, Episode: 3}, 100)
	SetWatchedByEpisode(HistoryEntry{ID: "tt33", Type: "series", Name: "A", Source: "show", VideoID: "tt33:1:4", Season: 1, Episode: 4}, true)
	SetSeasonWatched(stremio.Meta{ID: "tt33", Name: "A", Type: "series", Source: "show"}, 2, []stremio.Video{{ID: "tt33:2:1", Season: 2, Episode: 1}}, true)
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
