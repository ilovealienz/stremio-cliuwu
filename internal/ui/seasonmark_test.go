package ui

import (
	"fmt"
	"slices"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Both season keys reach the account: the season list's once forgot to.
func TestSeasonMarksReachTheAccount(t *testing.T) {
	var got [][]string
	var on []bool
	accountMark = func(_ account.Track, ids []string, o bool) { got, on = append(got, ids), append(on, o) }
	t.Cleanup(func() { accountMark = account.Mark })

	var vs []stremio.Video
	for e := 1; e <= 3; e++ {
		vs = append(vs, stremio.Video{ID: fmt.Sprintf("tt9:1:%d", e), Season: 1, Episode: e})
	}
	m := stremio.Meta{ID: "tt9", Name: "Show", Type: "series"}
	s := newSeasonScreen(m, noSeason)
	s.SetSize(100, 30)
	s.Update(seriesMetaMsg{id: s.id, sm: stremio.SeriesMeta{Videos: vs}, seasons: []int{1}})
	s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("W")})
	s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("w")})

	want := []string{"tt9:1:1", "tt9:1:2", "tt9:1:3"}
	if len(got) != 2 || !slices.Equal(got[0], want) || !on[0] || on[1] {
		t.Fatalf("marks = %v on = %v", got, on)
	}
}

// Episodes that haven't aired aren't ticked with their season, and don't
// keep it from being unmarked.
func TestSeasonMarkSkipsUnaired(t *testing.T) {
	var got [][]string
	var on []bool
	accountMark = func(_ account.Track, ids []string, o bool) { got, on = append(got, ids), append(on, o) }
	t.Cleanup(func() { accountMark = account.Mark })
	saved := ctx
	t.Cleanup(func() { ctx = saved })
	ctx = &appCtx{cfg: &store.Config{}, player: player.New(store.Config{})}
	day := func(d int) string { return time.Now().AddDate(0, 0, d).UTC().Format(time.RFC3339) }

	vs := []stremio.Video{
		{ID: "tt91:1:1", Season: 1, Episode: 1, Released: day(-14)},
		{ID: "tt91:1:2", Season: 1, Episode: 2, Released: day(-7)},
		{ID: "tt91:1:3", Season: 1, Episode: 3, Released: day(7)},
		{ID: "tt91:2:1", Season: 2, Episode: 1, Released: day(70)},
	}
	m := stremio.Meta{ID: "tt91", Name: "Show", Type: "series"}
	sm := stremio.SeriesMeta{Videos: vs}
	list := newSeasonScreen(m, noSeason)
	list.SetSize(100, 30)
	list.Update(seriesMetaMsg{id: list.id, sm: sm, seasons: []int{1, 2}})
	eps := newEpisodeScreen(m, sm, 1)
	eps.SetSize(100, 30)
	eps.Update(episodesMsg{id: eps.id, eps: vs[:3]})
	for i, s := range []screen{list, eps} {
		got, on = nil, nil
		s.Update(key("W"))
		st := store.EpisodeStates("tt91")
		if !st[[2]int{1, 1}].Watched || !st[[2]int{1, 2}].Watched || st[[2]int{1, 3}].Watched {
			t.Fatalf("screen %d: marked %v", i, st)
		}
		if len(got) != 1 || !slices.Equal(got[0], []string{"tt91:1:1", "tt91:1:2"}) || !on[0] {
			t.Fatalf("screen %d: account got %v %v", i, got, on)
		}
		s.Update(key("W"))
		if st = store.EpisodeStates("tt91"); st[[2]int{1, 1}].Watched || len(on) != 2 || on[1] {
			t.Fatalf("screen %d: not unmarked: %v", i, st)
		}
	}
	got = nil
	newEp := newEpisodeScreen(m, sm, 2)
	newEp.SetSize(100, 30)
	newEp.Update(episodesMsg{id: newEp.id, eps: vs[3:]})
	newEp.Update(key("W"))
	if len(got) != 0 || store.EpisodeStates("tt91")[[2]int{2, 1}].Watched {
		t.Error("a season that hasn't aired was marked")
	}
}

