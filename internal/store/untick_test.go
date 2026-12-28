package store

import (
	"testing"

	"stremio-cliuwu/internal/stremio"
)

// A tick taken back leaves continue watching where it was.
func TestUntickLeavesContinueWatching(t *testing.T) {
	tempData(t)
	show := stremio.Meta{ID: "tt2", Name: "Show", Type: "series"}
	eps := []stremio.Video{{ID: "tt2:1:1", Season: 1, Episode: 1}, {ID: "tt2:1:2", Season: 1, Episode: 2}}
	ep := func(n int) HistoryEntry {
		return HistoryEntry{ID: "tt2", Name: "Show", Type: "series", Season: 1, Episode: n, VideoID: eps[n-1].ID}
	}
	tick := func(n int) func() { return func() { ToggleWatchedByEpisode(ep(n)) } }
	season := func(on bool) func() { return func() { SetSeasonWatched(show, 1, eps, nil, on) } }
	play := func() {
		AddHistory(ep(1), 0)
		UpdatePosition("tt2:1:1", 300, 1200)
	}

	for _, tc := range []struct {
		name string
		do   []func()
		want string // what w opens
		rows int
	}{
		{"episode", []func(){tick(1), tick(1)}, "tt1", 1},
		{"season", []func(){season(true), season(false)}, "tt1", 1},
		{"episode then season", []func(){tick(1), season(true), season(false)}, "tt1", 1},
		{"one of two", []func(){tick(1), tick(2), tick(2)}, "tt1", 2},
		{"played before", []func(){play, tick(1), tick(1)}, "tt2", 2},
		{"played after the tick", []func(){tick(1), play, tick(1)}, "tt2", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ClearAllHistory()
			t.Cleanup(ClearAllHistory)
			AddHistory(HistoryEntry{ID: "tt1", Name: "Film", Type: "movie", VideoID: "tt1"}, 0)
			UpdatePosition("tt1", 500, 1200)
			for _, f := range tc.do {
				f()
			}
			InvalidateInProgress()
			if c := ContinueTarget(); c == nil || c.Entry.ID != tc.want {
				t.Errorf("continue offers %+v, want %s", c, tc.want)
			}
			if n := len(LoadHistory().Items); n != tc.rows {
				t.Errorf("%d history rows, want %d", n, tc.rows)
			}
		})
	}
}

// Played on another device since the tick: that row stays after an untick.
func TestUntickKeepsAccountRow(t *testing.T) {
	tempData(t)
	ClearAllHistory()
	t.Cleanup(ClearAllHistory)
	e := HistoryEntry{ID: "tt2", Name: "Show", Type: "series", Season: 1, Episode: 1, VideoID: "tt2:1:1"}
	SetWatchedByEpisode(e, true)
	hist.mu.Lock()
	hist.insertRecent(recentEntry{ShowID: "tt2", Season: 1, Episode: 1, VideoID: "tt2:1:1", At: hist.data.Recent[0].At + 5})
	hist.mu.Unlock()
	SetWatchedByEpisode(e, false)
	if n := len(LoadHistory().Items); n != 1 {
		t.Errorf("%d history rows, want 1", n)
	}
}
