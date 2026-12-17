package store

import (
	"errors"
	"testing"
)

func TestLockInstance(t *testing.T) {
	if err := LockInstance(); err != nil {
		t.Fatalf("first lock: %v", err)
	}
	t.Cleanup(UnlockInstance)
	first := held
	held = nil // a second copy has its own handle
	err := LockInstance()
	if held != nil {
		held.Close()
	}
	held = first
	if !errors.Is(err, ErrRunning) {
		t.Fatalf("second lock: got %v, want ErrRunning", err)
	}
	UnlockInstance()
	if err := LockInstance(); err != nil {
		t.Fatalf("lock after unlock: %v", err)
	}
	UnlockInstance()
}
