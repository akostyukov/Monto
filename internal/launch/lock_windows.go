package launch

import (
	"os"

	"golang.org/x/sys/windows"
)

// A Lock protects a cached version or serializes changes to the cache.
type Lock struct{ file *os.File }

// LockFile locks byte zero, even on an empty file. OpenFile gives us a
// synchronous handle, so LockFileEx waits unless FAIL_IMMEDIATELY is set.
func LockFile(path string, shared, wait bool) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	var flags uint32
	if !shared {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	if !wait {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "LockFileEx", Path: path, Err: err}
	}
	return &Lock{file: f}, nil
}

// Release the byte before closing the handle so a waiting launcher can
// proceed immediately. Leave the file in place for other open handles.
func (l *Lock) Close() {
	_ = windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &windows.Overlapped{})
	l.file.Close()
}
