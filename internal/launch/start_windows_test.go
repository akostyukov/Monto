package launch

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStandaloneEditor(t *testing.T) {
	t.Setenv(readyEnv, "")
	s, err := Attach()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.lease != nil || s.ready != 0 {
		t.Fatal("standalone editor attached to a launcher")
	}
	if err := s.Ready(); err != nil {
		t.Fatal(err)
	}
}

func TestExitBeforeReady(t *testing.T) {
	if phase := os.Getenv("MONTO_TEST_EARLY_EXIT"); phase != "" {
		if os.Getenv(readyEnv) == "" || os.Getenv(readyEnv) == "stale" {
			t.Fatal("missing startup token")
		}
		if phase == "dll" {
			os.Exit(37) // DLL initialization failed before main.
		}
		s, err := Attach()
		if err != nil {
			t.Fatal(err)
		}
		if s.lease == nil || os.Getenv(readyEnv) != "" {
			t.Fatal("missing lock or leaked startup token")
		}
		s.Close()
		os.Exit(38) // Window or player initialization failed after Attach.
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Keep the helper's lease file inside the test directory.
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "editor.exe")
	if err := os.WriteFile(helper, data, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(readyEnv, "stale")
	for phase, code := range map[string]int{"dll": 37, "player": 38} {
		t.Run(phase, func(t *testing.T) {
			t.Setenv("MONTO_TEST_EARLY_EXIT", phase)
			ready, err := Start(helper, []string{"-test.run=^TestExitBeforeReady$"})
			var exit *exec.ExitError
			if ready || !errors.As(err, &exit) || exit.ExitCode() != code {
				t.Fatalf("lost early exit code %d: %v", code, err)
			}
		})
	}
	if os.Getenv(readyEnv) != "stale" {
		t.Fatal("changed the launcher's environment")
	}
}
