package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Some seasons start on episode 0.
func TestEpisodeZeroIsAnEpisode(t *testing.T) {
	smokeApp(t, 100, 30)
	t.Cleanup(func() { store.ClearShow("tt70") })
	before := store.HistoryStats()
	v := []stremio.Video{{ID: "tt70:1:0", Season: 1, Title: "Prologue"}, {ID: "tt70:1:1", Season: 1, Episode: 1}}
	e := store.HistoryEntry{ID: "tt70", Name: "Show", Type: "series", Season: 1, VideoID: v[0].ID, EpTitle: "Prologue", Watched: true}

	if got := stripANSI(HistoryItem(e).Label); !strings.Contains(got, "S01E00  Prologue") {
		t.Errorf("history row %q", got)
	}
	if got := entryLabel(e); got != "Show S01E00" {
		t.Errorf("label %q", got)
	}
	store.SetWatchedByEpisode(e, true)
	if st := store.HistoryStats(); st.Films != before.Films || st.Episodes != before.Episodes+1 || st.Shows != before.Shows+1 {
		t.Errorf("counted as %+v", st)
	}

	// Resuming it goes on to its streams.
	s := resumeScreen(e).(*seasonScreen)
	_, cmd := s.Update(seriesMetaMsg{id: s.id, sm: stremio.SeriesMeta{Videos: v}, seasons: []int{1}})
	es := pushedBy(t, cmd).(*episodeScreen)
	_, cmd = es.Update(episodesMsg{id: es.id, eps: v})
	if ss, ok := pushedBy(t, cmd).(*streamScreen); !ok || ss.target.VideoID != v[0].ID {
		t.Error("didn't open the episode's streams")
	}
}

func pushedBy(t *testing.T, cmd tea.Cmd) screen {
	t.Helper()
	if cmd == nil {
		t.Fatal("nothing opened")
	}
	m, ok := cmd().(pushMsg)
	if !ok {
		t.Fatal("nothing opened")
	}
	return m.s
}
