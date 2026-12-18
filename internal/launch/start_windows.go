// Package launch coordinates the portable launcher and the cached editor.
package launch

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/windows"
)

const (
	LeaseName = ".monto-use"
	readyEnv  = "MONTO_STARTUP_TOKEN"
)

func eventName(token string) (*uint16, error) {
	return windows.UTF16PtrFromString(`Local\Monto.Ready.` + token)
}

// Start waits for this editor's ready signal or its early exit, whichever
// comes first. Only the signal permits publishing a new shortcut.
func Start(exe string, args []string) (bool, error) {
	token := rand.Text()
	name, err := eventName(token)
	if err != nil {
		return false, err
	}
	ready, err := windows.CreateEvent(nil, 0, 0, name)
	if ready != 0 {
		defer windows.CloseHandle(ready)
	}
	if err != nil {
		return false, err
	}
	// Give the GUI process its own standard handles, independent of the
	// launcher. StartProcess allows releasing the child without waiting.
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer null.Close()
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(key, readyEnv)
	})
	child, err := os.StartProcess(exe, append([]string{exe}, args...), &os.ProcAttr{
		Env:   append(env, readyEnv+"="+token),
		Files: []*os.File{null, null, null},
	})
	if err != nil {
		return false, err
	}
	var signaled bool
	err = child.WithHandle(func(h uintptr) {
		which, err := windows.WaitForMultipleObjects([]windows.Handle{ready, windows.Handle(h)}, false, windows.INFINITE)
		signaled = err == nil && which == windows.WAIT_OBJECT_0
	})
	if err == nil && signaled {
		return true, child.Release()
	}
	// Also keep the cache protected if Windows cannot wait on both handles.
	state, err := child.Wait()
	if err != nil {
		return false, err
	}
	if !state.Success() {
		return false, &exec.ExitError{ProcessState: state}
	}
	return false, nil
}

// Session keeps the editor's own shared lock through player and export cleanup.
type Session struct {
	lease *Lock
	ready windows.Handle
}

func IsVersion(name string) bool {
	digest, ok := strings.CutPrefix(name, "v1-")
	if !ok || len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func IsCachedEditor(exe, root string) bool {
	dir := filepath.Dir(exe)
	return strings.EqualFold(filepath.Base(exe), "Monto.exe") && IsVersion(filepath.Base(dir)) &&
		strings.EqualFold(filepath.Dir(dir), root)
}

// A desktop shortcut bypasses the launcher. Keep the same shared lock for
// these sessions without creating a lock beside a standalone development EXE.
func Attach() (*Session, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	var ready windows.Handle
	token := os.Getenv(readyEnv)
	if token == "" {
		cache, err := os.UserCacheDir()
		if err != nil || !IsCachedEditor(exe, filepath.Join(cache, "Monto", "runtime")) {
			return &Session{}, nil
		}
	} else {
		if err := os.Unsetenv(readyEnv); err != nil {
			return nil, err
		}
		name, err := eventName(token)
		if err != nil {
			return nil, err
		}
		ready, err = windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
		if err != nil {
			return nil, err
		}
	}
	lease, err := LockFile(filepath.Join(filepath.Dir(exe), LeaseName), true, true)
	if err != nil {
		if ready != 0 {
			windows.CloseHandle(ready)
		}
		return nil, err
	}
	return &Session{lease: lease, ready: ready}, nil
}

func (s *Session) Ready() error {
	if s.ready == 0 {
		return nil
	}
	err := windows.SetEvent(s.ready)
	windows.CloseHandle(s.ready)
	s.ready = 0
	return err
}

func (s *Session) Close() {
	if s.ready != 0 {
		windows.CloseHandle(s.ready)
	}
	if s.lease != nil {
		s.lease.Close()
	}
}
