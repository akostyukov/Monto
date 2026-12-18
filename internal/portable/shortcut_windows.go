package portable

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"monto/internal/launch"
)

const (
	shortcutDescription = "Monto — видеоредактор"
	shcneCreate         = 0x0002
	shcneUpdateDir      = 0x1000
	shcneUpdateItem     = 0x2000
	shcnfPathW          = 0x0005
	shcnfFlushNoWait    = 0x3000
)

var shChangeNotify = windows.NewLazySystemDLL("shell32.dll").NewProc("SHChangeNotify")

func notifyShell(event uintptr, path string) {
	name, err := windows.UTF16FromString(path)
	if err != nil || len(name) > windows.MAX_PATH {
		return
	}
	// Begin delivery before the launcher exits, without waiting on Explorer.
	shChangeNotify.Call(event, shcnfPathW|shcnfFlushNoWait, uintptr(unsafe.Pointer(&name[0])), 0)
}

func updateShortcut(desktop, exe string) error {
	return publishShortcut(desktop, exe, notifyShell)
}

// Only replace a shortcut created by Monto for this user's runtime. Never
// resolve an unrelated shortcut or carry a dropped video's path into the link.
func publishShortcut(desktop, exe string, notify func(uintptr, string)) error {
	path := filepath.Join(desktop, "Monto.lnk")
	refresh := func(event uintptr) {
		notify(event, path)
		notify(shcneUpdateDir, desktop)
	}
	before, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	case !before.Mode().IsRegular():
		return nil
	default:
		target, description, err := readShortcut(path)
		if err != nil {
			return err
		}
		if description != shortcutDescription || !launch.IsCachedEditor(target, filepath.Dir(filepath.Dir(exe))) {
			return nil
		}
		if strings.EqualFold(target, exe) {
			// A previous launcher may have left a valid but invisible icon.
			refresh(shcneUpdateItem)
			return nil
		}
	}

	f, err := os.CreateTemp(desktop, ".monto-*.lnk")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Close(); err != nil {
		return err
	}
	if err := writeShortcut(tmp, exe); err != nil {
		return err
	}
	if before == nil {
		// MoveFile never overwrites a file created concurrently.
		src, _ := windows.UTF16PtrFromString(tmp)
		dst, _ := windows.UTF16PtrFromString(path)
		if err := windows.MoveFile(src, dst); err != nil {
			return err
		}
		refresh(shcneCreate)
		return nil
	}
	now, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(before, now) || before.Size() != now.Size() || !before.ModTime().Equal(now.ModTime()) {
		return errors.New("ярлык Monto изменился")
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	refresh(shcneUpdateItem)
	return nil
}

// Native IShellLinkW and IPersistFile vtables. Unused methods are padding.
type shellLink struct {
	vt *struct {
		query, _, release, getPath                             uintptr
		_                                                      [2]uintptr
		getDescription, setDescription, _, setWorkingDirectory uintptr
		_                                                      [10]uintptr
		setPath                                                uintptr
	}
}

type persistFile struct {
	vt *struct {
		_, _, release, _, _, load, save uintptr
	}
}

var coCreateInstance = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")

func checkHR(hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("ярлык Monto: HRESULT 0x%08X", uint32(hr))
	}
	return nil
}

func withShellLink(use func(*shellLink, *persistFile) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != syscall.Errno(windows.S_FALSE) {
		return err
	}
	defer windows.CoUninitialize()
	clsid := windows.GUID{Data1: 0x00021401, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidLink, iidFile := clsid, clsid
	iidLink.Data1, iidFile.Data1 = 0x000214f9, 0x0000010b
	var link *shellLink
	hr, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&clsid)), 0, windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidLink)), uintptr(unsafe.Pointer(&link)))
	if err := checkHR(hr); err != nil {
		return err
	}
	defer syscall.SyscallN(link.vt.release, uintptr(unsafe.Pointer(link)))
	var file *persistFile
	hr, _, _ = syscall.SyscallN(link.vt.query, uintptr(unsafe.Pointer(link)),
		uintptr(unsafe.Pointer(&iidFile)), uintptr(unsafe.Pointer(&file)))
	if err := checkHR(hr); err != nil {
		return err
	}
	defer syscall.SyscallN(file.vt.release, uintptr(unsafe.Pointer(file)))
	return use(link, file)
}

func writeShortcut(path, exe string) error {
	return withShellLink(func(link *shellLink, file *persistFile) error {
		for _, field := range []struct {
			method uintptr
			value  string
		}{
			{link.vt.setPath, exe},
			{link.vt.setWorkingDirectory, filepath.Dir(exe)},
			{link.vt.setDescription, shortcutDescription},
		} {
			value, err := windows.UTF16PtrFromString(field.value)
			if err != nil {
				return err
			}
			hr, _, _ := syscall.SyscallN(field.method, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(value)))
			if err := checkHR(hr); err != nil {
				return err
			}
		}
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		hr, _, _ := syscall.SyscallN(file.vt.save, uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(name)), 1)
		return checkHR(hr)
	})
}

func readShortcut(path string) (target, description string, err error) {
	err = withShellLink(func(link *shellLink, file *persistFile) error {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		hr, _, _ := syscall.SyscallN(file.vt.load, uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(name)), 0)
		if err := checkHR(hr); err != nil {
			return err
		}
		var desc [128]uint16
		hr, _, _ = syscall.SyscallN(link.vt.getDescription, uintptr(unsafe.Pointer(link)),
			uintptr(unsafe.Pointer(&desc[0])), uintptr(len(desc)))
		if err := checkHR(hr); err != nil {
			return err
		}
		description = windows.UTF16ToString(desc[:])
		const rawPath = 4 // SLGP_RAWPATH
		var buf [32768]uint16
		hr, _, _ = syscall.SyscallN(link.vt.getPath, uintptr(unsafe.Pointer(link)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, rawPath)
		target = windows.UTF16ToString(buf[:])
		return checkHR(hr)
	})
	return
}
