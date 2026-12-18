// Package portable builds and verifies the self-contained Monto distribution.
// Neither the packager nor the launcher may import the editor or libmpv.
package portable

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/klauspost/compress/zstd"
)

type component struct {
	Name   string
	Size   int64
	SHA256 string
}

type block struct {
	name  string
	files []component
}

// The two media tools share one compression history. Paths and digests
// remain per file so repairing one of them never rewrites its healthy peer.
func blocks(files []component) [3]block {
	return [3]block{
		{files[0].Name, files[:1]},
		{files[1].Name, files[1:2]},
		{"ffmpeg+ffprobe.bin", files[2:]},
	}
}

// Pack uses ZIP only as an index, so the launcher can read the manifest
// without decoding the three Zstandard streams on a warm start.
func Pack(w io.Writer, dir string, paths []string) (err error) {
	if len(paths) != 4 {
		return errors.New("неполный комплект файлов Monto")
	}
	files := make([]component, len(paths))
	sources := make(map[string]*os.File, len(paths))
	for i, path := range paths {
		name := filepath.Base(path)
		if !filepath.IsLocal(path) || sources[name] != nil {
			return fmt.Errorf("некорректный путь в сборке %q", path)
		}
		src, err := os.Open(filepath.Join(dir, path))
		if err != nil {
			return err
		}
		defer src.Close()
		info, err := src.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("некорректный файл %s", name)
		}
		sources[name] = src
		files[i] = component{Name: name, Size: info.Size()}
	}

	z := zip.NewWriter(w)
	// Close the active encoder and join its workers even on a read error.
	defer func() {
		if closeErr := z.Close(); err == nil {
			err = closeErr
		}
	}()
	// Parallelize within each stream. Keeping the ZIP entries sequential
	// bounds the total number of memory-intensive Ultra encoders.
	z.RegisterCompressor(zstdMethod, zstd.ZipCompressor(
		zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(zstdLevel)),
		zstd.WithWindowSize(windowSize),
		zstd.WithEncoderConcurrency(min(6, runtime.GOMAXPROCS(0))),
		zstd.WithConcurrentBlocks(true),
	))
	for _, group := range blocks(files) {
		dst, err := z.CreateHeader(&zip.FileHeader{Name: group.name, Method: zstdMethod})
		if err != nil {
			return err
		}
		if err := writeBlock(dst, group.files, sources); err != nil {
			return err
		}
	}
	manifest, err := json.Marshal(files)
	if err != nil {
		return err
	}
	return z.SetComment(string(manifest))
}

type bundle struct {
	id      string
	archive *zip.Reader
	files   []component
	hashes  map[string]string
}

func openBundle(data string, names []string) (*bundle, error) {
	z, err := zip.NewReader(strings.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	b := &bundle{archive: z, hashes: make(map[string]string)}
	if len(names) != 4 || len(z.File) != 3 ||
		json.Unmarshal([]byte(z.Comment), &b.files) != nil || len(b.files) != len(names) {
		return nil, errors.New("повреждён список файлов Monto")
	}
	// The compiled-in allowlist determines all output paths.
	for i, f := range b.files {
		hash, err := hex.DecodeString(f.SHA256)
		if f.Name != names[i] || !filepath.IsLocal(f.Name) || filepath.Base(f.Name) != f.Name ||
			b.hashes[f.Name] != "" || f.Size <= 0 || err != nil || len(hash) != sha256.Size {
			return nil, fmt.Errorf("некорректная запись для %s", names[i])
		}
		b.hashes[f.Name] = f.SHA256
	}
	for i, group := range blocks(b.files) {
		var size uint64
		for _, f := range group.files {
			size += uint64(f.Size)
		}
		entry := z.File[i]
		if entry.Name != group.name || entry.Method != zstdMethod || !entry.Mode().IsRegular() ||
			entry.UncompressedSize64 != size || entry.CompressedSize64 == 0 {
			return nil, fmt.Errorf("повреждён блок %s", group.name)
		}
	}
	z.RegisterDecompressor(zstdMethod, openZstd)
	// Preserve the cache key when only the packaging changes.
	hashes, err := json.Marshal(b.hashes)
	if err != nil {
		return nil, err
	}
	b.id = fmt.Sprintf("v1-%x", sha256.Sum256(hashes))
	return b, nil
}
