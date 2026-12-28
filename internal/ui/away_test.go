package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
)

// The menu catches up when the terminal gets focus, or at the first key after
// a while: hours have gone by with nothing drawing it again.
func TestMenuCatchesUpAfterAway(t *testing.T) {
	for _, c := range []struct {
		name string
		msg  tea.Msg
		idle time.Duration
		want bool
	}{
		{"focus", tea.FocusMsg{}, 0, true},
		{"key after hours", key("down"), 6 * time.Hour, true},
		{"key while in use", key("down"), time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			smokeApp(t, 100, 40)
			store.ClearAllHistory()
			ctx.loading = false
			s := newMenuScreen()
			a := newApp(s)
			a.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
			store.AddHistory(store.HistoryEntry{ID: "tt8201", Type: "movie", Name: "Seen Elsewhere", VideoID: "tt8201"}, 100)
			store.UpdatePosition("tt8201", 1000, 6000)
			lastInput.Store(time.Now().Add(-c.idle).UnixNano())
			a.Update(c.msg)
			if got := strings.Contains(a.View(), "Seen Elsewhere"); got != c.want {
				t.Errorf("caught up = %v, want %v", got, c.want)
			}
		})
	}
}
