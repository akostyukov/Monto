package main

import (
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"gioui.org/app"
)

var (
	user32         = syscall.NewLazyDLL("user32.dll")
	createWindow   = user32.NewProc("CreateWindowExW")
	getWindowLong  = user32.NewProc("GetWindowLongW")
	setWindowLong  = user32.NewProc("SetWindowLongW")
	setWindowPos   = user32.NewProc("SetWindowPos")
	getCursorPos   = user32.NewProc("GetCursorPos")
	screenToClient = user32.NewProc("ScreenToClient")
	redrawWindow   = user32.NewProc("RedrawWindow")
	showWindow     = user32.NewProc("ShowWindow")
	messageBox     = user32.NewProc("MessageBoxW")
	gdi32          = syscall.NewLazyDLL("gdi32.dll")
	getStockObject = gdi32.NewProc("GetStockObject")
	setBrushColor  = gdi32.NewProc("SetDCBrushColor")
	setBkColor     = gdi32.NewProc("SetBkColor")
	dialogs        = syscall.NewLazyDLL("comdlg32.dll")
	openDialog     = dialogs.NewProc("GetOpenFileNameW")
	saveDialog     = dialogs.NewProc("GetSaveFileNameW")
	dialogError    = dialogs.NewProc("CommDlgExtendedError")
	shell32        = syscall.NewLazyDLL("shell32.dll")
	acceptDrops    = shell32.NewProc("DragAcceptFiles")
	dropFile       = shell32.NewProc("DragQueryFileW")
	finishDrop     = shell32.NewProc("DragFinish")
	controls       = syscall.NewLazyDLL("comctl32.dll")
	subclass       = controls.NewProc("SetWindowSubclass")
	nextSubclass   = controls.NewProc("DefSubclassProc")
)

