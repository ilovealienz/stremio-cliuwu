//go:build !windows

package store

import (
	"os"
	"path/filepath"
	"testing"
)

// hold keeps path from being read or moved until the returned function is
// called.
func hold(t *testing.T, path string) func() {
	if os.Getuid() == 0 {
		t.Skip("root can read anything")
	}
	dir := filepath.Dir(path)
	os.Chmod(path, 0)
	os.Chmod(dir, 0500)
	return func() {
		os.Chmod(dir, 0700)
		os.Chmod(path, 0600)
	}
}
