package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCorruptFileIsMovedAside(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
	var told []string
	OnQuarantine(func(name string) { told = append(told, name) })
	defer OnQuarantine(nil)

	path := favsFile()
	os.MkdirAll(filepath.Dir(path), 0755)
	os.WriteFile(path, []byte(`{"items": [ oops`), 0644)

	if fl := LoadFavs(); len(fl.Items) != 0 {
		t.Fatal("expected an empty list")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("corrupt file left in place for the next save to overwrite")
	}
	if len(told) != 1 || !strings.HasPrefix(told[0], filepath.Base(path)+".corrupt-") {
		t.Fatalf("told %v", told)
	}
	moved, _ := os.ReadFile(filepath.Join(filepath.Dir(path), told[0]))
	if string(moved) != `{"items": [ oops` {
		t.Fatal("moved copy lost its contents")
	}
	// A missing file is not corrupt.
	LoadFavs()
	if len(told) != 1 {
		t.Fatal("missing file reported as corrupt")
	}
}

// A field of the wrong type isn't corruption: the rest of the file loads.
func TestTypeMismatchKeepsTheRest(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
	saved := CfgNow()
	defer UseConfig(saved) // LoadConfig replaces the snapshot
	path := CfgFile()
	os.MkdirAll(filepath.Dir(path), 0755)
	os.WriteFile(path, []byte(`{"mpv_path": "/opt/mpv", "posters": "yes"}`), 0644)

	c := LoadConfig()
	if c.MpvPath != "/opt/mpv" {
		t.Fatalf("mpv_path lost: %q", c.MpvPath)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("file moved aside over one mistyped field")
	}
}

// A file that can't be read, or isn't an object at all, is kept rather than
// saved over.
func TestUnreadableFilesAreMovedAside(t *testing.T) {
	for name, make := range map[string]func(path string){
		"unreadable": func(p string) { os.Mkdir(p, 0700) }, // root can read any file, but not a folder
		"a list":     func(p string) { os.WriteFile(p, []byte(`[{"url":"https://a.b/manifest.json"}]`), 0600) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
				t.Setenv(v, dir)
			}
			var told []string
			OnQuarantine(func(name string) { told = append(told, name) })
			defer OnQuarantine(nil)

			os.MkdirAll(filepath.Dir(AddonsFile()), 0700)
			make(AddonsFile())
			LoadAddonRefs()
			if _, err := os.Stat(AddonsFile()); !os.IsNotExist(err) || len(told) != 1 {
				t.Fatalf("addons left in place, told %v", told)
			}

			saved := hist
			defer func() { hist = saved }()
			hist = &historyStore{}
			make(histFile())
			LoadHistory()
			if _, err := os.Stat(histFile()); !os.IsNotExist(err) || len(told) != 2 {
				t.Fatalf("history left in place, told %v", told)
			}
		})
	}
}

// Windows editors save with a byte order mark.
func TestByteOrderMark(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
	os.MkdirAll(filepath.Dir(AddonsFile()), 0700)
	os.WriteFile(AddonsFile(), []byte("\ufeff"+`{"items":[{"url":"https://a.b/manifest.json"}]}`), 0600)
	if n := len(LoadAddonRefs().Items); n != 1 {
		t.Fatalf("%d addons", n)
	}
}

// A read refused only for a moment leaves the file where it is.
func TestBriefReadErrorIsNotCorruption(t *testing.T) {
	dir := t.TempDir()
	path, ready := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	if err := os.Symlink(path, path); err != nil { // a loop, which can't be read
		t.Skip(err)
	}
	if _, err := os.ReadFile(path); errors.Is(err, os.ErrNotExist) {
		t.Skip("a loop reads as a missing file here")
	}
	os.WriteFile(ready, []byte("{}"), 0600)
	go func() {
		time.Sleep(30 * time.Millisecond)
		os.Rename(ready, path)
	}()
	b, err := ReadFile(path)
	if err != nil || string(b) != "{}" {
		t.Fatalf("%q %v", b, err)
	}
	if left, _ := filepath.Glob(path + ".corrupt-*"); len(left) > 0 {
		t.Fatal("moved aside")
	}
}

// A file another program has open at launch isn't saved over: what was in it
// is moved aside first.
func TestHeldFileIsNotSavedOver(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
	saved := hist
	defer func() { hist = saved }()
	hist = &historyStore{}

	const old = `{"version":2,"shows":{"tt1":{"name":"Old","type":"movie","eps":{"0:0":{"w":true,"t":1}}}}}`
	os.MkdirAll(filepath.Dir(histFile()), 0700)
	os.WriteFile(histFile(), []byte(old), 0600)
	release := hold(t, histFile())
	defer release()
	LoadHistory()
	AddHistory(HistoryEntry{ID: "tt2", Name: "New", Type: "movie", VideoID: "tt2"}, 100)
	if FlushHistory() == nil {
		t.Error("saved over a file that is still held")
	}
	release()
	if err := FlushHistory(); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(histFile() + ".corrupt-*")
	if len(left) != 1 {
		t.Fatalf("kept %v", left)
	}
	if b, _ := os.ReadFile(left[0]); string(b) != old {
		t.Errorf("kept %q", b)
	}
	if b, _ := os.ReadFile(histFile()); !strings.Contains(string(b), "tt2") {
		t.Errorf("saved %q", b)
	}
}
