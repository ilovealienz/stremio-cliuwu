package account

import (
	"sync"
	"syscall"
	"testing"
)

// hold keeps path from being read or moved, as another program can, until the
// returned function is called.
func hold(t *testing.T, path string) func() {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return sync.OnceFunc(func() { syscall.CloseHandle(h) })
}
