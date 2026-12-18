// Run from the repository root with go run ./cmd/release.
package main

import (
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"monto/internal/portable"
)

const icon = "monto_windows_amd64.syso"

func main() {
	if err := release(); err != nil {
		fmt.Fprintln(os.Stderr, "Не удалось собрать релиз Monto.", err)
		os.Exit(1)
	}
}

func release() error {
	if runtime.GOARCH != "amd64" {
		return errors.New("релиз поддерживается на Windows x64")
	}
	files := portable.WindowsFiles()
	for _, path := range files[1:] {
		if err := checkBinary(path); err != nil {
			return err
		}
	}
	if err := os.MkdirAll("dist", 0755); err != nil {
		return err
	}
	// Keep generated sources out of the editor and never overwrite the
	// development executable. Publish only after both builds have succeeded.
	work, err := os.MkdirTemp("dist", ".build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	fmt.Println("1/3  Сборка редактора")
	inner := filepath.Join(work, "editor")
	if err := os.Mkdir(inner, 0700); err != nil {
		return err
	}
	files[0] = filepath.Join(inner, files[0])
	if err := build(".", "nocgo", files[0]); err != nil {
		return err
	}
	fmt.Println("2/3  Сжатие редактора, libmpv, FFmpeg и FFprobe в Zstandard")
	start := time.Now()
	if err := stage(work, files); err != nil {
		return err
	}
	fmt.Printf("     Упаковка заняла %.1f с\n", time.Since(start).Seconds())
	fmt.Println("3/3  Сборка загрузчика")
	launcher := filepath.Join(work, "Monto.exe")
	if err := build("./"+filepath.ToSlash(work), "portable", launcher); err != nil {
		return err
	}
	if err := checkBinary(launcher); err != nil {
		return err
	}
	dest := filepath.Join("dist", "Monto.exe")
	if err := os.Rename(launcher, dest); err != nil {
		return err
	}
	if info, err := os.Stat(dest); err == nil {
		fmt.Printf("Готово. %s (%.1f МБ)\n", dest, float64(info.Size())/1e6)
	} else {
		fmt.Println("Готово.", dest)
	}
	return nil
}

func build(pkg, tags, dest string) error {
	cmd := exec.Command("go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath",
		"-tags", tags, "-ldflags", "-H=windowsgui -s -w", "-o", dest, pkg)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	return cmd.Run()
}

func checkBinary(path string) error {
	f, err := pe.Open(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer f.Close()
	isDLL := f.Characteristics&pe.IMAGE_FILE_DLL != 0
	if f.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || isDLL != (filepath.Ext(path) == ".dll") {
		return fmt.Errorf("проверь формат %s, нужен файл для Windows x64", path)
	}
	return nil
}

func stage(work string, files []string) error {
	for _, path := range []string{"cmd/launcher/main_windows.go", icon} {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(work, filepath.Base(path)), data, 0600); err != nil {
			return err
		}
	}
	dst, err := os.Create(filepath.Join(work, "runtime.zip"))
	if err != nil {
		return err
	}
	if err := portable.Pack(dst, ".", files); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}
