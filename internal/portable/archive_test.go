package portable

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testArchiveNames() []string {
	return []string{"Monto.exe", "libmpv-2.dll", "ffmpeg.exe", "ffprobe.exe"}
}

func packTestArchive(t *testing.T, dir string, names []string) *bundle {
	t.Helper()
	var buf bytes.Buffer
	if err := Pack(&buf, dir, names); err != nil {
		t.Fatal(err)
	}
	b, err := openBundle(buf.String(), names)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPackRoundTrip(t *testing.T) {
	dir, names := t.TempDir(), testArchiveNames()
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range names[:len(names)-1] {
		write(name, name)
	}
	if err := Pack(io.Discard, dir, names); err == nil {
		t.Fatal("packed an absent ffprobe.exe")
	}
	write("ffprobe.exe", "ffprobe.exe")
	// With tiny inputs the first write to the destination occurs only
	// when the ZIP writer flushes its buffer on Close.
	r, w := io.Pipe()
	r.Close()
	defer w.Close()
	if err := Pack(w, dir, names); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected destination error while finalizing archive, got %v", err)
	}
	b := packTestArchive(t, dir, names)
	id := b.id
	if again := packTestArchive(t, dir, names).id; id == "" || again != id {
		t.Fatalf("unstable bundle ID %q then %q", id, again)
	}
	// Older launchers stored just this map in the ZIP comment.
	oldManifest, err := json.Marshal(b.hashes)
	if err != nil {
		t.Fatal(err)
	}
	if id != fmt.Sprintf("v1-%x", sha256.Sum256(oldManifest)) {
		t.Fatal("changing the compression format invalidated the cache")
	}
	// Both tools fit in a single chunk each, in manifest order.
	streams := []struct{ name, data string }{
		{names[0], names[0]},
		{names[1], names[1]},
		{"ffmpeg+ffprobe.bin", names[2] + names[3]},
	}
	if len(b.archive.File) != len(streams) {
		t.Fatalf("expected three streams, got %d", len(b.archive.File))
	}
	for i, want := range streams {
		entry := b.archive.File[i]
		if entry.Name != want.name || entry.Method != 93 {
			t.Fatalf("expected Zstandard stream %s, got %s (method %d)", want.name, entry.Name, entry.Method)
		}
		src, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(src)
		src.Close()
		if err != nil || string(got) != want.data {
			t.Fatalf("invalid stream %s: %q, %v", want.name, got, err)
		}
	}
	for i, name := range names {
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
		want := component{Name: name, Size: int64(len(name)), SHA256: digest}
		if b.files[i] != want || b.hashes[name] != digest {
			t.Fatalf("invalid metadata for %s: %+v", name, b.files[i])
		}
		// Each step changes just one byte in one file without changing its size.
		write(name, "!"+name[1:])
		next := packTestArchive(t, dir, names).id
		if next == id {
			t.Fatalf("changing %s did not invalidate the cache", name)
		}
		id = next
	}
}

func TestOpenBundleRejectsInvalidMetadata(t *testing.T) {
	dir, names := t.TempDir(), testArchiveNames()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	base := packTestArchive(t, dir, names)
	for _, tc := range []string{
		"valid", "unknown path", "substitution", "reordered", "duplicate", "missing",
		"empty hash", "invalid hex", "zero size", "wrong size", "missing manifest",
		"missing stream", "duplicate stream", "renamed stream", "wrong method", "symlink",
	} {
		t.Run(tc, func(t *testing.T) {
			files := append([]component(nil), base.files...)
			entries := make([]zip.File, len(base.archive.File))
			for i, f := range base.archive.File {
				entries[i] = *f
			}
			switch tc {
			case "unknown path":
				// Even a self-consistent manifest cannot authorize another path.
				files[0].Name = "../Monto.exe"
				entries[0].Name = files[0].Name
			case "substitution":
				files[0].Name = "Other.exe"
				entries[0].Name = files[0].Name
			case "reordered":
				files[2], files[3] = files[3], files[2]
			case "duplicate":
				files[3].Name = files[2].Name
			case "missing":
				files = files[:3]
			case "empty hash":
				files[0].SHA256 = ""
			case "invalid hex":
				files[0].SHA256 = strings.Repeat("x", 64)
			case "zero size":
				files[2].Size += files[3].Size
				files[3].Size = 0
			case "wrong size":
				files[3].Size++
			case "missing stream":
				entries = entries[:2]
			case "duplicate stream":
				entries[1] = entries[0]
			case "renamed stream":
				entries[2].Name = "ffmpeg.exe"
			case "wrong method":
				entries[2].Method = zip.Deflate
			case "symlink":
				entries[2].SetMode(os.ModeSymlink | 0600)
			}
			var buf bytes.Buffer
			w := zip.NewWriter(&buf)
			comment, err := json.Marshal(files)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "missing manifest" {
				comment = nil
			}
			if err := w.SetComment(string(comment)); err != nil {
				t.Fatal(err)
			}
			for i := range entries {
				if err := w.Copy(&entries[i]); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := openBundle(buf.String(), names)
			if tc == "valid" {
				if err != nil || got.id != base.id {
					t.Fatalf("valid control failed: %v", err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid bundle")
			}
		})
	}
}
