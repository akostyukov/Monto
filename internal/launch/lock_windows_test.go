package launch

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestVersionLeaseLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease.lock")
	withLock := func(shared bool, work func()) {
		t.Helper()
		f, err := LockFile(path, shared, false)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		work()
	}
	busy := func(shared bool) {
		t.Helper()
		f, err := LockFile(path, shared, false)
		if f != nil {
			f.Close()
			t.Fatalf("acquired conflicting lock (shared=%t)", shared)
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			t.Fatalf("expected lock conflict, got %v", err)
		}
	}

	withLock(true, func() {
		withLock(true, func() { busy(false) })
		busy(false)
	})
	withLock(false, func() {
		busy(true)
		busy(false)
	})
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	f, err := LockFile(path, true, true)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}
