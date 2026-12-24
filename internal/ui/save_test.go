package ui

import (
	"os"
	"strings"
	"testing"

	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/store"
)

// A setting that couldn't be written doesn't say it was saved.
func TestSettingsSaySaveFailed(t *testing.T) {
	for _, v := range []string{"XDG_CONFIG_HOME", "APPDATA"} {
		t.Setenv(v, t.TempDir())
	}
	savedCfg := store.CfgNow()
	t.Cleanup(func() { store.UseConfig(savedCfg) })
	cfg := store.Config{}
	cfg.SetDefaults()
	useCtx(t, &appCtx{cfg: &cfg, player: player.New(cfg)})
	s := newSettingsScreen()
	if m := s.save()().(toastMsg); m.isErr {
		t.Fatalf("a good save said %q", m.text)
	}
	os.RemoveAll(store.ConfigDir())
	os.WriteFile(store.ConfigDir(), nil, 0600) // a file where the folder goes
	if m := s.save()().(toastMsg); !m.isErr || !strings.HasPrefix(m.text, "couldn't save config.json: ") || strings.Contains(m.text, store.ConfigDir()) {
		t.Fatalf("a failed save said %q", m.text)
	}
}
