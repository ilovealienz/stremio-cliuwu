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
	return nil
}

// UnlockInstance lets another copy start.
func UnlockInstance() {
	if held != nil {
		held.Close()
		held = nil
	}
}
