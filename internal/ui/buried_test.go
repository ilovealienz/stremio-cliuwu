package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// An answer that comes while another screen is on top goes to that one, so
// each screen asks again when you come back rather than loading forever.
func TestLoadsSurviveAnotherScreen(t *testing.T) {
	show := stremio.Meta{ID: "tt200", Type: "series", Name: "A Show"}
	for name, c := range map[string]struct {
		open func() screen
		want string
	}{
		"catalog": {func() screen { return newCatalogScreen(stremio.CatalogsOfKind(ctx.addons, "movie")[0]) }, "Short"},
		"search":  {func() screen { return newSearchScreen("film") }, "Short"},
		"seasons": {func() screen { return newSeasonScreen(show, noSeason) }, "season 2"},
		"files": {func() screen {
			return newFileListScreen(stremio.Meta{ID: "lib1", Type: "other", Name: "A Pack", Base: "https://smoke.test"})
		}, "S01E03"},
		"subs":   {func() screen { return newSubsScreen("x", stremio.SubsQuery{MediaType: "movie", VideoID: "tt100"}, nil) }, "English"},
		"addons": {func() screen { return newAddonsScreen() }, "smoke.test"},
	} {
		t.Run(name, func(t *testing.T) {
			r := smokeApp(t, 100, 30)
			stremio.ClearCaches()
			release := make(chan struct{})
			fast := stremio.HTTPClient.Transport
			stremio.HTTPClient.Transport = slow{release}
			r.do(push(c.open()), 0)
			r.keys("?")
			close(release)
			r.settle()
			stremio.HTTPClient.Transport = fast
			if strings.Contains(r.view(), c.want) {
				t.Fatal("not under the key list")
			}
			r.keys("esc")
			r.waitView(c.want)
		})
	}
}

// Episodes answer from memory, too fast to bury with a slow addon.
func TestEpisodesSurviveAnotherScreen(t *testing.T) {
	r := smokeApp(t, 100, 30)
	vs := []stremio.Video{{ID: "tt200:1:1", Season: 1, Episode: 1, Title: "First"}}
	s := newEpisodeScreen(stremio.Meta{ID: "tt200", Type: "series"}, stremio.SeriesMeta{Videos: vs}, 1)
	s.SetSize(100, 20)
	r.a.stack = append(r.a.stack, s)
	r.keys("?", "esc")
	r.waitView("First")
}

// A page that was loading when you opened a title still arrives, and doesn't
// move you off the row you're on.
func TestLoadMoreSurvivesOpeningATitle(t *testing.T) {
	r := smokeApp(t, 100, 30)
	r.keys("m")
	r.waitView("Short")
	s := r.a.top().(*catalogScreen)
	s.metas = s.metas[:1]
	s.hasMore = true
	s.loadPage(1) // never answers
	s.rebuild()
	r.keys("?", "esc")
	r.waitView("Short")
	if s.loadingMore || s.list.Selected() != 0 {
		t.Fatalf("loadingMore %v, on row %d", s.loadingMore, s.list.Selected())
	}
}

// Picking a genre shows it loading, not the empty list it replaces.
func TestGenreSwitchShowsLoading(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	s := newCatalogScreen(stremio.CatalogRef{Name: "Top", Genres: []string{"Drama"}})
	s.Update(catalogPageMsg{id: s.id, metas: []stremio.Meta{{ID: "tt1", Name: "One"}}})
	var cmd tea.Cmd
	_, cmd = s.Update(genreMsg{"Drama"})
	if cmd == nil || !strings.Contains(s.View(), "loading Top · Drama") {
		t.Fatalf("view: %q", s.View())
	}
}
