//go:build !windows

package player

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
)

// fakeMpv puts a script called mpv on an otherwise empty PATH.
func fakeMpv(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mpv"), []byte("#!/bin/sh\n"+script+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
}

// The saved path is gone, but mpv is installed somewhere else.
func TestMpvMoved(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	fakeMpv(t, "echo > "+ran)
	p := New(store.Config{MpvPath: "/nonexistent/mpv"})
	if _, err := p.spawn(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the other mpv to run", 5*time.Second, func() bool { _, err := os.Stat(ran); return err == nil })
}

// An mpv that can't run says so at once, rather than after the whole wait.
func TestMpvBroken(t *testing.T) {
	fakeMpv(t, "exit 127")
	start := time.Now()
	err := New(store.Config{MpvPath: "mpv"}).connect()
	if err == nil || !strings.Contains(err.Error(), "closed right away") {
		t.Errorf("got %v", err)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("took %v", d)
	}
}
