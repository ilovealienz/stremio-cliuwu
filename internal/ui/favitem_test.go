package ui

import (
	"strings"
	"testing"

	"stremio-cliuwu/internal/store"
)

func TestFavouriteNamesTheEpisodeSeen(t *testing.T) {
	seen := []store.HistoryEntry{{ID: "tt72", Type: "series", Season: 1, Episode: 2, Watched: true}}
	if got := stripANSI(FavItem(store.Favourite{ID: "tt72", Type: "series"}, seen).Badge); !strings.Contains(got, "S01E02 ✓") {
		t.Errorf("%q", got)
	}
}
