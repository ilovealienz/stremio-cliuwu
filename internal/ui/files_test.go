package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// A library file left part way through is the one history opens on, and it
// offers to carry on.
func TestLibraryFileResumes(t *testing.T) {
	store.ClearAllHistory()
	t.Cleanup(func() { store.ClearAllHistory() })
	cfg := store.Config{AutoResume: true}
	useCtx(t, &appCtx{cfg: &cfg})

	m := stremio.Meta{ID: "lib-resume", Type: "other", Name: "Pack"}
	videos := []FileVideo{{ID: "v1", Title: "Pack/S1/a.mkv"}, {ID: "v2", Title: "Pack/S1/b.mkv"},
		{ID: "v3", Title: "Pack/S2/c.mkv"}, {ID: "v4", Title: "Pack/S2/d.mkv"}}
	for i := range videos {
		videos[i].Streams = []stremio.Stream{{URL: "https://x/" + videos[i].ID}}
	}
	open := func(s screen) *fileListScreen {
		f := s.(*fileListScreen)
		f.SetSize(100, 30)
		f.Update(filesMsg{id: f.id, videos: videos})
		return f
	}

	store.AddHistory(open(newFileListScreen(m)).request(3).Entry, 100)
	store.UpdatePosition("v4", 600, 1400)
	e := store.LoadHistory().Items[0]
	for _, id := range []string{"v4", ""} { // the account can sync a file by its number alone
		e.VideoID = id
		s := open(resumeScreen(e))
		if r := s.rows[s.list.Selected()]; r.dir || r.idx != 3 {
			t.Errorf("id %q: opened on %+v", id, r)
		}
	}

	s := open(resumeScreen(e))
	msg, ok := s.play(3)().(pushMsg)
	if !ok {
		t.Fatal("played without asking")
	}
	if q := msg.s.(*confirmScreen).message; !strings.Contains(q, "d.mkv from 10:00") {
		t.Errorf("asked %q", q)
	}
	if _, ok := s.play(0)().(pushMsg); ok {
		t.Error("asked about a file never played")
	}
	store.UpdatePosition("v4", 1400, 1400)
	if _, ok := s.play(3)().(pushMsg); ok {
		t.Error("asked about a finished file")
	}
}

// Links that arrive under another screen are asked for again by the next D.
func TestFileLinksAskedAgain(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{DownloadDir: t.TempDir()}})
	s := newFileListScreen(stremio.Meta{ID: "lib", Type: "other"})
	s.Update(filesMsg{id: s.id, videos: []FileVideo{{ID: "v1", Title: "a.mkv"}}})
	s.queue([]int{0}) // its answer is lost
	s.resume()
	if _, ok := s.queue([]int{0})().(tea.BatchMsg); !ok {
		t.Error("not asked again")
	}
}
