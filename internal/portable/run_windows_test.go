package portable

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"monto/internal/launch"
)

func TestLauncherArgs(t *testing.T) {
	const video = "записи OBS 2026\\пример (1) & [2].mkv"
	if parent := os.Getenv("MONTO_TEST_LAUNCHER_CWD"); parent != "" {
		if os.Args[len(os.Args)-1] == "launcher" {
			// A real launcher process must exit while the cached child is alive.
			data, err := os.ReadFile("runtime.zip")
			if err != nil {
				t.Fatal(err)
			}
			if err := run(string(data), WindowsFiles(), []string{"-test.run=^TestLauncherArgs$", "--", video}, parent); err != nil {
				t.Fatal(err)
			}
			return
		}
		// The cached child takes over the lease before reporting ready.
		session, err := launch.Attach()
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if wd != parent || os.Args[len(os.Args)-1] != video {
			t.Fatalf("unexpected working directory or arguments: %q, %q", wd, os.Args)
		}
		id := os.Getenv("MONTO_TEST_INSTANCE")
		if id == "direct" {
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			checkLeaseBusy(t, filepath.Join(filepath.Dir(exe), launch.LeaseName))
			return
		}
		if err := os.WriteFile("pid-"+id, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			t.Fatal(err)
		}
		if err := session.Ready(); err != nil {
			t.Fatal(err)
		}
		for until := time.Now().Add(30 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat("stop-" + id); err == nil {
				return
			}
		}
		t.Fatal("launcher did not detach")
	}
	t.Setenv("LOCALAPPDATA", filepath.Join(t.TempDir(), "Локальный кэш"))
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MONTO_TEST_LAUNCHER_CWD", wd)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// No player, real media tools, or editor window are involved.
	names := WindowsFiles()
	bin, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(names[0], bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range names[1:] {
		if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var z bytes.Buffer
	if err := Pack(&z, wd, names); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("runtime.zip", z.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := openBundle(z.String(), names)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(os.Getenv("LOCALAPPDATA"), "Monto", "runtime")
	marker := filepath.Join(root, b.id, launch.LeaseName)
	start := func(id string) func() {
		t.Helper()
		t.Setenv("MONTO_TEST_INSTANCE", id)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestLauncherArgs$", "--", "launcher")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("launcher: %v: %s", err, out)
		}
		data, err := os.ReadFile("pid-" + id)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil {
			t.Fatal(err)
		}
		child, err := os.FindProcess(pid)
		if err != nil {
			t.Fatalf("editor exited with launcher: %v", err)
		}
		stop := sync.OnceFunc(func() {
			if err := os.WriteFile("stop-"+id, nil, 0600); err != nil {
				t.Error(err)
			}
			if state, err := child.Wait(); err != nil || !state.Success() {
				t.Errorf("editor %s: %v, %v", id, state, err)
			}
		})
		t.Cleanup(stop)
		checkShortcut(t, wd, filepath.Join(root, b.id, "Monto.exe"))
		return stop
	}
	first := start("one")
	checkLeaseBusy(t, marker)
	second := start("two")
	first()
	checkLeaseBusy(t, marker)
	second()

	// Simulate launching the shortcut after removing the download. The
	// editor needs neither the embedded archive nor a launcher process.
	if err := os.Remove("runtime.zip"); err != nil {
		t.Fatal(err)
	}
	target, _, err := readShortcut(filepath.Join(wd, "Monto.lnk"))
	if err != nil || !strings.EqualFold(target, filepath.Join(root, b.id, "Monto.exe")) {
		t.Fatalf("unexpected test shortcut %q: %v", target, err)
	}
	t.Setenv("MONTO_TEST_INSTANCE", "direct")
	cmd := exec.CommandContext(t.Context(), target, "-test.run=^TestLauncherArgs$", "--", video)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("direct launch: %v: %s", err, out)
	}
	lock, err := launch.LockFile(marker, false, false)
	if err != nil {
		t.Fatalf("cache still busy after both editors exited: %v", err)
	}
	lock.Close()
}

func checkLeaseBusy(t *testing.T, marker string) {
	t.Helper()
	lock, err := launch.LockFile(marker, false, false)
	if err == nil {
		lock.Close()
	}
	if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		t.Fatalf("editor left the cache unprotected: %v", err)
	}
}
