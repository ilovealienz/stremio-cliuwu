package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
)

func key(k string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)} }

// The account choice can't be taken until its wait is over.
func TestPickWaits(t *testing.T) {
	var got []int
	p := newPick("t", "q",
		pickOption{label: "a", do: func() tea.Cmd { got = append(got, 1); return nil }},
		pickOption{label: "b", wait: 5 * time.Second, do: func() tea.Cmd { got = append(got, 2); return nil }})
	if p.Init() == nil {
		t.Error("no tick to count down")
	}
	if _, cmd := p.Update(key("2")); cmd != nil {
		t.Fatal("took the locked choice at once")
	}
	p.opened = p.opened.Add(-5 * time.Second)
	if _, cmd := p.Update(key("2")); cmd != nil {
		t.Fatal("taken by a key held through the wait")
	}
	p.early = p.early.Add(-freshPress)
	if _, cmd := p.Update(key("2")); cmd == nil {
		t.Fatal("still locked after the wait")
	}
	if p.Init() != nil {
		t.Error("still ticking with nothing locked")
	}
	if len(got) != 1 || got[0] != 2 {
		t.Errorf("ran %v", got)
	}
}

func TestHistoryDeleteFollowsSetting(t *testing.T) {
	cfg := store.Config{}
	ctx = &appCtx{cfg: &cfg}
	s := &historyScreen{}
	var local, remote int
	l := func() tea.Cmd { local++; return nil }
	r := func() { remote++ }

	s.remove("t", "q", false, l, r) // signed out: local only, no question
	if local != 1 || remote != 0 {
		t.Fatalf("signed out: local %d remote %d", local, remote)
	}

	if err := account.SignIn(account.Session{Key: "k", Email: "a@b.c", Linked: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { account.SignOut(false) })

	cfg.AccountDeletes = "always"
	c := s.remove("t", "q", false, l, r)().(pushMsg).s.(*confirmScreen)
	if local != 1 || remote != 0 || !c.defaultNo {
		t.Fatalf("always didn't ask: local %d remote %d", local, remote)
	}
	c.Update(key("d"))
	c.Update(key("y"))
	if local != 2 || remote != 1 {
		t.Fatalf("always: local %d remote %d", local, remote)
	}
	cfg.AccountDeletes = "never"
	s.remove("t", "q", false, l, r)
	if local != 3 || remote != 1 {
		t.Fatalf("never: local %d remote %d", local, remote)
	}
	cfg.AccountDeletes = ""
	msg := s.remove("t", "q", false, l, r)()
	pm, ok := msg.(pushMsg)
	if !ok {
		t.Fatalf("ask didn't ask: %T", msg)
	}
	p := pm.s.(*pickScreen)
	if _, cmd := p.Update(key("2")); cmd != nil || p.opts[1].wait != accountWait || p.opts[0].wait != 0 {
		t.Fatal("deleting on the account didn't wait")
	}
	p.opts[1].do()
	if local != 4 || remote != 2 {
		t.Fatalf("ask, both: local %d remote %d", local, remote)
	}
}

func TestRemoveTitleQuestion(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	for _, c := range []struct {
		typ  string
		n    int
		want string
	}{{"other", 0, "remove Pack?"}, {"series", 3, "remove Pack and everything watched of it?"}, {"movie", 1, "remove Pack?"}} {
		s := newHistoryScreen()
		s.grouped, s.shows = true, []store.ShowSummary{{Name: "Pack", Type: c.typ, Episodes: c.n}}
		s.list.SetItems([]Item{{Label: "Pack"}})
		_, cmd := s.Update(key("d"))
		if got := cmd().(pushMsg).s.(*confirmScreen).message; got != c.want {
			t.Errorf("%s, %d: %q", c.typ, c.n, got)
		}
	}
}

func TestUploadOffer(t *testing.T) {
	msg := askUpload(make([]store.Local, 2), account.Current().Key)()
	c, ok := msg.(pushMsg).s.(*confirmScreen)
	if !ok || c.yesLabel != "upload" || c.onNo != nil || !strings.Contains(c.message, "(2 titles)") {
		t.Fatalf("offer = %+v", msg)
	}
}

// Titles the Stremio apps can't look up aren't offered for upload.
func TestFirstSyncCountsSyncable(t *testing.T) {
	store.ClearAllHistory()
	store.AddHistory(store.HistoryEntry{ID: "tt7001", Type: "movie", Name: "A", VideoID: "tt7001"}, 100)
	store.AddHistory(store.HistoryEntry{ID: "myaddon:9", Type: "movie", Name: "B", VideoID: "myaddon:9"}, 100)
	m, ok := firstSync()().(uploadAskMsg)
	if !ok || len(m.titles) != 1 || m.titles[0].ID != "tt7001" {
		t.Fatalf("offered %+v", m.titles)
	}
}

func TestEntryLabel(t *testing.T) {
	if l := entryLabel(store.HistoryEntry{Name: "Film", VideoID: "tt0032599"}); l != "Film" {
		t.Errorf("film = %q", l)
	}
	if l := entryLabel(store.HistoryEntry{Name: "Show", Season: 1, Episode: 2, VideoID: "tt1:1:2"}); l != "Show S01E02" {
		t.Errorf("episode = %q", l)
	}
}

// Rows added above the cursor, by a sync or the next episode, don't move it
// onto another title.
func TestCursorStaysOnItsTitle(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{HistoryMax: 100}})
	store.ClearAllHistory()
	add := func(id string) {
		store.AddHistory(store.HistoryEntry{ID: id, Type: "movie", Name: id, VideoID: id}, 100)
		store.UpdatePosition(id, 5000, 6000)
		store.ToggleFav(store.Favourite{ID: id, Type: "movie", Name: id})
	}
	t.Cleanup(func() {
		store.ClearAllHistory()
		for _, f := range store.LoadFavs().Items {
			store.RemoveFav(f)
		}
	})
	add("tt8001")
	add("tt8002")
	h, g, f := newHistoryScreen(), newHistoryScreen(), newFavsScreen()
	g.grouped = true
	g.rebuild()
	at := func() [3]string {
		return [3]string{h.entries[h.list.Selected()].ID, g.shows[g.list.Selected()].ID, f.favs[f.list.Selected()].ID}
	}
	was := at()
	add("tt8003")
	h.Update(player.StateMsg{})
	g.rebuild()
	f.rebuild()
	if now := at(); now != was {
		t.Fatalf("moved from %v to %v", was, now)
	}
}

