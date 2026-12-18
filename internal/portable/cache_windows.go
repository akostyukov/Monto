package portable

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/windows"

	"monto/internal/launch"
)

const partial = ".monto-partial"

// Run preserves the original working directory and argv, including a video
// dropped onto the outer executable. The editor resolves tools beside itself.
func Run(data string, names, args []string) error {
	desktop, _ := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DEFAULT)
	return run(data, names, args, desktop)
}

func run(data string, names, args []string, desktop string) error {
	b, err := openBundle(data, names)
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	root := filepath.Join(cache, "Monto", "runtime")
	exe, lease, err := b.prepare(root)
	if err != nil {
		return err
	}
	defer lease.Close()
	ready, err := launch.Start(exe, args)
	if ready && err == nil {
		b.finish(root, desktop)
	}
	return err
}

// Keep the previous shortcut target until its replacement works. Failure to
// write to the desktop must not interrupt an already running editor.
func (b *bundle) finish(root, desktop string) {
	if !filepath.IsAbs(desktop) {
		return
	}
	guard, err := launch.LockFile(filepath.Join(root, ".monto-lock"), false, true)
	if err != nil {
		return
	}
	defer guard.Close()
	exe := filepath.Join(root, b.id, b.files[0].Name)
	if err := updateShortcut(desktop, exe); err == nil {
		b.cleanOld(root)
	}
}

// Hold a shared lock until the editor has its own lock and reports ready.
// The exclusive guard is needed only while checking and repairing the cache.
func (b *bundle) prepare(root string) (string, *launch.Lock, error) {
	if !filepath.IsAbs(root) {
		return "", nil, errors.New("не удалось определить папку кэша Monto")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", nil, err
	}
	guard, err := launch.LockFile(filepath.Join(root, ".monto-lock"), false, true)
	if err != nil {
		return "", nil, err
	}
	defer guard.Close()

	dir := filepath.Join(root, b.id)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", nil, err
	}
	if err := b.repair(dir); err != nil {
		return "", nil, err
	}
	lease, err := launch.LockFile(filepath.Join(dir, launch.LeaseName), true, true)
	if err != nil {
		return "", nil, err
	}
	return filepath.Join(dir, b.files[0].Name), lease, nil
}

// Reject extra files and links. Only recognize interrupted writes for known
// binaries and the single temporary name used by earlier launchers.
func (b *bundle) scanCache(dir string) ([]string, error) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("недоступная папка кэша %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var leftovers []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("недопустимый объект в кэше %s", filepath.Join(dir, name))
		}
		if name == launch.LeaseName || b.hashes[name] != "" {
			continue
		}
		base, ok := strings.CutSuffix(name, partial)
		if name != partial && (!ok || b.hashes[base] == "") {
			return nil, fmt.Errorf("посторонний файл в кэше %s", filepath.Join(dir, name))
		}
		leftovers = append(leftovers, filepath.Join(dir, name))
	}
	return leftovers, nil
}

func (b *bundle) repair(dir string) error {
	leftovers, err := b.scanCache(dir)
	if err != nil {
		return err
	}
	broken := make(chan string, len(b.files))
	var checks sync.WaitGroup
	for _, f := range b.files {
		checks.Go(func() {
			if !validFile(filepath.Join(dir, f.Name), f.Size, b.hashes[f.Name]) {
				broken <- f.Name
			}
		})
	}
	checks.Wait()
	close(broken)
	if len(broken) == 0 && len(leftovers) == 0 {
		return nil
	}
	lease, err := launch.LockFile(filepath.Join(dir, launch.LeaseName), false, false)
	if err != nil {
		return fmt.Errorf("закрой другие окна Monto для восстановления кэша: %w", err)
	}
	defer lease.Close()
	for _, path := range leftovers {
		if err := os.Remove(path); err != nil {
			return err
		}
	}

	// Decode each affected block once, even if both tools need repair.
	needed := make(map[string]bool, len(broken))
	for name := range broken {
		needed[name] = true
	}
	groups := blocks(b.files)
	errs := make([]error, len(groups))
	var workers sync.WaitGroup
	for i, group := range groups {
		if !slices.ContainsFunc(group.files, func(f component) bool { return needed[f.Name] }) {
			continue
		}
		workers.Go(func() {
			if err := b.restore(dir, i, group.files, needed); err != nil {
				errs[i] = fmt.Errorf("не удалось восстановить %s: %w", group.name, err)
			}
		})
	}
	// Keep the lease until every write has finished, including on failure.
	workers.Wait()
	return errors.Join(errs...)
}

func validFile(path string, size int64, digest string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return false
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	return err == nil && hex.EncodeToString(h.Sum(nil)) == digest
}

// Verify the entire block before publishing any file. Healthy members of
// a shared block pass through the hash only and are never opened for writing.
func (b *bundle) restore(dir string, index int, files []component, needed map[string]bool) error {
	src, err := b.archive.File[index].Open()
	if err != nil {
		return err
	}
	defer src.Close()
	streams := make([]stream, len(files))
	hashes := make([]hash.Hash, len(files))
	outputs := make([]*os.File, len(files))
	defer func() {
		for _, out := range outputs {
			if out != nil {
				out.Close()
				os.Remove(out.Name())
			}
		}
	}()
	for i, f := range files {
		hashes[i] = sha256.New()
		streams[i] = stream{src, hashes[i], f.Size}
		if !needed[f.Name] {
			continue
		}
		tmp := filepath.Join(dir, f.Name+partial)
		out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
		if err != nil {
			return err
		}
		outputs[i] = out
		streams[i].dst = io.MultiWriter(out, hashes[i])
	}
	if err := transfer(streams); err != nil {
		return err
	}
	if err := checkEnd(src); err != nil {
		return err
	}
	for i, f := range files {
		if hex.EncodeToString(hashes[i].Sum(nil)) != b.hashes[f.Name] {
			return fmt.Errorf("%s: контрольная сумма не совпадает", f.Name)
		}
	}
	for i, out := range outputs {
		if out == nil {
			continue
		}
		if err := out.Close(); err != nil {
			return err
		}
		if err := os.Rename(out.Name(), filepath.Join(dir, files[i].Name)); err != nil {
			return err
		}
		outputs[i] = nil
	}
	return nil
}

// Best effort only. Never remove an arbitrary directory tree. Restrict
// cleanup to a marked runtime with known files and no active editor.
func (b *bundle) cleanOld(root string) {
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || id == b.id || !launch.IsVersion(id) {
			continue
		}
		dir := filepath.Join(root, id)
		marker := filepath.Join(dir, launch.LeaseName)
		if _, err := os.Lstat(marker); err != nil {
			continue
		}
		leftovers, err := b.scanCache(dir)
		if err != nil {
			continue
		}
		lease, err := launch.LockFile(marker, false, false)
		if err != nil {
			continue
		}
		// Try the EXE first in case the launcher exited during startup
		// before the editor acquired its own lock.
		for _, f := range b.files {
			err = os.Remove(filepath.Join(dir, f.Name))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				break
			}
			err = nil
		}
		if err == nil {
			for _, path := range leftovers {
				if err = os.Remove(path); err != nil {
					break
				}
			}
		}
		lease.Close()
		if err == nil {
			os.Remove(marker)
			os.Remove(dir)
		}
	}
}
