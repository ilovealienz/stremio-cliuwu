package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"rsc.io/qr"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/store"
)

// The drawn code must hold the same modules as the encoder's, or phones
// can't read it.
func TestQRBlockMatchesCode(t *testing.T) {
	const link = "https://link.stremio.com/AB12"
	c, _ := qr.Encode(link, qr.L)
	lines := strings.Split(ansi.Strip(qrBlock(link)), "\n")
	n := c.Size + 4
	if len(lines) != (n+1)/2 {
		t.Fatalf("%d lines, want %d", len(lines), (n+1)/2)
	}
	for row, l := range lines {
		cells := []rune(l)
		if len(cells) != n {
			t.Fatalf("line %d is %d wide, want %d", row, len(cells), n)
		}
		for x, r := range cells {
			top := c.Black(x-2, 2*row-2)
			bot := c.Black(x-2, 2*row-1)
			want := map[[2]bool]rune{{true, true}: '█', {true, false}: '▀', {false, true}: '▄', {false, false}: ' '}[[2]bool{top, bot}]
			if r != want {
				t.Fatalf("module %d,%d = %q, want %q", x, row, r, want)
			}
		}
	}
}

// Palette colours follow the terminal theme, which can leave too little
// contrast for a phone to read the code.
func TestQRBlockIsBlackOnWhite(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)
	out := qrBlock("https://link.stremio.com/AB12")
	if !strings.Contains(out, "38;2;0;0;0") || !strings.Contains(out, "48;2;255;255;255") {
		t.Fatalf("not exact black on white: %q", out[:min(len(out), 60)])
	}
}

// An unattended screen makes one fresh code, then stops asking the server.
func TestLinkStopsAfterRenewing(t *testing.T) {
	s := newAccountScreen()
	gone := time.Now().Add(-time.Second)
	s.link = &account.Link{Code: "AB12", Expires: gone}
	if _, cmd := s.Update(linkPollMsg{id: s.id}); cmd == nil || s.renewed != 1 {
		t.Fatalf("first expiry: cmd=%v renewed=%d", cmd != nil, s.renewed)
	}
	s.link = &account.Link{Code: "CD34", Expires: gone}
	if _, cmd := s.Update(linkPollMsg{id: s.id}); cmd != nil || s.link != nil || !s.stale {
		t.Fatalf("second expiry kept going: cmd=%v link=%v", cmd != nil, s.link)
	}
}

// Signed in, settings itself has sync now and sign out; signed out, sign in.
func TestAccountRowsInSettings(t *testing.T) {
	cfg := store.Config{}
	cfg.SetDefaults()
	useCtx(t, &appCtx{cfg: &cfg})
	labels := func(s *settingsScreen) (out []string) {
		for _, r := range s.rows {
			out = append(out, r.label)
		}
		return out
	}
	row := func(s *settingsScreen, label string) settingRow {
		for _, r := range s.rows {
			if r.label == label {
				return r
			}
		}
		t.Fatalf("no %q row: %v", label, labels(s))
		return settingRow{}
	}

	s := newSettingsScreen()
	if l := labels(s); !slices.Contains(l, "sign in") || slices.Contains(l, "sync now") || slices.Contains(l, "sign out") {
		t.Fatalf("signed out: %v", l)
	}

	account.SignIn(account.Session{Key: "k", Email: "a@b.c", Linked: true})
	t.Cleanup(func() { account.SignOut(false); syncing.Store(false) })
	s = newSettingsScreen()
	s.SetSize(120, 40)
	if slices.Contains(labels(s), "sign in") {
		t.Fatal("signed in, still offers sign in")
	}
	if row(s, "sign out").act() == nil {
		t.Fatal("sign out did nothing")
	}
	if row(s, "sync now").act() == nil {
		t.Fatal("sync now did nothing")
	}
	if !strings.Contains(ansi.Strip(s.View()), "syncing") {
		t.Error("no sign it's syncing")
	}
	if row(s, "sync now").act() != nil {
		t.Error("a second sync started while one runs")
	}

	// Signed out from further down: the cursor lands on sign in.
	s.list.Focus(len(s.rows) - 1)
	account.SignOut(false)
	s.rebuild()
	if i := s.list.Selected(); s.rows[i].label != "sign in" {
		t.Errorf("cursor on %q after signing out", s.rows[i].label)
	}
}

// Sign out is the last account row, and the cursor stays on its row when the
// profile ones appear or go.
func TestAccountRowOrder(t *testing.T) {
	cfg := store.Config{}
	cfg.SetDefaults()
	useCtx(t, &appCtx{cfg: &cfg})
	t.Cleanup(func() { account.SignOut(false) })
	check := func(s *settingsScreen, want ...string) {
		t.Helper()
		var got []string
		for _, r := range s.rows[1:] {
			if r.act == nil {
				break
			}
			got = append(got, r.label)
		}
		if !slices.Equal(got, want) {
			t.Errorf("rows %q, want %q", got, want)
		}
	}
	one := []string{"account", "sync now", "auto sync", "history deletes", "anime on stremio", "anime titles", "sign out"}
	more := []string{"account", "sync now", "auto sync", "switch profile", "ask who's watching",
		"history deletes", "anime on stremio", "anime titles", "sign out"}

	account.SignOut(false)
	check(newSettingsScreen(), "sign in", "auto sync", "history deletes", "anime on stremio", "anime titles")

	plain := account.Session{Key: "k", Email: "a@b.c", Linked: true}
	profile := account.Session{Key: "k", Email: "a@b.c", Profile: "deez", Linked: true}
	for _, c := range []struct {
		from, to account.Session
		rows     []string
	}{{plain, profile, more}, {profile, plain, one}} {
		for _, label := range one {
			account.SignIn(c.from)
			s := newSettingsScreen()
			s.SetSize(120, 40)
			s.list.Focus(slices.IndexFunc(s.rows, func(r settingRow) bool { return r.label == label }))
			account.SignIn(c.to)
			s.rebuild()
			check(s, c.rows...)
			if on := s.rows[s.list.Selected()].label; on != label {
				t.Errorf("cursor went from %q to %q", label, on)
			}
		}
	}
}

// A code arriving while help covers the screen still reaches it.
func TestLinkReachesCoveredScreen(t *testing.T) {
	s := newAccountScreen()
	s.id = 7
	a := &app{stack: []screen{&menuScreen{}, s, &menuScreen{}}}
	a.Update(linkMsg{id: 7, link: account.Link{Code: "AB12", URL: "https://link.stremio.com/AB12", Expires: time.Now().Add(time.Minute)}})
	if s.link == nil || s.link.Code != "AB12" {
		t.Fatal("the code went to the screen on top")
	}
}
