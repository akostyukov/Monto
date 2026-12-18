package portable

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func checkShortcut(t *testing.T, desktop, exe string) {
	t.Helper()
	got, desc, err := readShortcut(filepath.Join(desktop, "Monto.lnk"))
	if err != nil || !strings.EqualFold(got, exe) || desc != shortcutDescription {
		t.Fatalf("shortcut target %q, want %q, description %q, error %v", got, exe, desc, err)
	}
}

func TestDesktopShortcut(t *testing.T) {
	desktop := filepath.Join(t.TempDir(), "Рабочий стол")
	if err := os.Mkdir(desktop, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "Кэш программы")
	b := testBundle(t, "a")
	defer prepareTest(t, b, root).Close()
	exe := filepath.Join(root, b.id, "Monto.exe")
	path := filepath.Join(desktop, "Monto.lnk")
	if err := updateShortcut(desktop, exe); err != nil {
		t.Fatal(err)
	}
	checkShortcut(t, desktop, exe)

	fixed := time.Unix(1600000000, 0)
	if err := os.Chtimes(path, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	if err := updateShortcut(desktop, exe); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(fixed) {
		t.Fatal("unchanged shortcut was rewritten", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := updateShortcut(desktop, exe); err != nil {
		t.Fatal(err)
	}
	checkShortcut(t, desktop, exe)
}

func TestShortcutNotifications(t *testing.T) {
	root, desktop := t.TempDir(), filepath.Join(t.TempDir(), "Рабочий стол")
	if err := os.Mkdir(desktop, 0700); err != nil {
		t.Fatal(err)
	}
	a, b := testBundle(t, "a"), testBundle(t, "b")
	defer prepareTest(t, a, root).Close()
	defer prepareTest(t, b, root).Close()

	type change struct {
		event uintptr
		path  string
	}
	link := filepath.Join(desktop, "Monto.lnk")
	check := func(version *bundle, event uintptr) {
		t.Helper()
		exe := filepath.Join(root, version.id, "Monto.exe")
		var got []change
		err := publishShortcut(desktop, exe, func(kind uintptr, path string) {
			// Explorer must see the final name and target on the first notification.
			checkShortcut(t, desktop, exe)
			got = append(got, change{kind, path})
			notifyShell(kind, path)
		})
		want := []change{{event, link}, {shcneUpdateDir, desktop}}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("notifications %v, want %v, error %v", got, want, err)
		}
	}
	check(a, shcneCreate)
	check(a, shcneUpdateItem)
	check(b, shcneUpdateItem)

	noNotify := func(kind uintptr, path string) {
		t.Fatalf("unexpected notification %#x for %s", kind, path)
	}
	exe := filepath.Join(root, a.id, "Monto.exe")
	if err := publishShortcut(filepath.Join(desktop, "unavailable"), exe, noNotify); err == nil {
		t.Fatal("missing desktop accepted")
	}
	if err := writeShortcut(link, filepath.Join(root, "other.exe")); err != nil {
		t.Fatal(err)
	}
	if err := publishShortcut(desktop, exe, noNotify); err != nil {
		t.Fatal(err)
	}
}

func TestShortcutNameConflict(t *testing.T) {
	root, desktop := t.TempDir(), t.TempDir()
	path := filepath.Join(desktop, "Monto.lnk")
	b := testBundle(t, "a")
	defer prepareTest(t, b, root).Close()
	exe := filepath.Join(root, b.id, "Monto.exe")
	other := filepath.Join(t.TempDir(), "Monto.exe")
	if err := os.WriteFile(other, []byte("other app"), 0700); err != nil {
		t.Fatal(err)
	}
	// Even a matching description cannot identify another folder as ours.
	if err := writeShortcut(path, other); err != nil {
		t.Fatal(err)
	}
	unchanged := func() {
		t.Helper()
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		b.finish(root, desktop)
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("overwrote a desktop file", err)
		}
	}
	unchanged()
	checkShortcut(t, desktop, other)
	if err := os.WriteFile(path, []byte("unrelated file"), 0600); err != nil {
		t.Fatal(err)
	}
	unchanged()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := updateShortcut(desktop, exe); err != nil {
		t.Fatal(err)
	}
	if stat, err := os.Stat(path); err != nil || !stat.IsDir() {
		t.Fatal("overwrote a directory", err)
	}
}

func TestFailedShortcutUpdateKeepsOldEditor(t *testing.T) {
	root, desktop := t.TempDir(), t.TempDir()
	a, b := testBundle(t, "old"), testBundle(t, "new")
	old := filepath.Join(root, a.id, "Monto.exe")
	prepareTest(t, a, root).Close()
	a.finish(root, desktop)
	prepareTest(t, b, root).Close()
	// Before ready, even a new version with a complete cache is provisional.
	checkShortcut(t, desktop, old)
	b.finish(root, filepath.Join(desktop, "unavailable"))
	checkShortcut(t, desktop, old)
	if _, err := os.Stat(old); err != nil {
		t.Fatal("removed the last usable shortcut target", err)
	}
	b.finish(root, desktop)
	checkShortcut(t, desktop, filepath.Join(root, b.id, "Monto.exe"))
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("obsolete cache still present after successful update", err)
	}
}