func wide(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

// Gio sets per-monitor DPI on its window thread. Set the same default before
// creating any windows so mpv's own threads also size the child in physical pixels.
func enablePerMonitorDPI() {
	const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	set := user32.NewProc("SetProcessDpiAwarenessContext")
	if set.Find() == nil {
		set.Call(perMonitorV2)
	}
}

func colorRef(rgb uint32) uint32 {
	return (rgb&0xff)<<16 | (rgb & 0xff00) | rgb>>16
}

// Keep the native Windows title bar and its snap menu. The attributes only
// affect this window; older versions of DWM can ignore them.
func styleTitleBar(hwnd uintptr) {
	set := syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	if set.Find() != nil {
		return
	}
	const (
		useDarkMode  = 20
		captionColor = 35
	)
	dark := uint32(1)
	caption := colorRef(panel)
	set.Call(hwnd, useDarkMode, uintptr(unsafe.Pointer(&dark)), unsafe.Sizeof(dark))
	set.Call(hwnd, captionColor, uintptr(unsafe.Pointer(&caption)), unsafe.Sizeof(caption))
}

func showError(err error) {
	messageBox.Call(0, uintptr(unsafe.Pointer(wide(err.Error()))),
		uintptr(unsafe.Pointer(wide(appName))), 0x10)
}

type fileChoice struct {
	dropped bool
	name    string
	err     error
	save    bool
}

type videoHost struct {
	parent, handle uintptr
	bounds         image.Rectangle
	files          chan fileChoice
	window         *app.Window
	lastDragFrame  time.Time // Only accessed on the native window thread.
}

func newHost(w *app.Window, parent uintptr) (*videoHost, error) {
	const (
		styleIndex   = 0xfffffff0 // GWL_STYLE
		clipChildren = 0x02000000
		clipSiblings = 0x04000000
		child        = 0x40000000
		disabled     = 0x08000000
	)
	h := &videoHost{window: w, parent: parent, files: make(chan fileChoice, 4)}
	var createErr error
	w.Run(func() {
		styleTitleBar(parent)
		style, _, _ := getWindowLong.Call(parent, styleIndex)
		setWindowLong.Call(parent, styleIndex, style|clipChildren)
		// The disabled container passes mouse input to the Gio parent.
		// mpv creates its own output window inside it via the wid option.
		h.handle, _, createErr = createWindow.Call(
			0, uintptr(unsafe.Pointer(wide("STATIC"))), 0,
			child|disabled|clipChildren|clipSiblings, 0, 0, 1, 1,
			parent, 0, 0, 0)
		if h.handle == 0 {
			return
		}
		h.installWindowHandler()
	})
	if h.handle == 0 {
		return nil, fmt.Errorf("Создание области видео: %v", createErr)
	}
	return h, nil
}

// Gio sets per-monitor DPI awareness on the window thread. Use that thread
// and the parent HWND so the result matches pointer.Event.Position in pixels.
func (h *videoHost) cursor() (pt image.Point, ok bool) {
	h.window.Run(func() {
		h.lastDragFrame = time.Now()
		var p struct{ x, y int32 }
		if r, _, _ := getCursorPos.Call(uintptr(unsafe.Pointer(&p))); r == 0 {
			return
		}
		if r, _, _ := screenToClient.Call(h.parent, uintptr(unsafe.Pointer(&p))); r != 0 {
			pt, ok = image.Pt(int(p.x), int(p.y)), true
		}
	})
	return
}

func (h *videoHost) place(rect image.Rectangle) {
	if rect == h.bounds {
		return
	}
	h.bounds = rect
	h.window.Run(func() {
		if rect.Empty() {
			showWindow.Call(h.handle, 0)
			return
		}
		const flags = 0x0004 | 0x0010 | 0x0040 // NOZORDER | NOACTIVATE | SHOWWINDOW
		setWindowPos.Call(h.handle, 0, uintptr(rect.Min.X), uintptr(rect.Min.Y),
			uintptr(rect.Dx()), uintptr(rect.Dy()), flags)
	})
}

func (h *videoHost) post(choice fileChoice) {
	// Reserve a slot for the active dialog so a burst of file drops
	// cannot leave the editor stuck waiting for its result.
	if choice.dropped && len(h.files) >= cap(h.files)-1 {
		return
	}
	select {
	case h.files <- choice:
		h.window.Invalidate()
	default:
	}
}

func (h *videoHost) installWindowHandler() {
	// Subclass only our top-level window, on the thread that owns it.
	callback := syscall.NewCallback(func(hwnd, msg, wp, lp, id, ref uintptr) uintptr {
		const (
			wmCtlColorStatic = 0x0138
			wmDropFiles      = 0x0233
			wmPointerUpdate  = 0x0245
			firstButton      = 0x0010 // POINTER_MESSAGE_FLAG_FIRSTBUTTON, high word of wParam
		)
		if msg == wmCtlColorStatic && lp == h.handle {
			// mpv resizes asynchronously. Paint any exposed edge like the editor.
			const dcBrush = 18 // DC_BRUSH, owned by Windows
			bg := uintptr(colorRef(background))
			setBkColor.Call(wp, bg)
			setBrushColor.Call(wp, bg)
			brush, _, _ := getStockObject.Call(dcBrush)
			return brush
		}
		if msg == wmDropFiles {
			defer finishDrop.Call(wp)
			n, _, _ := dropFile.Call(wp, 0, 0, 0)
			if n > 0 {
				buf := make([]uint16, n+1)
				dropFile.Call(wp, 0, uintptr(unsafe.Pointer(&buf[0])), n+1)
				h.post(fileChoice{dropped: true, name: syscall.UTF16ToString(buf)})
			}
			return 0
		}
		r, _, _ := nextSubclass.Call(hwnd, msg, wp, lp)
		// Gio normally draws when the Win32 queue is empty. A high-rate
		// mouse can keep it busy. Only force a paint if a frame is overdue,
		// after Gio has received the move, leaving the mpv child untouched.
		if msg == wmPointerUpdate && (wp>>16)&firstButton != 0 && time.Since(h.lastDragFrame) >= 12*time.Millisecond {
			h.lastDragFrame = time.Now()
			const flags = 0x0001 | 0x0080 | 0x0100 // INVALIDATE | NOCHILDREN | UPDATENOW
			redrawWindow.Call(hwnd, 0, 0, flags)
		}
		return r
	})
	ok, _, _ := subclass.Call(h.parent, callback, 1, 0)
	if ok != 0 {
		acceptDrops.Call(h.parent, 1)
	}
}

// OPENFILENAMEW. Keep the dialog on its own OS thread so the Gio message
// loop can continue to service the owner window while the picker is open.
type openFileName struct {
	size                                 uint32
	owner, instance                      uintptr
	filter, customFilter                 *uint16
	customLen, filterIndex               uint32
	file                                 *uint16
	fileLen                              uint32
	fileTitle                            *uint16
	titleLen                             uint32
	initialDir, title                    *uint16
	flags                                uint32
	offset, extension                    uint16
	defaultExt                           *uint16
	customData, hook, template, reserved uintptr
	reservedFlags, flagsEx               uint32
}

func (h *videoHost) chooseFile() {
	name, err := h.videoDialog("")
	h.post(fileChoice{name: name, err: err})
}

func (h *videoHost) chooseOutput(input string) {
	name, err := h.videoDialog(input)
	h.post(fileChoice{save: true, name: name, err: err})
}

// OPENFILENAMEW expects pairs of names and patterns, followed by an
// extra NUL. The open dialog shows all supported files at once.
func openFilter() string {
	patterns := make([]string, len(inputFormats))
	for i, ext := range inputFormats {
		patterns[i] = "*" + ext
	}
	return "Видео (" + strings.Join(patterns, ", ") + ")\x00" + strings.Join(patterns, ";") + "\x00\x00"
}

func saveFilters(formats []string) string {
	var filter strings.Builder
	for _, ext := range formats {
		fmt.Fprintf(&filter, "Видео %s (*%s)\x00*%s\x00", strings.ToUpper(ext[1:]), ext, ext)
	}
	filter.WriteByte(0)
	return filter.String()
}

// An empty input opens a recording. Otherwise offer a new file beside it.
func (h *videoHost) videoDialog(input string) (string, error) {
	const (
		hideReadOnly     = 0x0004
		noChangeDir      = 0x0008
		pathMustExist    = 0x0800
		fileMustExist    = 0x1000
		noTestFileCreate = 0x10000
		explorer         = 0x80000
	)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	path := make([]uint16, 32768)
	dialog := openDialog
	filter := openFilter()
	dlg := openFileName{
		owner: h.parent, filterIndex: 1,
		file: &path[0], fileLen: uint32(len(path)), title: wide("Открыть видео"),
		flags: explorer | pathMustExist | noChangeDir | hideReadOnly,
	}
	if input == "" {
		dlg.flags |= fileMustExist
	} else {
		formats := exportFormats(input)
		if len(formats) == 0 {
			return "", fmt.Errorf("Для экспорта нужна запись %s", inputFormatLabel)
		}
		ext := formats[0]
		name, err := suggestedOutput(input, ext)
		if err != nil {
			return "", err
		}
		initial, err := syscall.UTF16FromString(name)
		if err != nil || len(initial) > len(path) {
			return "", fmt.Errorf("Слишком длинный путь для экспорта")
		}
		copy(path, initial)
		dialog = saveDialog
		filter = saveFilters(formats)
		dlg.title = wide("Сохранить фрагмент")
		dlg.initialDir = wide(filepath.Dir(input))
		// Explorer updates the default suffix on filter changes only if
		// the dialog starts with a non-empty default extension.
		dlg.defaultExt = wide(ext[1:])
		dlg.flags |= noTestFileCreate
	}
	filter16 := utf16.Encode([]rune(filter))
	dlg.filter = &filter16[0]
	dlg.size = uint32(unsafe.Sizeof(dlg))
	r, _, _ := dialog.Call(uintptr(unsafe.Pointer(&dlg)))
	if r == 0 {
		if code, _, _ := dialogError.Call(); code != 0 {
			return "", fmt.Errorf("Проводник недоступен (0x%X)", code)
		}
		return "", nil
	}
	name := syscall.UTF16ToString(path)
	if input == "" {
		return name, nil
	}
	return saveOutputPath(input, name, dlg.filterIndex)
}

func saveOutputPath(input, name string, filterIndex uint32) (string, error) {
	formats := exportFormats(input)
	// OPENFILENAMEW numbers the filters from one.
	if filterIndex == 0 || filterIndex > uint32(len(formats)) {
		return "", fmt.Errorf("Выбери доступный формат экспорта")
	}
	ext := formats[filterIndex-1]
	// Windows may leave the suggested suffix in place on a filter change.
	// Only replace video suffixes, preserving dots elsewhere in the name.
	dir, stem := filepath.Split(name)
	stem = strings.TrimRight(stem, " .")
	for suffix := filepath.Ext(stem); supportedContainer(suffix); suffix = filepath.Ext(stem) {
		stem = strings.TrimRight(strings.TrimSuffix(stem, suffix), " .")
	}
	if stem == "" || !filepath.IsLocal(stem+ext) {
		return "", fmt.Errorf("Укажи имя файла для экспорта")
	}
	name = dir + stem + ext
	if strings.EqualFold(filepath.Clean(name), filepath.Clean(input)) {
		return "", fmt.Errorf("Нельзя заменить исходную запись. Выбери другое имя")
	}
	if err := checkOutputPath(name); err != nil {
		return "", err
	}
	return name, nil
}

var errOutputExists = errors.New("Файл уже существует. Выбери другое имя")

func checkOutputPath(name string) error {
	// A dangling symlink also occupies the destination name.
	_, err := os.Lstat(name)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return errors.New("Не удалось проверить путь для экспорта")
	}
	return errOutputExists
}

func suggestedOutput(input, ext string) (string, error) {
	base := strings.TrimSuffix(input, filepath.Ext(input)) + "-cut"
	name := base + ext
	for i := 2; ; i++ {
		if err := checkOutputPath(name); err != errOutputExists {
			return name, err
		}
		name = fmt.Sprintf("%s-%d%s", base, i, ext)
	}
}
