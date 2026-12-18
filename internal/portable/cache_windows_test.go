package portable

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"monto/internal/launch"
)

func testBundle(t *testing.T, version string) *bundle {
	t.Helper()
	dir, names := t.TempDir(), testArchiveNames()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(version+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return packTestArchive(t, dir, names)
}

func prepareTest(t *testing.T, b *bundle, root string) *launch.Lock {
	t.Helper()
	path, lease, err := b.prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(root, b.id, "Monto.exe") {
		lease.Close()
		t.Fatal(path)
	}
	return lease
}

func TestCacheReuseAndRepair(t *testing.T) {
	b, root := testBundle(t, "a"), t.TempDir()
	dir := filepath.Join(root, b.id)
	prepareTest(t, b, root).Close()
	editor := filepath.Join(dir, "Monto.exe")
	fixed := time.Unix(1600000000, 0)
	if err := os.Chtimes(editor, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	prepareTest(t, b, root).Close()
	// Match the old size exactly. A size-only check must not pass.
	if err := os.WriteFile(filepath.Join(dir, "libmpv-2.dll"), []byte("blibmpv-2.dll"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "ffprobe.exe")); err != nil {
		t.Fatal(err)
	}
	// Simulate interrupted writes, including the previous single-file format.
	remnants := []string{partial, "libmpv-2.dll" + partial, "ffprobe.exe" + partial, "Monto.exe" + partial}
	for _, name := range remnants {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("incomplete"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	prepareTest(t, b, root).Close()
	for _, f := range b.files {
		got, err := os.ReadFile(filepath.Join(dir, f.Name))
		if err != nil || string(got) != "a"+f.Name {
			t.Fatalf("bad repair of %s: %q, %v", f.Name, got, err)
		}
	}
	if info, err := os.Stat(editor); err != nil || !info.ModTime().Equal(fixed) {
		t.Fatal("rewrote an intact file", err)
	}
	for _, name := range remnants {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("partial file left behind: %s", name)
		}
	}
}

func TestCacheRejectsInvalidPayload(t *testing.T) {
	b, root := testBundle(t, "a"), t.TempDir()
	digest := b.hashes["Monto.exe"]
	b.hashes["Monto.exe"] = strings.Repeat("0", 64)
	if _, lease, err := b.prepare(root); err == nil {
		lease.Close()
		t.Fatal("accepted a hash mismatch")
	}
	for _, name := range []string{"Monto.exe", "Monto.exe" + partial} {
		if _, err := os.Stat(filepath.Join(root, b.id, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("published corrupt payload", name)
		}
	}
	// A failed worker must not leave the others running or the lease held.
	for _, f := range b.files[1:] {
		if !validFile(filepath.Join(root, b.id, f.Name), f.Size, b.hashes[f.Name]) {
			t.Fatalf("unfinished extraction of %s", f.Name)
		}
	}
	b.hashes["Monto.exe"] = digest
	prepareTest(t, b, root).Close()
}

func TestSharedToolsBlock(t *testing.T) {
	dir, root, names := t.TempDir(), t.TempDir(), WindowsFiles()
	// FFprobe ends in the second round. The 16 MiB Zstandard job boundary
	// then falls inside FFmpeg, with the entire FFprobe payload before it.
	const jobSize = 16 << 20
	b := bytes.Repeat([]byte{'b'}, chunkSize+23)
	boundary := jobSize - len(b)
	a := bytes.Repeat([]byte{'a'}, boundary+40)
	copy(a[boundary-4:], "LEFT|RIGHT")
	inputs := [][]byte{[]byte("editor"), []byte("player"), a, b}
	for i, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), inputs[i], 0600); err != nil {
			t.Fatal(err)
		}
	}
	bundle := packTestArchive(t, dir, names)
	src, err := bundle.archive.File[2].Open()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(src)
	src.Close()
	want := bytes.Join([][]byte{
		a[:chunkSize], b[:chunkSize], a[chunkSize : 2*chunkSize], b[chunkSize:], a[2*chunkSize:],
	}, nil)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("unexpected tool interleaving: %v", err)
	}

	var opened atomic.Int32
	bundle.archive.RegisterDecompressor(zstdMethod, func(r io.Reader) io.ReadCloser {
		opened.Add(1)
		return openZstd(r)
	})
	check := func(want int32) {
		t.Helper()
		prepareTest(t, bundle, root).Close()
		if n := opened.Swap(0); n != want {
			t.Fatalf("decoded %d blocks, want %d", n, want)
		}
		for i, name := range names {
			got, err := os.ReadFile(filepath.Join(root, bundle.id, name))
			if err != nil || !bytes.Equal(got, inputs[i]) {
				t.Fatalf("invalid restored %s: %v", name, err)
			}
		}
	}
	check(3)
	check(0)
	fixed := time.Unix(1600000000, 0)
	for i := range 2 {
		keep := filepath.Join(root, bundle.id, names[2+i])
		remove := filepath.Join(root, bundle.id, names[3-i])
		if err := os.Chtimes(keep, fixed, fixed); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(remove); err != nil {
			t.Fatal(err)
		}
		check(1)
		if info, err := os.Stat(keep); err != nil || !info.ModTime().Equal(fixed) {
			t.Fatal("rewrote intact tool", keep, err)
		}
	}
}