// A held d stops at the question, so it can't empty the account's Library.
func TestFavouriteRemovalAsks(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	favs := []store.Favourite{{ID: "tt8101", Type: "movie", Name: "A"}, {ID: "tt8102", Type: "series", Name: "B"}, {ID: "tt8102", Type: "series", Name: "B", Season: 2}}
	for _, f := range favs {
		store.ToggleFav(f)
	}
	t.Cleanup(func() {
		for _, f := range favs {
			store.RemoveFav(f)
		}
	})
	account.SetManual(true) // nothing to send it to, signing out included
	t.Cleanup(func() { account.SetManual(false) })
	if err := account.SignIn(account.Session{Key: "k", Email: "a@b.c", Linked: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { account.SignOut(false) })

	s := newFavsScreen()
	_, cmd := s.Update(key("d"))
	c, ok := cmd().(pushMsg)
	if !ok || len(store.LoadFavs().Items) != 3 || account.Waiting() != 0 {
		t.Fatalf("removed without asking: %d left", len(store.LoadFavs().Items))
	}
	c.s.Update(key("d"))
	c.s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(store.LoadFavs().Items) != 3 {
		t.Fatal("d or enter took it off")
	}
	c.s.Update(key("y"))
	if left := store.LoadFavs().Items; len(left) != 2 || left[0].ID != "tt8102" || account.Waiting() != 1 {
		t.Fatalf("after y: %+v, %d waiting", left, account.Waiting())
	}
	s.list.Focus(1)
	s.Update(key("d")) // a season is only kept here
	if left := store.LoadFavs().Items; len(left) != 1 || left[0].Season != 0 || account.Waiting() != 1 {
		t.Fatalf("season: %+v, %d waiting", left, account.Waiting())
	}
}
