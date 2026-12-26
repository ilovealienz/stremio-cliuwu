package store

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrRunning means another copy holds the lock.
var ErrRunning = errors.New("already running")

// held keeps the lock file open, and so locked, until exit.
var held *os.File

// LockInstance stops a second copy, which would share mpv and overwrite the
// history. The OS drops the lock on exit, crash or not.
func LockInstance() error {
	path := filepath.Join(StateDir(), "lock")
	os.MkdirAll(filepath.Dir(path), 0700)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return err
	}
	held = f
	removeTemps()
	return nil
}

// removeTemps clears up after saves cut short by a kill. The files can hold
// addon urls and the account key.
func removeTemps() {
	dirs := []string{ConfigDir(), DataDir(), StateDir()}
	for _, base := range []string{DataDir(), StateDir()} {
		more, _ := filepath.Glob(filepath.Join(base, "profiles", "*"))
		dirs = append(dirs, more...)
	}
	for _, dir := range dirs {
		left, _ := filepath.Glob(filepath.Join(dir, ".tmp-*"))
		for _, f := range left {
			os.Remove(f)
		}
	}
}

// UnlockInstance lets another copy start.
func UnlockInstance() {
	if held != nil {
		held.Close()
		held = nil
	}
}
