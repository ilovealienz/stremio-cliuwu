package ui

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/update"
)

// With update checks off, settings never asks github, and an answer to one
// that was already on its way doesn't show.
func TestUpdateChecksOff(t *testing.T) {
	cfg := store.Config{}
	cfg.SetDefaults()
	if !cfg.UpdateChecks {
		t.Fatal("update checks off by default")
	}
	cfg.UpdateChecks = false
	useCtx(t, &appCtx{cfg: &cfg})

	s := newSettingsScreen()
	s.SetSize(100, 40)
	if s.Init() != nil {
		t.Fatal("asked github with update checks off")
	}
	s.Update(update.CheckedMsg{Info: update.Info{State: update.Available, Latest: "v9.9.9"}})
	if strings.Contains(s.View(), "v9.9.9") {
		t.Fatal("showed a check's answer with update checks off")
	}

	cfg.UpdateChecks = true
	s.Update(update.CheckedMsg{Info: update.Info{State: update.Available, Latest: "v9.9.9"}})
	if !strings.Contains(s.View(), "v9.9.9") {
		t.Fatal("didn't show the answer with update checks on")
	}
}

// u starts one update at a time, even across a reopened settings screen.
func TestSettingsUpdateKey(t *testing.T) {
	cfg := store.Config{}
	cfg.SetDefaults()
	useCtx(t, &appCtx{cfg: &cfg})
	t.Cleanup(func() { installing = false })
	u := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("u")}

	s := newSettingsScreen()
	s.SetSize(100, 40)
	if _, cmd := s.Update(u); cmd != nil {
		t.Fatal("u did something with no update available")
	}
	s.Update(update.CheckedMsg{Info: update.Info{State: update.Available, Latest: "v9.9.9"}})
	if !strings.Contains(s.Footer(), "update") {
		t.Fatal("footer doesn't offer u")
	}
	if _, cmd := s.Update(u); cmd == nil || !installing {
		t.Fatal("u didn't start the update")
	}
	if strings.Contains(s.Footer(), "update") {
		t.Fatal("footer still offers u while updating")
	}

	again := newSettingsScreen()
	again.SetSize(100, 40)
	again.Update(update.CheckedMsg{Info: update.Info{State: update.Available, Latest: "v9.9.9"}})
	if _, cmd := again.Update(u); cmd != nil {
		t.Fatal("started a second update")
	}

	done := installedMsg{tag: "v9.9.9"}
	installedToast(done)
	s.Update(done)
	if installing {
		t.Fatal("still marked as updating")
	}
	if v := s.View(); !strings.Contains(v, "v9.9.9 installed") || !strings.Contains(v, "restart") {
		t.Fatal("doesn't say it's installed")
	}

	// A failure leaves u available to try again.
	installing = true
	failed := installedMsg{err: errors.New("no")}
	installedToast(failed)
	again.Update(failed)
	if _, cmd := again.Update(u); cmd == nil {
		t.Fatal("can't retry after a failure")
	}
}

// A download location typed without a leading / is one folder, wherever the
// app is started next.
func TestDownloadLocationIsAbsolute(t *testing.T) {
	saved, was := *store.Cfg, store.CfgNow()
	t.Cleanup(func() { *store.Cfg = saved; store.UseConfig(was) })
	cfg := store.Config{}
	cfg.SetDefaults()
	useCtx(t, &appCtx{cfg: &cfg, player: player.New(cfg)})
	s := newSettingsScreen()
	i := slices.IndexFunc(s.rows, func(r settingRow) bool { return r.label == "download location" })
	set := func(v string) string {
		p := s.rows[i].act()().(pushMsg).s.(*promptScreen)
		p.onDone(v)
		return cfg.DownloadDir
	}
	wd, _ := os.Getwd()
	if got := set("vids/x"); got != filepath.Join(wd, "vids", "x") {
		t.Errorf("saved %q", got)
	}
	if got := set(""); got != "" {
		t.Errorf("cleared to %q", got)
	}
}

// submit types v into the prompt that the setting called label opens.
func submit(t *testing.T, s *settingsScreen, label, v string) toastMsg {
	t.Helper()
	i := slices.IndexFunc(s.rows, func(r settingRow) bool { return r.label == label })
	if i < 0 {
		t.Fatalf("no setting %q", label)
	}
	p := s.rows[i].act()().(pushMsg).s.(*promptScreen)
	var out toastMsg
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch m := cmd().(type) {
		case tea.BatchMsg:
			for _, c := range m {
				run(c)
			}
		case toastMsg:
			out = m
		}
	}
	run(p.onDone(v))
	return out
}

func TestUnknownAccentRefused(t *testing.T) {
	cfg := store.Config{}
	cfg.SetDefaults()
	cfg.Accent = "teal"
	useCtx(t, &appCtx{cfg: &cfg, player: player.New(cfg)})
	t.Cleanup(func() { applyAccent("") })
	s := newSettingsScreen()

	for _, v := range []string{"zzz", "#ff88", "#gggggg", "999", "-1"} {
		if m := submit(t, s, "accent colour", v); !m.isErr || cfg.Accent != "teal" {
			t.Errorf("%q: %+v, accent %q", v, m, cfg.Accent)
		}
	}
	for _, v := range []string{"Orange", "#F80", "#ff8800", "208", ""} {
		if m := submit(t, s, "accent colour", v); m.isErr || cfg.Accent != v {
			t.Errorf("%q: %+v, accent %q", v, m, cfg.Accent)
		}
	}
}
