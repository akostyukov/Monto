package main

import (
	"context"
	"os/exec"
	"syscall"
)

func mediaCommand(ctx context.Context, exe string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	return cmd
}

// MoveFileW never replaces an existing destination, even if a different
// program created it while the video was being encoded.
func publishFile(src, dst string) error {
	a, err := syscall.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	b, err := syscall.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return syscall.MoveFile(a, b)
}
