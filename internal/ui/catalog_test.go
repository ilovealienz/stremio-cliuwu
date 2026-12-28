package ui

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

func TestFailedLoadMoreCanBeRetried(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	s := newCatalogScreen(stremio.CatalogRef{Name: "Top"})
	s.Update(catalogPageMsg{id: s.id, metas: []stremio.Meta{{ID: "tt1", Name: "One"}}, hasMore: true})
	s.loadPage(1)
	s.Update(catalogPageMsg{id: s.id, err: errors.New("timeout")})
	if s.loadingMore {
		t.Fatal("a failed page left loadingMore set")
	}
	for _, it := range s.list.items {
		if strings.Contains(it.Label, "loading…") {
			t.Fatal("row still says loading…")
		}
	}
}

// An addon that ignores skip sends the first page again. Nothing new means
// there's nothing more, rather than a load more row that never loads any.
func TestSamePageAgainEndsPaging(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	s := newCatalogScreen(stremio.CatalogRef{Name: "Top"})
	page := []stremio.Meta{{ID: "tt1", Name: "One"}, {ID: "tt2", Name: "Two"}}
	s.Update(catalogPageMsg{id: s.id, metas: page, hasMore: true})
	if !s.hasMore {
		t.Fatal("no load more after the first page")
	}
	s.loadPage(2)
	s.Update(catalogPageMsg{id: s.id, metas: page, hasMore: true})
	if s.hasMore || len(s.metas) != 2 {
		t.Fatalf("hasMore %v with %d titles", s.hasMore, len(s.metas))
	}
}

func TestGenrePickerLeftWithoutChoosing(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	s := newCatalogScreen(stremio.CatalogRef{Name: "Top", NeedsGenre: true, Genres: []string{"Drama"}})
	s.Init()
	if !strings.Contains(s.View(), "needs a genre") {
		t.Fatalf("view: %q", s.View())
	}
	s.w = 45
	if w := lipgloss.Width(s.View()); w > s.w {
		t.Errorf("%d wide in a window of %d", w, s.w)
	}
}

// useCtx swaps in a test context and puts the old one back afterwards.
func useCtx(t *testing.T, c *appCtx) {
	saved := ctx
	t.Cleanup(func() { ctx = saved })
	ctx = c
}

// Addons edited while the launch load is still running: the slower launch
// result mustn't replace the reload's.
func TestLaunchAddonsDontOverwriteReload(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}, loading: true})
	a := newApp(&catalogScreen{})
	a.Update(reloadAddonsMsg{})
	newer := []stremio.Addon{{TransportURL: "https://new.example/manifest.json"}}
	a.Update(addonsReloadedMsg{gen: a.reloadGen, addons: newer})
	a.Update(addonsReadyMsg{Addons: []stremio.Addon{{TransportURL: "https://old.example/manifest.json"}}})
	if len(ctx.addons) != 1 || ctx.addons[0].TransportURL != newer[0].TransportURL {
		t.Fatalf("launch load replaced the reload: %v", ctx.addons)
	}
	if ctx.loading {
		t.Fatal("still marked loading")
	}
}

// A reload begun while the launch load runs: until it is done the launch's
// addons are used, or what waited for them finds nothing.
func TestLaunchAddonsUsedDuringReload(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}, loading: true})
	a := newApp(&catalogScreen{})
	a.Update(reloadAddonsMsg{})
	a.Update(addonsReadyMsg{Addons: []stremio.Addon{{TransportURL: "https://old.example/manifest.json"}}})
	if len(ctx.addons) != 1 {
		t.Fatal("no addons until the reload is done")
	}
	newer := []stremio.Addon{{TransportURL: "https://new.example/manifest.json"}}
	a.Update(addonsReloadedMsg{gen: a.reloadGen, addons: newer})
	if ctx.addons[0].TransportURL != newer[0].TransportURL {
		t.Error("the reload didn't replace them")
	}
}

// A genre that loads with nothing in it is empty, whatever the last one said.
func TestEmptyGenreAfterAFailedOne(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	s := newCatalogScreen(stremio.CatalogRef{Name: "Top", Genres: []string{"Drama"}})
	s.Update(catalogPageMsg{id: s.id, err: errors.New("timeout")})
	s.setGenre("Drama")
	s.Update(catalogPageMsg{id: s.id})
	if s.list.Empty != "empty catalog" {
		t.Errorf("says %q", s.list.Empty)
	}
}
