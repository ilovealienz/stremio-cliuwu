package store

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/stremio"
)

func tempData(t testing.TB) {
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
}

func urls(al stremio.AddonList) []string {
	var out []string
	for _, it := range al.Items {
		s := it.URL
		if it.Disabled {
			s += " (off)"
		}
		out = append(out, s)
	}
	return out
}

func TestAddonRefEditing(t *testing.T) {
	tempData(t)
	a, err := AddAddonRef("stremio://a.example/manifest.json")
	if err != nil || a != "https://a.example/manifest.json" {
		t.Fatalf("add: %q %v", a, err)
	}
	if _, err := AddAddonRef("https://a.example/manifest.json"); err == nil {
		t.Fatal("duplicate added")
	}
	if _, err := AddAddonRef("not a url at all"); err == nil {
		t.Fatal("junk added")
	}
	AddAddonRef("https://b.example/manifest.json")
	AddAddonRef("https://c.example/manifest.json")

	if got := MoveAddonRef(2, -1); got != 1 {
		t.Fatalf("move returned %d", got)
	}
	if got := MoveAddonRef(0, -1); got != 0 {
		t.Fatalf("move past the top returned %d", got)
	}
	ToggleAddonRef(0)
	RemoveAddonRef(2)
	RemoveAddonRef(9) // out of range: no-op
	ToggleAddonRef(-1)

	want := []string{"https://a.example/manifest.json (off)", "https://c.example/manifest.json"}
	got := urls(LoadAddonRefs())
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("refs = %v", got)
	}
	// Windows has no Unix modes to check.
	if fi, err := os.Stat(AddonsFile()); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0600 {
		t.Fatalf("addons.json should be 0600 (it can hold debrid keys): %v %v", fi.Mode(), err)
	}
}

func TestFavourites(t *testing.T) {
	tempData(t)
	show := Favourite{ID: "tt1", Name: "Show", Type: "series"}
	s3 := Favourite{ID: "tt1", Name: "Show", Type: "series", Season: 3}
	if !ToggleFav(show) || !ToggleFav(s3) {
		t.Fatal("not favourited")
	}
	if fl := LoadFavs(); len(fl.Items) != 2 || fl.Items[0].Added == "" {
		t.Fatalf("favs = %+v", fl.Items)
	}
	// Unfavouriting the season leaves the show.
	if ToggleFav(s3) {
		t.Fatal("toggle didn't remove")
	}
	if fl := LoadFavs(); len(fl.Items) != 1 || fl.Items[0].Season != 0 {
		t.Fatalf("favs = %+v", fl.Items)
	}
	RemoveFav(s3)
	if len(LoadFavs().Items) != 1 {
		t.Fatal("removed the show for its season")
	}
	RemoveFav(show)
	if len(LoadFavs().Items) != 0 {
		t.Fatal("not removed")
	}
}

