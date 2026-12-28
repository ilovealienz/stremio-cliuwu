package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Opened before the addons have loaded, a screen waits for them rather than
// saying there's nothing.
func TestOpenedBeforeAddonsLoad(t *testing.T) {
	for name, c := range map[string]struct {
		open func() screen
		want string
	}{
		"search": {func() screen { return newSearchScreen("film") }, "Short"},
		"seasons": {func() screen {
			return newSeasonScreen(stremio.Meta{ID: "tt200", Type: "series", Name: "A Show"}, noSeason)
		}, "season 2"},
		"streams": {func() screen {
			return newStreamScreen(store.StreamTarget{Meta: stremio.Meta{ID: "tt100", Name: "F"}, MediaType: "movie", VideoID: "tt100", Label: "F"})
		}, "[Smoke]"},
		"files": {func() screen { return newFileListScreen(stremio.Meta{ID: "lib1", Type: "other", Name: "A Pack"}) }, "S01E03"},
	} {
		for _, buried := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				r := smokeApp(t, 100, 30)
				stremio.ClearCaches()
				loaded := ctx.addons
				ctx.addons, ctx.loading = nil, true
				r.do(push(c.open()), 0)
				r.settle()
				if buried {
					r.keys("?")
				}
				r.send(addonsReadyMsg{Addons: loaded})
				if buried {
					r.keys("esc")
				}
				r.waitView(c.want)
			})
		}
	}
}

// Up on the first row goes to the last, also under a section label.
func TestWrapUnderHeader(t *testing.T) {
	l := newList()
	l.SetSize(40, 10)
	l.SetItems([]Item{{Header: true, Label: "a"}, {Label: "one"}, {Label: "two"}, {Label: "three"}})
	l.Update(key("up"))
	if l.Selected() != 3 {
		t.Fatalf("on row %d", l.Selected())
	}
	l.Update(key("down"))
	if l.Selected() != 1 {
		t.Fatalf("back on row %d", l.Selected())
	}
}

// A catalog on a terminal made wider shows the highlighted title.
func TestCatalogInfoAfterWidening(t *testing.T) {
	r := smokeApp(t, 80, 30)
	ctx.cfg.AutoInfo = true
	r.keys("m")
	r.waitView("Short")
	s := r.a.top().(*catalogScreen)
	if s.info.On() {
		t.Fatal("open already")
	}
	r.w, r.h = 160, 40
	r.send(tea.WindowSizeMsg{Width: 160, Height: 40})
	if !s.info.On() || s.info.forID != "tt100" {
		t.Fatalf("open %v, showing %q", s.info.On(), s.info.forID)
	}
}

// Another title's episode name doesn't stand in while this one's loads.
func TestPanelTitleOfAnotherShow(t *testing.T) {
	p := newContinuePanel()
	p.w = 40
	p.epKey, p.epVideo = "other", stremio.Video{Title: "Wrong Name"}
	e := store.HistoryEntry{Name: "Show", ID: "tt1", Type: "series", Season: 1, Episode: 2, VideoID: "tt1:1:2"}
	if out := strings.Join(p.episodeBlock(e, 20), "\n"); strings.Contains(out, "Wrong Name") {
		t.Fatal(out)
	}
}

// Episode 0 of a season ticks and unticks like any other.
func TestEpisodeZero(t *testing.T) {
	eps := []stremio.Video{{ID: "tt-zero:1:0", Season: 1, Episode: 0}, {ID: "tt-zero:1:1", Season: 1, Episode: 1}}
	show := stremio.Meta{ID: "tt-zero", Type: "series", Name: "Zero"}
	smokeApp(t, 80, 24)
	toggleSeason(show, stremio.SeriesMeta{Videos: eps}, 1, eps)
	if st := store.EpisodeStates(show.ID); !st[[2]int{1, 0}].Watched || !st[[2]int{1, 1}].Watched {
		t.Fatalf("after W: %v", st)
	}
	toggleSeason(show, stremio.SeriesMeta{Videos: eps}, 1, eps)
	if st := store.EpisodeStates(show.ID); st[[2]int{1, 0}].Watched || st[[2]int{1, 1}].Watched {
		t.Fatalf("after W again: %v", st)
	}
	if _, ok := resumeScreen(store.HistoryEntry{ID: show.ID, Type: "series", Season: 1, VideoID: "tt-zero:1:0"}).(*seasonScreen); !ok {
		t.Error("resumes as a film")
	}
}

// -sf -a without words asks for them, and still opens the first anime.
func TestSearchPromptKeepsFlags(t *testing.T) {
	r := smokeApp(t, 100, 30)
	r.do(startupCmd(Options{Search: true, First: true, Kind: "anime"}), 0)
	p, ok := r.a.top().(*promptScreen)
	if !ok {
		t.Fatalf("on %T", r.a.top())
	}
	if s := p.onDone("film")().(pushMsg).s.(*searchScreen); !s.autoOpen || s.wantCat != "anime" {
		t.Errorf("first %v, kind %q", s.autoOpen, s.wantCat)
	}
}

// Email and password, then back out of it: no code is on its way.
func TestNoSpinnerAfterEmail(t *testing.T) {
	smokeApp(t, 100, 30)
	s := newAccountScreen()
	s.Init()
	s.Update(key("e"))
	if v := s.View(); strings.Contains(v, "getting a code") {
		t.Fatal(v)
	}
}

// I on an episode opens the show's page, and p isn't offered there.
func TestEpisodeKeys(t *testing.T) {
	smokeApp(t, 100, 30)
	p := newInfoPane()
	p.on = true
	p.ShowEpisode("Show", stremio.Video{ID: "tt200:1:2", Season: 1, Episode: 2})
	if id := p.imdbID(); id != "tt200" {
		t.Errorf("imdb id %q", id)
	}
	p.ShowEpisode("Show", stremio.Video{ID: "kitsu:5:2", Season: 1, Episode: 2})
	if id := p.imdbID(); id != "" {
		t.Errorf("imdb id %q for a kitsu episode", id)
	}
}

// -sf -a with no anime in the results opens nothing of another kind.
func TestSearchFirstOfAKind(t *testing.T) {
	for kind, opens := range map[string]bool{"": true, "movie": true, "anime": false} {
		smokeApp(t, 100, 30)
		s := newSearchScreenWith("film", kind, true)
		s.SetSize(100, 28)
		_, cmd := s.Update(searchMsg{id: s.id, metas: []stremio.Meta{
			{ID: "tt200", Type: "series", Source: "show", Name: "A Show"},
			{ID: "tt100", Type: "movie", Source: "movie", Name: "Film"},
		}})
		var got tea.Msg
		if cmd != nil {
			got = cmd()
		}
		p, pushed := got.(pushMsg)
		if pushed != opens {
			t.Errorf("%q: opened = %v", kind, pushed)
		}
		if _, film := p.s.(*streamScreen); kind == "movie" && !film {
			t.Errorf("movie opened %T", p.s)
		}
		if !opens && len(s.shown) != 2 {
			t.Errorf("%q: %d rows", kind, len(s.shown))
		}
	}
}
