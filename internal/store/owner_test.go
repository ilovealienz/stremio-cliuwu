package store

import (
	"strings"
	"testing"
)

// Sign-out takes only what the account holds: not a title it can't look up,
// nor a season favourite, which never goes up.
func TestDropAccountKeepsWhatNeverWentUp(t *testing.T) {
	SetOwner("acc")
	defer SetOwner("")
	synced := func(id string) bool { return strings.HasPrefix(id, "tt") }
	AddHistory(HistoryEntry{ID: "yt:local1", Name: "Local", Type: "series", Season: 1, Episode: 1, VideoID: "yt:local1:1:1"}, 0)
	AddHistory(HistoryEntry{ID: "tt0998", Name: "Film", Type: "movie", VideoID: "tt0998"}, 0)
	ToggleFav(Favourite{ID: "tt0999", Name: "S", Type: "series", Season: 3})
	if n := AccountTitles("acc", synced); n != 1 {
		t.Errorf("%d titles counted, want the film", n)
	}
	DropAccount("acc", synced)
	if h := LoadHistory().Items; len(h) != 1 || h[0].ID != "yt:local1" {
		t.Errorf("history left: %v", h)
	}
	if len(LoadFavs().Items) != 1 {
		t.Error("season favourite removed")
	}
}
