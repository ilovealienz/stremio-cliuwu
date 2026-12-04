package ui

import (
	"strings"
	"testing"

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