func TestFailedSharedBlockPublishesNeitherTool(t *testing.T) {
	for _, failure := range []string{"second SHA-256", "block CRC"} {
		t.Run(failure, func(t *testing.T) {
			b, root := testBundle(t, "a"), t.TempDir()
			if failure == "block CRC" {
				b.archive.File[2].CRC32 ^= 1
			} else {
				b.hashes["ffprobe.exe"] = strings.Repeat("0", 64)
			}
			if _, lease, err := b.prepare(root); err == nil {
				lease.Close()
				t.Fatal("accepted corrupt block")
			}
			for _, file := range b.files[2:] {
				for _, suffix := range []string{"", partial} {
					path := filepath.Join(root, b.id, file.Name+suffix)
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("unexpected file after failed restore", path)
					}
				}
			}
		})
	}
}

func TestConcurrentFirstStart(t *testing.T) {
	b, root := testBundle(t, "shared"), t.TempDir()
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			_, lease, err := b.prepare(root)
			if err != nil {
				t.Error(err)
				return
			}
			lease.Close()
		})
	}
	wg.Wait()
}

func TestCacheUpgrade(t *testing.T) {
	a, b, root := testBundle(t, "a"), testBundle(t, "b"), t.TempDir()
	desktop := t.TempDir()
	old := filepath.Join(root, a.id)
	lease := prepareTest(t, a, root)
	a.finish(root, desktop)
	checkShortcut(t, desktop, filepath.Join(old, "Monto.exe"))
	prepareTest(t, b, root).Close()
	b.finish(root, desktop)
	checkShortcut(t, desktop, filepath.Join(root, b.id, "Monto.exe"))
	lease.Close()
	if _, err := os.Stat(filepath.Join(old, "ffmpeg.exe")); err != nil {
		t.Fatal("removed an active runtime", err)
	}
	if err := os.WriteFile(filepath.Join(old, "ffmpeg.exe"+partial), []byte("unfinished"), 0600); err != nil {
		t.Fatal(err)
	}
	prepareTest(t, b, root).Close()
	b.finish(root, desktop)
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete runtime left behind")
	}
}

func TestCacheRejectsUnknownFiles(t *testing.T) {
	a, b := testBundle(t, "a"), testBundle(t, "b")
	for _, name := range []string{"extra.dll", "extra.dll" + partial} {
		root := t.TempDir()
		prepareTest(t, a, root).Close()
		unknown := filepath.Join(root, a.id, name)
		if err := os.WriteFile(unknown, []byte("unknown"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, lease, err := a.prepare(root); err == nil {
			lease.Close()
			t.Fatalf("accepted unknown file %s", name)
		}
		prepareTest(t, b, root).Close()
		b.finish(root, t.TempDir())
		if _, err := os.Stat(unknown); err != nil {
			t.Fatal("removed an unrecognized file", err)
		}
	}
}
