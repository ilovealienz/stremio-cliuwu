package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const AppName = "stremio-cliuwu"

// xdgDir is this app's folder under the XDG base directory env names, or
// under ~/fallback when it's unset. The spec says a relative path is invalid
// and to ignore it. Windows keeps everything in %APPDATA%.
func xdgDir(env, fallback string) string {
	if runtime.GOOS == "windows" {
		if ad := os.Getenv("APPDATA"); ad != "" {
			return filepath.Join(ad, AppName)
		}
	}
	if dir := os.Getenv(env); filepath.IsAbs(dir) {
		return filepath.Join(dir, AppName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "." + AppName
	}
	return filepath.Join(home, fallback, AppName)
}

// ConfigDir holds settings.
func ConfigDir() string { return xdgDir("XDG_CONFIG_HOME", ".config") }

// DataDir holds your addons and favourites. Addon urls carry debrid keys,
// and ~/.config often ends up in a public dotfiles repo.
func DataDir() string { return xdgDir("XDG_DATA_HOME", filepath.Join(".local", "share")) }

// StateDir holds what the app keeps track of: watch history and downloads.
func StateDir() string { return xdgDir("XDG_STATE_HOME", filepath.Join(".local", "state")) }

func CfgFile() string { return filepath.Join(ConfigDir(), "config.json") }

func AddonsFile() string { return filepath.Join(DataDir(), "addons.json") }

// profile is the folder of the open Stremio profile's files, "" for the
// main one's, which are where they were before there were profiles.
var profile atomic.Pointer[string]

func profileDir(base string) string {
	if p := profile.Load(); p != nil && *p != "" {
		return filepath.Join(base, "profiles", *p)
	}
	return base
}

// ProfileState is StateDir for what each profile has its own of.
func ProfileState() string { return profileDir(StateDir()) }

func favsFile() string { return filepath.Join(profileDir(DataDir()), "favourites.json") }

func histFile() string { return filepath.Join(ProfileState(), "history.json") }

func DownloadsFile() string { return filepath.Join(StateDir(), "downloads.json") }

// writeJSON writes v to path as indented JSON with 0600 perms.
//
// 0600 matters more than it looks: addon manifest URLs routinely carry a
// debrid API key in the path (torrentio.strem.fun/torbox=<key>/manifest.json),
// so addons.json is effectively a credentials file.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomic(path, b, 0600)
}

// WriteAtomic writes to a temporary file in the same directory and renames
// over the target.
//
// os.WriteFile truncates in place, so an interrupted write leaves a truncated
// file rather than the previous one. For history that loses what you have
// watched; for addons.json it loses the addon urls, which carry the debrid
// keys and are not recoverable from anywhere else.
func WriteAtomic(path string, b []byte, perm os.FileMode) error {
	err := writeAtomic(path, b, perm)
	saveResult(path, err)
	return err
}

var (
	saveMu       sync.Mutex
	unsaved      = map[string]bool{} // files whose last save failed
	onSaveFailed func(text string)
)

// OnSaveFailed sets f to be told, once per file until it saves again.
func OnSaveFailed(f func(text string)) {
	saveMu.Lock()
	onSaveFailed = f
	saveMu.Unlock()
}

func saveResult(path string, err error) {
	saveMu.Lock()
	defer saveMu.Unlock()
	if err == nil {
		delete(unsaved, path)
		return
	}
	if !unsaved[path] && onSaveFailed != nil {
		onSaveFailed(SaveError(path, err))
	}
	unsaved[path] = true
}

// SaveError says a save failed without the temporary file's long path.
func SaveError(path string, err error) string {
	var pe *os.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		err = pe.Err
	case errors.As(err, &le):
		err = le.Err
	}
	return fmt.Sprintf("couldn't save %s: %v", filepath.Base(path), err)
}

