package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// f among the specials is the whole show's favourite, and says so.
func TestFavouriteFromSpecials(t *testing.T) {
	smokeApp(t, 200, 30)
	show := stremio.Meta{ID: "tt71", Name: "Show", Type: "series"}
	t.Cleanup(func() { store.RemoveFav(store.Favourite{ID: show.ID}) })
	s := newEpisodeScreen(show, stremio.SeriesMeta{}, 0)
	for _, want := range []string{"favourited Show", "removed Show from favourites"} {
		_, cmd := s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
		if got := cmd().(toastMsg).text; got != want {
			t.Errorf("said %q, want %q", got, want)
		}
	}
}
