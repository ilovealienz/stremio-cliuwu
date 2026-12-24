package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/store"
)

// The folder line above the list doesn't push its last row or the filter off.
func TestDownloadsFitTheScreen(t *testing.T) {
	cfg := store.Config{DownloadDir: t.TempDir()}
	useCtx(t, &appCtx{cfg: &cfg, downloader: download.New()})
	s := newDownloadsScreen()
	s.SetSize(60, 6)
	items := make([]Item, 20)
	for i := range items {
		items[i] = Item{Label: fmt.Sprintf("file %d", i)}
	}
	s.list.SetItems(items)
	if n := strings.Count(s.View(), "\n") + 1; n != 6 {
		t.Fatalf("%d lines in 6", n)
	}
	s.list.Update(key("/"))
	if n := strings.Count(s.View(), "\n") + 1; n != 6 {
		t.Fatalf("%d lines in 6 while filtering", n)
	}
}

// D on a finished download takes it off the list and keeps its file.
func TestRemoveFinishedKeepsFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "a.mkv", time.Time{}, strings.NewReader(strings.Repeat("x", 4096)))
	}))
	t.Cleanup(srv.Close)
	cfg := store.Config{DownloadDir: t.TempDir()}
	useCtx(t, &appCtx{cfg: &cfg, downloader: download.New()})
	path := filepath.Join(cfg.DownloadDir, "a.mkv")
	ctx.downloader.Add("a", srv.URL+"/a.mkv", path, download.Source{})
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if d := ctx.downloader.Snapshot(); len(d) == 1 && d[0].State == download.Done {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("not finished: %+v", ctx.downloader.Snapshot())
		}
	}
	s := newDownloadsScreen()
	s.SetSize(80, 20)
	s.rebuild()
	_, cmd := s.Update(key("D"))
	if msg := collect(cmd); !strings.Contains(msg, "removed a from the list") {
		t.Errorf("said %q", msg)
	}
	if len(ctx.downloader.Snapshot()) != 0 {
		t.Error("still listed")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("file gone: %v", err)
	}
}

// collect runs cmd and joins the toasts it gives.
func collect(cmd tea.Cmd) string {
	if cmd == nil {
		return ""
	}
	switch m := cmd().(type) {
	case tea.BatchMsg:
		var out []string
		for _, c := range m {
			out = append(out, collect(c))
		}
		return strings.Join(out, " ")
	case toastMsg:
		return m.text
	}
	return ""
}
