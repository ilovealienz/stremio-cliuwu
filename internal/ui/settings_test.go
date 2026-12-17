package ui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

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
