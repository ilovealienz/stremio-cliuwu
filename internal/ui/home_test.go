package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

func TestResumeRowRefitsWhenPanelToggles(t *testing.T) {
	saved := ctx
	t.Cleanup(func() { ctx = saved })
	ctx = &appCtx{cfg: &store.Config{}, player: player.New(store.Config{}), downloader: download.New()}

	e := store.HistoryEntry{Name: "WATAMOTE: No Matter How I Look at It, It's You Guys' Fault I'm Not Popular!",
		ID: "tt-wata", Type: "series", Season: 1, Episode: 1, VideoID: "tt-wata:1:1",
		EpTitle: "Since I'm Not Popular, I'll Change My Image a Bit", EpisodeTotal: 12}
	store.AddHistory(e, 100)
	store.UpdatePosition(e.VideoID, 400, 1440)
	t.Cleanup(func() { store.ClearShow("tt-wata") })

	for _, width := range []int{190, 120, 90} {
		s := newMenuScreen()
		s.SetSize(width, 40) // the panel starts closed: auto-open is off
		for _, open := range []bool{true, false, true} {
			s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("i")})
			if s.panel.On() != open {
				t.Fatalf("panel on = %v", s.panel.On())
			}
			row := strings.Split(s.list.View(), "\n")[1] // under the "resume" header
			if w, max := lipgloss.Width(row), continuePanelLayout(s.w, &s.panel); w > max || !strings.Contains(row, "28%") {
				t.Errorf("width %d, panel %v: resume row %d wide in %d, %q", width, open, w, max, stripANSI(row))
			}
		}
	}
}

// The manifests arrive while the panel's first fetch is running. The fetch
// reads the addons it started with.
func TestPanelFetchWhileAddonsArrive(t *testing.T) {
	smokeApp(t, 80, 24)
	done := make(chan struct{})
	cmd := FetchTargetInfo(store.HistoryEntry{ID: "tt100", Type: "movie", Name: "A Film"})
	go func() { cmd(); close(done) }()
	ctx.addons = append([]stremio.Addon(nil), ctx.addons...)
	<-done
}

// Addons loading adds rows above where the cursor started; it goes back to
// the first, unless you've moved it.
func TestMenuCursorAfterAddonsLoad(t *testing.T) {
	smokeApp(t, 80, 24)
	store.ClearAllHistory()
	loaded := ctx.addons
	for _, moved := range []bool{false, true} {
		ctx.addons, ctx.loading = nil, true
		s := newMenuScreen()
		s.SetSize(80, 20)
		if moved {
			s.Update(key("j"))
		}
		at := s.list.cursor
		ctx.addons, ctx.loading = loaded, false
		s.rebuild()
		s.Update(addonsReadyMsg{Addons: loaded})
		if first := s.entries[s.list.Selected()].key == "m"; first == moved {
			t.Errorf("moved %v: on %q (row %d, was %d)", moved, s.entries[s.list.Selected()].key, s.list.cursor, at)
		}
	}

}

// W before the episodes are in marks nothing and says nothing.
func TestMarkSeasonWhileLoading(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	s := newEpisodeScreen(stremio.Meta{ID: "tt9", Type: "series"}, stremio.SeriesMeta{}, 1)
	if _, cmd := s.Update(key("W")); cmd != nil {
		t.Fatal("marked a season that hadn't loaded")
	}
}

// The summary for what's up next is asked for again if its answer came while
// another screen was open.
func TestPanelSummarySurvivesAnotherScreen(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{AutoInfo: true}, player: player.New(store.Config{}), downloader: download.New()})
	store.AddHistory(store.HistoryEntry{Name: "Film", ID: "tt-panel", Type: "movie", VideoID: "tt-panel"}, 100)
	s := newMenuScreen()
	s.SetSize(140, 40)
	if s.Init() == nil {
		t.Fatal("nothing asked for at the start")
	}
	if s.syncInfo() == nil {
		t.Fatal("not asked again on coming back")
	}
	s.Update(targetInfoMsg{Key: s.fetched})
	if s.syncInfo() != nil {
		t.Fatal("asked again with the answer in")
	}
}

// The continue row turning up after a sync leaves the cursor on your row.
func TestMenuCursorStaysWhenResumeAppears(t *testing.T) {
	smokeApp(t, 100, 40)
	store.ClearAllHistory()
	s := newMenuScreen()
	s.SetSize(100, 40)
	s.Update(key("down"))
	was := s.entries[s.list.Selected()].key
	store.AddHistory(store.HistoryEntry{ID: "tt8101", Type: "movie", Name: "A", VideoID: "tt8101"}, 100)
	store.UpdatePosition("tt8101", 1000, 6000)
	store.InvalidateInProgress()
	s.rebuild()
	if s.resume == nil {
		t.Fatal("no continue row")
	}
	if now := s.entries[s.list.Selected()].key; now != was {
		t.Fatalf("moved from %q to %q", was, now)
	}
}

// ctrl+q twice asks once.
func TestQuitAsksOnce(t *testing.T) {
	r := smokeApp(t, 100, 30)
	r.do(push(newChoice("quit", "stop watching and quit?", "quit", "stay", nil, nil)), 0)
	n := len(r.a.stack)
	cmd, handled := r.a.globalKey(tea.KeyMsg{Type: tea.KeyCtrlQ})
	if cmd != nil || !handled || len(r.a.stack) != n {
		t.Fatalf("cmd %v, handled %v, %d screens", cmd != nil, handled, len(r.a.stack))
	}
}

// One of each reads as one.
func TestPanelWordsForOne(t *testing.T) {
	smokeApp(t, 100, 30)
	p := newContinuePanel()
	p.w = 60
	p.stats = store.Stats{Episodes: 1, Films: 1, Shows: 1}
	if got := stripANSI(strings.Join(p.statsLines(), "")); strings.TrimRight(got, " ") != "1 episode  ·  1 film  ·  1 show" {
		t.Errorf("%q", got)
	}
	s := newMenuScreen()
	s.panel.on = true
	s.panel.actions = make([]panelAction, 1)
	if f := stripANSI(s.Footer()); strings.Contains(f, "1-1") || !strings.Contains(f, "1=resume") {
		t.Errorf("%q", f)
	}
}
