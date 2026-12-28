package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/player"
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

// A folder found with the filter opens with its files showing, at the top,
// and going back lands on it.
func TestFilteredFolderOpens(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	st := []stremio.Stream{{URL: "https://x/1"}}
	s := newFileListScreen(stremio.Meta{ID: "lib", Name: "Pack"})
	s.SetSize(100, 30)
	s.Update(filesMsg{id: s.id, videos: []FileVideo{
		{ID: "1", Title: "P/S1/a.mkv", Streams: st}, {ID: "2", Title: "P/S2/b.mkv", Streams: st},
		{ID: "3", Title: "P/S2/c.mkv", Streams: st}, {ID: "4", Title: "P/S2/d.mkv", Streams: st}}})
	for _, k := range []string{"/", "s", "2", "enter", "enter"} {
		s.Update(key(k))
	}
	if i := s.list.Selected(); s.dir != "S2/" || i < 0 || s.rows[i].idx != 1 {
		t.Fatalf("in %q on row %d", s.dir, i)
	}
	s.HandleBack()
	if i := s.list.Selected(); i < 0 || s.rows[i].name != "S2" {
		t.Fatalf("back on row %d of %+v", i, s.rows)
	}
	s.Update(key("enter")) // without a filter
	if i := s.list.Selected(); i < 0 || s.rows[i].idx != 1 {
		t.Fatalf("opened on row %d", i)
	}
}

// A folder picked by its number doesn't leave the number behind: 2 inside is
// the second file, not the twelfth.
func TestFolderPickedByNumber(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	s := newFileListScreen(stremio.Meta{ID: "lib", Name: "Pack"})
	s.SetSize(100, 30)
	videos := []FileVideo{{ID: "x", Title: "P/S2/x.mkv"}}
	for i := range 15 {
		videos = append(videos, FileVideo{ID: fmt.Sprint(i), Title: fmt.Sprintf("P/S1/%02d.mkv", i)})
	}
	s.Update(filesMsg{id: s.id, videos: videos})
	for _, k := range []string{"1", "enter", "2"} {
		s.Update(key(k))
	}
	if i := s.list.Selected(); s.dir != "S1/" || i != 1 {
		t.Fatalf("in %q on row %d", s.dir, i)
	}
}

// Files queued already are skipped: the message names the one that wasn't.
func TestQueuedNamesTheNewFile(t *testing.T) {
	smokeApp(t, 100, 30)
	was := ctx.cfg.DownloadDir
	ctx.cfg.DownloadDir = t.TempDir()
	t.Cleanup(func() { ctx.cfg.DownloadDir = was })
	s := newFileListScreen(stremio.Meta{ID: "lib", Name: "Pack", Type: "other"})
	var videos []FileVideo
	for _, n := range []string{"E01.mkv", "E02.mkv"} {
		videos = append(videos, FileVideo{ID: n, Title: n, Streams: []stremio.Stream{{URL: "http://smoke.test/" + n}}})
	}
	s.Update(filesMsg{id: s.id, videos: videos})
	os.MkdirAll(filepath.Join(ctx.cfg.DownloadDir, "Pack"), 0755)
	os.WriteFile(filepath.Join(ctx.cfg.DownloadDir, "Pack", "E01.mkv"), []byte("x"), 0644)
	if got := s.queue([]int{0, 1})().(toastMsg).text; got != "queued E02.mkv" {
		t.Errorf("says %q", got)
	}
}

// Downloading a pack into one folder gets every file, also those with the same
// name in another folder of it.
func TestFlatPackDownloadsAll(t *testing.T) {
	d := download.New()
	cfg := store.Config{DownloadDir: t.TempDir()}
	useCtx(t, &appCtx{cfg: &cfg, downloader: d})
	saved := store.CfgNow()
	t.Cleanup(func() { store.UseConfig(saved) })
	store.UseConfig(cfg)
	st := []stremio.Stream{{URL: "http://127.0.0.1:1/x"}}
	s := newFileListScreen(stremio.Meta{ID: "lib", Name: "Pack"})
	s.Update(filesMsg{id: s.id, videos: []FileVideo{
		{ID: "1", Title: "P/S1/01.mkv", Streams: st}, {ID: "2", Title: "P/S2/01.mkv", Streams: st}}})
	s.downloadAll()
	if n := len(d.Snapshot()); n != 2 {
		t.Fatalf("%d of 2 files queued", n)
	}
	for end := time.Now().Add(10 * time.Second); d.Pending() > 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
}

// A library file's number is only its place in the pack, not an episode.
func TestLibraryFileHasNoEpisodeNumber(t *testing.T) {
	store.ClearAllHistory()
	t.Cleanup(func() { store.ClearAllHistory() })
	cfg := store.Config{}
	useCtx(t, &appCtx{cfg: &cfg, player: player.New(cfg), downloader: download.New()})

	e := store.HistoryEntry{ID: "lib", Type: "other", Name: "Pack", VideoID: "v12", Episode: 12, EpTitle: "Show S01E03.mkv"}
	store.AddHistory(e, 100)
	store.UpdatePosition("v12", 600, 1400)

	menu := newMenuScreen()
	menu.panel.Toggle()
	menu.SetSize(170, 40)
	history := newHistoryScreen()
	history.SetSize(170, 40)
	for name, v := range map[string]string{"home": menu.View(), "history": history.View()} {
		if v = stripANSI(v); strings.Contains(v, "S00E12") || !strings.Contains(v, "Show S01E03.mkv") {
			t.Errorf("%s:\n%s", name, v)
		}
	}
	if got := entryLabel(e); got != "Show S01E03.mkv" {
		t.Errorf("label %q", got)
	}
}