// A show opens on the season you're in, not on its specials.
func TestSeasonListStartsWhereYouAre(t *testing.T) {
	saved := ctx
	t.Cleanup(func() { ctx = saved })
	ctx = &appCtx{cfg: &store.Config{}, player: player.New(store.Config{})}
	savedCfg := store.CfgNow()
	t.Cleanup(func() { store.UseConfig(savedCfg) })
	store.UseConfig(store.Config{HistoryMax: 50})
	m := stremio.Meta{ID: "tt92", Name: "Show", Type: "series"}
	t.Cleanup(func() { store.ClearShow(m.ID) })

	var vs []stremio.Video
	bySeason := map[int][]stremio.Video{}
	for season := range 4 {
		for e := 1; e <= 2; e++ {
			v := stremio.Video{ID: fmt.Sprintf("tt92:%d:%d", season, e), Season: season, Episode: e}
			vs, bySeason[season] = append(vs, v), append(bySeason[season], v)
		}
	}
	want := func(when string, season int, seasons ...int) {
		t.Helper()
		s := newSeasonScreen(m, noSeason)
		s.SetSize(100, 30)
		s.Update(seriesMetaMsg{id: s.id, sm: stremio.SeriesMeta{Videos: vs}, seasons: seasons})
		if got := seasons[s.list.Selected()]; got != season {
			t.Errorf("%s: on season %d, want %d", when, got, season)
		}
	}
	want("never opened", 1, 0, 1, 2, 3)
	want("only specials", 0, 0)
	store.SetSeasonWatched(m, 1, bySeason[1], nil, true)
	want("season 1 watched", 2, 0, 1, 2, 3)

	store.AddHistory(store.HistoryEntry{ID: m.ID, Name: m.Name, Type: "series", Season: 3, Episode: 1, VideoID: "tt92:3:1"}, 100)
	store.UpdatePosition("tt92:3:1", 600, 1440)
	want("part way into season 3", 3, 0, 1, 2, 3)
	for season := range 4 {
		store.SetSeasonWatched(m, season, bySeason[season], nil, true)
	}
	want("all watched", 1, 0, 1, 2, 3)
}

// So does an anime opened by its first part, or by one that is several
// seasons. A later part and the specials open on themselves.
func TestAnimeStartsWhereYouAre(t *testing.T) {
	saved, savedCfg := ctx, store.CfgNow()
	t.Cleanup(func() { ctx = saved; store.UseConfig(savedCfg) })
	ctx = &appCtx{cfg: &store.Config{}, player: player.New(store.Config{})}
	store.UseConfig(store.Config{HistoryMax: 50})
	t.Cleanup(func() { store.ClearShow("tt93"); store.ClearShow("kitsu:933") })

	sm := stremio.SeriesMeta{ID: "tt93"}
	parts := []string{"930", "931", "932", "932", "933"} // by season
	for season, part := range parts {
		sm.Videos = append(sm.Videos, stremio.Video{ID: fmt.Sprintf("tt93:%d:1", season), Season: season, Episode: 1, KitsuID: part, KitsuEpisode: 1})
	}
	want := func(when, id string, season int) {
		t.Helper()
		s := newSeasonScreen(stremio.Meta{ID: id, Name: "Anime", Type: "series", Source: "anime"}, noSeason)
		s.SetSize(100, 30)
		s.Update(seriesMetaMsg{id: s.id, sm: sm, seasons: []int{0, 1, 2, 3, 4}})
		if got := s.list.Selected(); got != season {
			t.Errorf("%s, %s: on season %d, want %d", when, id, got, season)
		}
	}
	in := func(id string, season int) {
		store.AddHistory(store.HistoryEntry{ID: id, Name: "Anime", Type: "series", Season: season, Episode: 1, VideoID: fmt.Sprintf("tt93:%d:1", season)}, 100)
		store.UpdatePosition(fmt.Sprintf("tt93:%d:1", season), 600, 1440)
	}
	want("new", "kitsu:931", 1)
	want("new", "kitsu:932", 2)
	in("tt93", 3)
	want("in season 3", "kitsu:930", 0)
	want("in season 3", "kitsu:931", 3)
	want("in season 3", "kitsu:932", 3)
	want("in season 3", "kitsu:933", 4)
	store.ClearShow("tt93")

	in("kitsu:933", 4) // as it came from the account
	want("in season 4", "tt93", 4)
	want("in season 4", "kitsu:931", 4)
	want("in season 4", "kitsu:932", 2)
}
