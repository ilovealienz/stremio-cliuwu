package ui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// A first start without mpv has to say both things.
func TestGreeting(t *testing.T) {
	both := greeting(true, false)
	if !both.isErr || !strings.Contains(both.text, "mpv") || !strings.Contains(both.text, "addons") {
		t.Errorf("first start without mpv: %+v", both)
	}
	if m := greeting(true, true); m.isErr || strings.Contains(m.text, "mpv") {
		t.Errorf("first start: %+v", m)
	}
	if m := greeting(false, true); m.text != "" {
		t.Errorf("later start: %+v", m)
	}
}

func TestNoStreamAddonYet(t *testing.T) {
	catalog := stremio.Addon{Manifest: stremio.Manifest{Name: "Cinemeta", Resources: []any{"catalog", "meta"}}}
	useCtx(t, &appCtx{addons: []stremio.Addon{catalog}})
	if m := noStreams(); !strings.Contains(m, "add one") {
		t.Errorf("no stream addon: %q", m)
	}
	ctx.addons = []stremio.Addon{catalog, {Err: errors.New("down")}}
	if m := noStreams(); strings.Contains(m, "add one") {
		t.Errorf("one that is down may have streams: %q", m)
	}
	ctx.addons = []stremio.Addon{catalog, {Manifest: stremio.Manifest{Resources: []any{"stream"}}}}
	if m := noStreams(); strings.Contains(m, "add one") {
		t.Errorf("has a stream addon: %q", m)
	}
}

func TestTextOnLightTheme(t *testing.T) {
	profile, dark := lipgloss.ColorProfile(), lipgloss.HasDarkBackground()
	t.Cleanup(func() { lipgloss.SetColorProfile(profile); lipgloss.SetHasDarkBackground(dark) })
	lipgloss.SetColorProfile(termenv.ANSI256)
	for _, st := range []lipgloss.Style{stTitle, stSelected} {
		lipgloss.SetHasDarkBackground(false)
		if out := st.Render("x"); strings.Contains(out, "97m") {
			t.Errorf("white on a light theme: %q", out)
		}
		lipgloss.SetHasDarkBackground(true)
		if out := st.Render("x"); !strings.Contains(out, "97m") {
			t.Errorf("not white on a dark theme: %q", out)
		}
	}
}

func TestQRWithoutColours(t *testing.T) {
	old := lipgloss.ColorProfile()
	t.Cleanup(func() { lipgloss.SetColorProfile(old) })
	lipgloss.SetColorProfile(termenv.Ascii)
	for i, l := range strings.Split(qrBlock("https://link.stremio.com/AB12"), "\n") {
		if !strings.HasPrefix(l, "\x1b[30;47m") {
			t.Fatalf("line %d isn't black on white: %q", i, l)
		}
	}
}

// The link and code stay readable in a small window, and a QR code that
// doesn't fit isn't half drawn.
func TestSignInSmallWindow(t *testing.T) {
	const link = "https://link.stremio.com/AB12"
	s := newAccountScreen()
	s.link, s.qr = &account.Link{Code: "AB12", URL: link}, qrBlock(link)
	for _, c := range []struct {
		w, h int
		qr   bool
	}{{120, 30, true}, {80, 18, true}, {80, 17, true}, {80, 12, false}, {45, 14, false}, {45, 30, true}, {28, 40, false}} {
		s.SetSize(c.w, c.h)
		out := stripANSI(s.View())
		lines := strings.Split(out, "\n")
		if !strings.Contains(out, "approve AB12") && !strings.Contains(strings.Join(strings.Fields(out), " "), "approve AB12") {
			t.Errorf("%dx%d: no code to approve", c.w, c.h)
		}
		if got := strings.Contains(out, "█"); got != c.qr {
			t.Errorf("%dx%d: qr code %v, want %v", c.w, c.h, got, c.qr)
		}
		for _, l := range lines {
			if lipgloss.Width(l) > c.w && !strings.Contains(l, "waiting") {
				t.Errorf("%dx%d: cut off: %q", c.w, c.h, l)
			}
		}
	}
}

func TestNoColour(t *testing.T) {
	old := noColour
	t.Cleanup(func() { noColour = old })
	row := bold(hi("E01")) + " " + yell("4K") + " " + grey("x") + " \x1b[30;47m█"
	if noColour = false; dropColour(row) != row {
		t.Error("colours lost without NO_COLOR")
	}
	noColour = true
	if out := dropColour(row); strings.Contains(out, "[9") || !strings.Contains(out, cBold) || !strings.Contains(out, "30;47") {
		t.Errorf("%q", out)
	}
}

func TestWordsNamedLikeKeys(t *testing.T) {
	r := smokeApp(t, 100, 30)
	got := ""
	r.send(pushMsg{newPrompt("search", "", "", func(v string) tea.Cmd { got = v; return nil })})
	for _, w := range []string{"up", "right", "esc", "home", "enter"} {
		r.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(w)})
	}
	r.keys("enter")
	if got != "uprighteschomeenter" {
		t.Errorf("typed %q", got)
	}
}

// Accounts can hold titles without a name.
func TestNamelessRows(t *testing.T) {
	for _, it := range []Item{FavItem(store.Favourite{ID: "tt1"}, nil), HistoryItem(store.HistoryEntry{ID: "tt1"}), ShowHistoryItem(store.ShowSummary{ID: "tt1"})} {
		if !strings.Contains(stripANSI(it.Label), "tt1") {
			t.Errorf("nothing to tell the title by: %q", stripANSI(it.Label))
		}
	}
}
