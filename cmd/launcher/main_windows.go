//go:build portable

// The release builder stages this file with runtime.zip and the Windows icon.
// In particular, keep go-mpv out of this process: it needs the DLL at init.
package main

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"golang.org/x/sys/windows"

	"monto/internal/portable"
)

//go:embed runtime.zip
var payload string

func main() {
	err := portable.Run(payload, portable.WindowsFiles(), os.Args[1:])
	if err == nil {
		return
	}
	code := 1
	description := "Не удалось запустить Monto.\n\n" + err.Error()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
		if code == 1 {
			// The editor already displayed its own error dialog.
			os.Exit(code)
		}
		// Library initialization can fail before the editor reaches main.
		description = fmt.Sprintf("Редактор Monto неожиданно завершил работу.\nКод ошибки 0x%08X.", uint32(code))
	}
	title, _ := windows.UTF16PtrFromString("Monto")
	message, _ := windows.UTF16PtrFromString(description)
	windows.MessageBox(0, message, title, windows.MB_ICONERROR)
	os.Exit(code)
}
