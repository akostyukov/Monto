package main

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"monto/internal/portable"
)

func TestLocalBinaries(t *testing.T) {
	for _, file := range portable.WindowsFiles()[1:] {
		t.Run(file, func(t *testing.T) {
			path := filepath.Join("..", "..", file)
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				t.Skip("local media files not installed")
			}
			if err := checkBinary(path); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReleaseStage(t *testing.T) {
	// Isolate all generated files and use tiny fixtures, not a release build.
	dir := t.TempDir()
	work := filepath.Join("dist", ".build-test")
	files := portable.WindowsFiles()
	files[0] = filepath.Join(work, "editor", files[0])
	for _, file := range append(files, "cmd/launcher/main_windows.go", icon, "sample.mkv", "Monto.exe") {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	if err := stage(work, files); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"main_windows.go", icon} {
		if _, err := os.Stat(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	z, err := zip.OpenReader(filepath.Join(work, "runtime.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	names := []string{"Monto.exe", "libmpv-2.dll", "ffmpeg+ffprobe.bin"}
	sizes := []int{len(files[0]), len(files[1]), len(files[2]) + len(files[3])}
	if len(z.File) != len(names) {
		t.Fatalf("unexpected file count %d", len(z.File))
	}
	for i, name := range names {
		f := z.File[i]
		if f.Name != name || f.Method != 93 || f.UncompressedSize64 != uint64(sizes[i]) {
			t.Fatalf("expected Zstandard entry %s (%d bytes), got %s (method %d, %d bytes)",
				name, sizes[i], f.Name, f.Method, f.UncompressedSize64)
		}
	}
}