func TestExpandPath(t *testing.T) {
	home, _ := os.UserHomeDir()
	t.Setenv("MEDIA", "/srv/media")
	cases := map[string]string{
		`"/opt/my mpv/mpv"`: "/opt/my mpv/mpv",
		"":                  "",
		"  ~  ":             home,
		"~/Videos":          filepath.Join(home, "Videos"),
		"$MEDIA/films/":     "/srv/media/films",
		"/a/../b/./c":       "/b/c",
		"relative/dir//x":   "relative/dir/x",
	}
	if runtime.GOOS == "windows" {
		cases["%MEDIA%/films"] = "/srv/media/films"
	}
	for in, want := range cases {
		// Compared with forward slashes: Clean gives backslashes on Windows.
		if got := ExpandPath(in); filepath.ToSlash(got) != filepath.ToSlash(want) {
			t.Errorf("ExpandPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSingleEpisodeWatched(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()

	e := HistoryEntry{ID: "tt3", Name: "Show", Type: "series", Season: 1, Episode: 4, VideoID: "tt3:1:4"}
	if !ToggleWatchedByEpisode(e) {
		t.Fatal("toggle didn't mark watched")
	}
	if _, _, w := GetPosition("tt3:1:4"); !w {
		t.Fatal("not watched by video id")
	}
	// Marking one episode by hand is a history row, unlike bulk marking.
	if h := LoadHistory(); len(h.Items) != 1 || h.Items[0].Episode != 4 {
		t.Fatalf("history = %+v", h.Items)
	}
	if ToggleWatchedByEpisode(e) {
		t.Fatal("toggle didn't unmark")
	}
	if p, _, w := GetPositionByEpisode("tt3", 1, 4); w || p != 0 {
		t.Fatalf("unmarked: pos %v watched %v", p, w)
	}
	// Unmarking something never recorded creates nothing.
	SetWatchedByEpisode(HistoryEntry{ID: "tt4", Season: 1, Episode: 1}, false)
	if len(EpisodeStates("tt4")) != 0 {
		t.Fatal("unmark created a record")
	}
}

func TestHistoryShowsAndClear(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()

	a := stremio.Meta{ID: "tta", Name: "Alpha", Type: "series"}
	b := stremio.Meta{ID: "ttb", Name: "Beta", Type: "series"}
	SetSeasonWatched(a, 1, []stremio.Video{{ID: "tta:1:1", Episode: 1}, {ID: "tta:1:2", Episode: 2}}, nil, true)
	hist.data.Shows["tta"].SeenAt = 100
	SetSeasonWatched(b, 1, []stremio.Video{{ID: "ttb:1:1", Episode: 1}}, nil, true)
	hist.data.Shows["ttb"].SeenAt = 200
	AddHistory(HistoryEntry{ID: "ttc", Name: "Opened only", Type: "movie"}, 0) // no progress: not a show you've watched

	shows := HistoryShows()
	if len(shows) != 2 || shows[0].ID != "ttb" || shows[1].Episodes != 2 {
		t.Fatalf("shows = %+v", shows)
	}
	if st := HistoryStats(); st.Episodes != 3 || st.Shows != 2 {
		t.Fatalf("stats = %+v", st)
	}

	ClearShow("tta")
	if len(EpisodeStates("tta")) != 0 || len(HistoryShows()) != 1 {
		t.Fatal("ClearShow left state behind")
	}
	for _, e := range LoadHistory().Items {
		if e.ID == "tta" {
			t.Fatal("ClearShow left a history row")
		}
	}

	ClearAllHistory()
	if len(LoadHistory().Items) != 0 || len(HistoryShows()) != 0 {
		t.Fatal("ClearAllHistory left entries")
	}
	if _, _, w := GetPosition("ttb:1:1"); w {
		t.Fatal("ClearAllHistory left watched state")
	}
}

// The history list stops at the configured length; watched state doesn't.
func TestRecentLimit(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	saved := CfgNow()
	defer UseConfig(saved)
	c := saved
	c.HistoryMax = 3
	UseConfig(c)

	for i := 1; i <= 5; i++ {
		SetWatchedByEpisode(HistoryEntry{ID: "tt7", Name: "S", Type: "series", Season: 1, Episode: i}, true)
	}
	if h := LoadHistory(); len(h.Items) != 3 || h.Items[0].Episode != 5 {
		t.Fatalf("history = %+v", h.Items)
	}
	if len(EpisodeStates("tt7")) != 5 {
		t.Fatal("watched state trimmed with the list")
	}
}

func TestContinue(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	watched := func(e HistoryEntry) {
		AddHistory(e, 300)
		UpdatePosition(e.VideoID, 1440, 1440)
	}
	show := HistoryEntry{Name: "Show", ID: "tt9", Type: "series", Season: 1, EpisodeTotal: 12}

	// Mid-season: the next episode, with the season's count.
	e := show
	e.Episode, e.VideoID, e.NextVideoID, e.NextSeason, e.NextEpisode = 5, "tt9:1:5", "tt9:1:6", 1, 6
	watched(e)
	InvalidateInProgress()
	c := ContinueTarget()
	if c == nil || !c.NextUp || c.Entry.VideoID != "tt9:1:6" || c.Total != 12 || c.LastLabel != "S01E05" {
		t.Fatalf("next up: %+v", c)
	}
	if l := ContinueList(5); len(l) != 1 || l[0].Entry.VideoID != "tt9:1:6" {
		t.Fatalf("list: %+v", l)
	}

	// Started it, on another day: resume, not announce.
	hist.data.Shows["tt9"].Eps[epKey(1, 6)] = &epState{P: 300, D: 1440}
	InvalidateInProgress()
	if c := ContinueTarget(); c == nil || c.NextUp || c.Position != 300 {
		t.Fatalf("started next: %+v", c)
	}

	// Season finale: season 2 starts, and season 1's count isn't its count.
	e = show
	e.Episode, e.VideoID, e.NextVideoID, e.NextSeason, e.NextEpisode = 12, "tt9:1:12", "tt9:2:1", 2, 1
	watched(e)
	InvalidateInProgress()
	c = ContinueTarget()
	if c == nil || c.Entry.VideoID != "tt9:2:1" || c.Total != 0 || c.Entry.EpisodeTotal != 0 {
		t.Fatalf("next season: %+v", c)
	}
	if l := ContinueList(5); len(l) != 1 || l[0].Total != 0 {
		t.Fatalf("list next season: %+v", l)
	}

	// Seen that too: nothing to continue.
	watched(HistoryEntry{Name: "Show", ID: "tt9", Type: "series", Season: 2, Episode: 1, VideoID: "tt9:2:1"})
	InvalidateInProgress()
	if c := ContinueTarget(); c != nil {
		t.Fatalf("nothing left, got %+v", c)
	}
}

// Removing an addon takes its url, key and all, out of the saved files. The
// titles and what was watched stay, as do other addons' urls.
func TestRemovedAddonLeavesNoKey(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	const gone, kept = "https://a.example/SECRET", "https://b.example/OTHER?k=1"
	AddAddonRef(gone + "/manifest.json")
	AddAddonRef("https://b.example/OTHER/manifest.json?k=1")
	for id, base := range map[string]string{"lib1": gone, "lib2": kept} {
		ToggleFav(Favourite{ID: id, Name: id, Type: "other", Base: base})
		AddHistory(HistoryEntry{ID: id, Name: id, Type: "other", VideoID: id + "f", Episode: 1, Base: base}, 100)
	}
	RemoveAddonRef(0)
	FlushHistory()

	for _, f := range []string{favsFile(), histFile(), AddonsFile()} {
		b, err := os.ReadFile(f)
		if err != nil || strings.Contains(string(b), "SECRET") || !strings.Contains(string(b), "OTHER") {
			t.Errorf("%s: %v\n%s", filepath.Base(f), err, b)
		}
	}
	if n := len(LoadFavs().Items); n != 2 {
		t.Errorf("%d favourites left", n)
	}
	if n := len(LoadHistory().Items); n != 2 {
		t.Errorf("%d history rows left", n)
	}
}

// An app left open offers the next episode once it airs.
func TestContinueAirsWhileOpen(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	AddHistory(HistoryEntry{
		Name: "Show", ID: "tt9", Type: "series", Season: 1, Episode: 5, VideoID: "tt9:1:5",
		NextVideoID: "tt9:1:6", NextSeason: 1, NextEpisode: 6,
		NextReleased: time.Now().Add(300 * time.Millisecond).UTC().Format(time.RFC3339Nano),
	}, 300)
	UpdatePosition("tt9:1:5", 1440, 1440)
	InvalidateInProgress()
	if c := ContinueTarget(); c == nil || c.Airing == "" {
		t.Fatalf("before it airs: %+v", c)
	}
	time.Sleep(400 * time.Millisecond)
	if c := ContinueTarget(); c == nil || c.Airing != "" {
		t.Fatalf("after it aired: %+v", c)
	}
}

// Finishing a film, or a show with nothing after it, goes back to the show
// that was next up before.
func TestContinueAfterAFilm(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	add := func(e HistoryEntry, pos float64) {
		AddHistory(e, 300)
		UpdatePosition(e.VideoID, pos, 1440)
		InvalidateInProgress()
	}
	film := func(id string) HistoryEntry { return HistoryEntry{Name: id, ID: id, Type: "movie", VideoID: id} }
	show := func(id, released string) HistoryEntry {
		return HistoryEntry{
			Name: id, ID: id, Type: "series", Season: 1, Episode: 5, VideoID: id + ":1:5",
			NextVideoID: id + ":1:6", NextSeason: 1, NextEpisode: 6, NextReleased: released,
		}
	}
	want := func(id string) {
		t.Helper()
		if c := ContinueTarget(); c == nil || c.Entry.ID != id {
			t.Fatalf("got %+v, want %s", c, id)
		}
	}

	add(show("soon", time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339)), 1440)
	add(film("f1"), 1440)
	want("soon") // better than nothing

	add(film("half"), 600)
	add(show("out", ""), 1440)
	add(show("soon2", time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339)), 1440)
	add(film("f2"), 1440)
	want("out") // the latest that can be watched now

	SetWatchedByEpisode(HistoryEntry{Name: "out", ID: "out", Type: "series", Season: 1, Episode: 6, VideoID: "out:1:6"}, true)
	add(film("f3"), 1440)
	want("half")
}

// A special watched in the middle of a season doesn't take the show off.
func TestContinueAfterTheLastSpecial(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	watch := func(e HistoryEntry) {
		e.Name, e.ID, e.Type = "S", "tt1", "series"
		SetWatchedByEpisode(e, true)
		InvalidateInProgress()
	}
	watch(HistoryEntry{Season: 3, Episode: 4, VideoID: "tt1:3:4", NextVideoID: "tt1:3:5", NextSeason: 3, NextEpisode: 5})
	watch(HistoryEntry{Season: 0, Episode: 2, VideoID: "tt1:0:2"})
	c, l := ContinueTarget(), ContinueList(5)
	if c == nil || c.Entry.VideoID != "tt1:3:5" || len(l) != 1 || l[0].Entry.VideoID != "tt1:3:5" {
		t.Errorf("after the special: %+v, %+v", c, l)
	}

	// All watched: nothing to go on with.
	watch(HistoryEntry{Season: 3, Episode: 5, VideoID: "tt1:3:5"})
	watch(HistoryEntry{Season: 0, Episode: 2, VideoID: "tt1:0:2"})
	if c, l := ContinueTarget(), ContinueList(5); c != nil || len(l) != 0 {
		t.Errorf("finished: %+v, %+v", c, l)
	}
}

// Episodes seen out of order: the next one is the first not seen yet.
func TestContinueAfterAGapFilled(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	tick := func(ep, of int) {
		e := HistoryEntry{Name: "Show", ID: "tt9", Type: "series", Season: 1, Episode: ep, VideoID: fmt.Sprintf("tt9:1:%d", ep), EpisodeTotal: of}
		if ep < of {
			e.NextVideoID, e.NextSeason, e.NextEpisode = fmt.Sprintf("tt9:1:%d", ep+1), 1, ep+1
		}
		SetWatchedByEpisode(e, true)
		InvalidateInProgress()
	}
	check := func(when, id, last string) {
		t.Helper()
		c, l := ContinueTarget(), ContinueList(5)
		if id == "" {
			if c != nil || len(l) != 0 {
				t.Errorf("%s: %+v %+v", when, c, l)
			}
			return
		}
		if c == nil || c.Entry.VideoID != id || c.LastLabel != last || len(l) != 1 || l[0].Entry.VideoID != id {
			t.Errorf("%s: %+v %+v", when, c, l)
		}
	}
	tick(1, 5)
	tick(3, 5)
	tick(4, 5)
	tick(2, 5)
	check("2 after 3 and 4", "tt9:1:5", "S01E02")
	tick(5, 5)
	tick(1, 5)
	check("1 again after all", "", "")

	// Rows that lead to each other end.
	for i := range hist.data.Recent {
		hist.data.Recent[i].NextVideoID, hist.data.Recent[i].NextSeason, hist.data.Recent[i].NextEpisode = "tt9:1:1", 1, 1
	}
	InvalidateInProgress()
	check("a loop", "", "")
}

// A season ticked whole leads on to the first episode after it not seen yet.
func TestContinueAfterATickedSeason(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	m := stremio.Meta{ID: "tt9", Name: "Show", Type: "series"}
	by, all := map[int][]stremio.Video{}, []stremio.Video{}
	for _, season := range []int{3, 0, 2, 1} { // no order to count on
		for ep := 1; ep <= 2; ep++ {
			v := stremio.Video{ID: fmt.Sprintf("tt9:%d:%d", season, ep), Season: season, Episode: ep}
			if season == 3 && ep == 2 {
				v.Released = "2999-01-01T00:00:00.000Z"
			}
			by[season], all = append(by[season], v), append(all, v)
		}
	}
	for _, c := range []struct {
		season       int
		next, airing string
	}{{0, "", ""}, {2, "tt9:3:1", ""}, {1, "tt9:3:1", ""}, {3, "tt9:3:2", "2999-01-01T00:00:00.000Z"}} {
		SetSeasonWatched(m, c.season, by[c.season], all, true)
		InvalidateInProgress()
		got := ContinueTarget()
		if c.next == "" {
			if got != nil {
				t.Errorf("season %d: %+v", c.season, got)
			}
			continue
		}
		if got == nil || got.Entry.VideoID != c.next || got.Airing != c.airing {
			t.Errorf("season %d: %+v", c.season, got)
		}
	}
}

// An episode missed in a ticked season, watched later, leads past the rest.
func TestContinueAfterOneMissedInATickedSeason(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	m := stremio.Meta{ID: "tt9", Name: "Show", Type: "series"}
	by, all := map[int][]stremio.Video{}, []stremio.Video{}
	for season := 1; season <= 3; season++ {
		for ep := 1; ep <= 4; ep++ {
			v := stremio.Video{ID: fmt.Sprintf("tt9:%d:%d", season, ep), Season: season, Episode: ep}
			by[season], all = append(by[season], v), append(all, v)
		}
	}
	tick := func(season, ep, nextSeason, nextEp int, on bool) {
		SetWatchedByEpisode(HistoryEntry{Name: "Show", ID: "tt9", Type: "series", Season: season, Episode: ep, VideoID: fmt.Sprintf("tt9:%d:%d", season, ep),
			NextVideoID: fmt.Sprintf("tt9:%d:%d", nextSeason, nextEp), NextSeason: nextSeason, NextEpisode: nextEp}, on)
	}
	check := func(when string, season, ep int) {
		t.Helper()
		InvalidateInProgress()
		c, l := ContinueTarget(), ContinueList(5)
		if c == nil || c.Entry.Season != season || c.Entry.Episode != ep || len(l) != 1 || l[0].Entry.Season != season || l[0].Entry.Episode != ep {
			t.Errorf("%s: %+v %+v", when, c, l)
		}
	}
	SetSeasonWatched(m, 1, by[1], all, true)
	tick(1, 2, 1, 3, false)
	tick(1, 2, 1, 3, true)
	check("missed one", 2, 1)

	SetSeasonWatched(m, 2, by[2], all, true)
	tick(1, 4, 2, 1, true)
	check("last again, season 2 ticked", 3, 1)

	tick(2, 3, 2, 4, false)
	check("2:3 unticked", 2, 3)
}

// A ticked season leads past later ones ticked too, until one is unticked.
func TestContinueAfterALaterSeasonUnticked(t *testing.T) {
	tempData(t)
	old := hist
	hist = &historyStore{}
	defer func() { hist = old }()
	m := stremio.Meta{ID: "tt9", Name: "Show", Type: "series"}
	by, all := map[int][]stremio.Video{}, []stremio.Video{}
	for season := 1; season <= 4; season++ {
		for ep := 1; ep <= 3; ep++ {
			v := stremio.Video{ID: fmt.Sprintf("tt9:%d:%d", season, ep), Season: season, Episode: ep}
			by[season], all = append(by[season], v), append(all, v)
		}
	}
	check := func(when string, season, ep int) {
		t.Helper()
		InvalidateInProgress()
		if c := ContinueTarget(); c == nil || c.Entry.Season != season || c.Entry.Episode != ep || c.LastLabel != "S01E03" {
			t.Errorf("%s: %+v", when, c)
		}
	}
	SetSeasonWatched(m, 2, by[2], all, true)
	SetSeasonWatched(m, 3, by[3], all, true)
	SetSeasonWatched(m, 1, by[1], all, true)
	check("all three", 4, 1)
	SetWatchedByEpisode(HistoryEntry{ID: "tt9", Type: "series", Season: 3, Episode: 2, VideoID: "tt9:3:2"}, false)
	check("3:2 unticked", 3, 2)
	SetSeasonWatched(m, 2, by[2], all, false)
	check("season 2 unticked", 2, 1)
}
