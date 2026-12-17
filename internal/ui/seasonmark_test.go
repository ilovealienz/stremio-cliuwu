package ui

import (
	"fmt"
	"slices"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/account"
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