func writeAtomic(path string, b []byte, perm os.FileMode) error {
	os.MkdirAll(filepath.Dir(path), 0700)
	quarantineMu.Lock()
	kept := unread[path]
	quarantineMu.Unlock()
	if kept {
		if err := quarantine(path); err != nil {
			return err // still held: saving now would lose what's in it
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()

	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	// Synced before the rename: a rename is atomic, but on a crash the
	// directory entry can land before the contents do.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}

	if err := os.Chmod(name, perm); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name) // Windows can refuse while something holds the file
		return err
	}
	return nil
}

// ReadHeld reads a file another program may have open for a while.
func ReadHeld(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	// Windows can refuse for a moment while a save replaces the file, and for
	// longer while a virus scan or a backup has it.
	tries := 5
	if runtime.GOOS == "windows" {
		tries = 100
	}
	for i := 0; i < tries && err != nil && !errors.Is(err, os.ErrNotExist); i++ {
		time.Sleep(20 * time.Millisecond)
		b, err = os.ReadFile(path)
	}
	return b, err
}

// ReadFile reads one of our files. One that's there but can't be read, as
// after a run with sudo, is moved aside like a damaged one.
func ReadFile(path string) ([]byte, error) {
	b, err := ReadHeld(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			Quarantine(path)
		}
		return nil, err
	}
	quarantineMu.Lock()
	delete(unread, path)
	quarantineMu.Unlock()
	return bytes.TrimPrefix(b, []byte("\ufeff")), nil // Notepad and PowerShell add one
}

func readJSON(path string, v any) error {
	b, err := ReadFile(path)
	if err != nil {
		return err
	}
	err = json.Unmarshal(b, v)
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" {
		// A field whose type changed between versions: every other field
		// still loaded, so keep them rather than reset the file.
		return nil
	}
	if err != nil {
		Quarantine(path)
	}
	return err
}

var (
	quarantineMu sync.Mutex
	quarantined  []string
	onQuarantine func(name string)
	unread       = map[string]bool{} // couldn't be read or moved aside: still holds what was saved
)

// Quarantine moves a file that won't parse aside, so the next save doesn't
// overwrite the only copy with an empty one.
func Quarantine(path string) { quarantine(path) }

func quarantine(path string) error {
	moved := fmt.Sprintf("%s.corrupt-%d", path, time.Now().Unix())
	err := os.Rename(path, moved)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
		moved = ""
	}
	quarantineMu.Lock()
	if err != nil {
		unread[path] = true
	} else {
		delete(unread, path)
	}
	if err != nil || moved == "" {
		quarantineMu.Unlock()
		return err
	}
	f := onQuarantine
	if f == nil {
		quarantined = append(quarantined, filepath.Base(moved))
	}
	quarantineMu.Unlock()
	if f != nil {
		f(filepath.Base(moved))
	}
	return nil
}

// OnQuarantine hands over the files moved so far and sets f to be told of
// any later ones.
func OnQuarantine(f func(name string)) []string {
	quarantineMu.Lock()
	defer quarantineMu.Unlock()
	onQuarantine = f
	out := quarantined
	quarantined = nil
	return out
}

// DefaultDownloadDir is a sensible starting point for the settings prompt.
func DefaultDownloadDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "downloads"
	}
	return filepath.Join(home, "Downloads", AppName)
}

var winEnvVar = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)

// ExpandPath resolves what people actually type into a path field: a leading
// ~, $HOME style variables, and on Windows %USERPROFILE% style ones, which
// os.ExpandEnv doesn't understand.
func ExpandPath(p string) string {
	p = strings.Trim(strings.TrimSpace(p), `"`) // Windows' Copy as path adds quotes
	if p == "" {
		return ""
	}

	if runtime.GOOS == "windows" {
		p = winEnvVar.ReplaceAllStringFunc(p, func(m string) string {
			if v := os.Getenv(strings.Trim(m, "%")); v != "" {
				return v
			}
			return m
		})
	}
	p = os.ExpandEnv(p)

	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			rest := strings.TrimLeft(strings.TrimPrefix(p, "~"), `/\`)
			return filepath.Join(home, rest)
		}
	}
	return filepath.Clean(p)
}
