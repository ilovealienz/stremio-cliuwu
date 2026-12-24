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
