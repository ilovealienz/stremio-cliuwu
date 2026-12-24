package ui

import (
	"os"
	"testing"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// TestMain keeps the whole run out of the real config: history writes on a
// timer, which can fire after a test's own temp dir has been put back.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ui-test")
	if err != nil {
		panic(err)
	}
	// The runtime dir holds mpv's socket: no test may reach a real one.
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		os.Setenv(v, dir)
	}
	os.Setenv("APPDATA", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestStreamListReadsResumeFresh(t *testing.T) {
	s := newTestStreamScreen(t)
	s.target.Resume = 42
	if got := s.savedResume(); got != 42 {
		t.Fatalf("nothing in history should keep the list's value, got %v", got)
	}

	e := store.HistoryEntry{Name: "Film", ID: "tt-resume", Type: "movie", VideoID: "tt-resume"}
	store.AddHistory(e, 100)
	s.target.VideoID = "tt-resume"

	store.UpdatePosition("tt-resume", 1800, 7200)
	if got := s.savedResume(); got != 1800 {
		t.Fatalf("stopped at 1800, list offers %v", got)
	}
	store.UpdatePosition("tt-resume", 7190, 7200)
	if got := s.savedResume(); got != 0 {
		t.Fatalf("finished, list offers %v", got)
	}
}

// An episode that has dropped off the recent list is only known by its
// number. A finished one still starts from the beginning.
func TestResumeOfAnOldEpisode(t *testing.T) {
	store.AddHistory(store.HistoryEntry{Name: "Old", ID: "tt-old", Type: "series", Season: 1, Episode: 3, VideoID: "tt-old:1:3"}, 100)
	s := newTestStreamScreen(t)
	s.target = store.StreamTarget{Meta: stremio.Meta{ID: "tt-old"}, MediaType: "series", VideoID: "not in recent",
		Queue: &stremio.EpQueue{Season: 1, Episodes: []stremio.Video{{Season: 1, Episode: 3}}}}

	for _, c := range []struct{ at, want float64 }{{1430, 0}, {700, 700}} {
		store.UpdatePosition("tt-old:1:3", c.at, 1440)
		s.target.Resume = c.at // what the episode list passes in
		if got := s.savedResume(); got != c.want {
			t.Errorf("left at %v: offers %v, want %v", c.at, got, c.want)
		}
	}
}

// A queue without its episodes yet can't be read past its end.
func TestSavedResumeEmptyQueue(t *testing.T) {
	s := newTestStreamScreen(t)
	s.target.VideoID = "tt0000001:1:1"
	s.target.Queue = &stremio.EpQueue{Season: 1}
	s.target.Resume = 7
	if got := s.savedResume(); got != 7 {
		t.Errorf("savedResume = %v, want 7", got)
	}
}
