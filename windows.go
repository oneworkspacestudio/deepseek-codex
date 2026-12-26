//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	overlapped := new(windows.Overlapped)
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped)
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func childProcess(cmd *exec.Cmd, home, work string) {
	cmd.Dir = work
	// Use the Windows installation's tools and the verified package. Keep
	// product, proxy, identity and provider variables out of Codex entirely.
	system := os.Getenv("SystemRoot")
	cmd.Env = []string{
		"SystemRoot=" + system, "WINDIR=" + system,
		"PATH=" + filepath.Join(system, "System32") + ";" + system,
		"PATHEXT=.COM;.EXE;.BAT;.CMD",
		"USERPROFILE=" + home, "HOME=" + home,
		"LOCALAPPDATA=" + home, "APPDATA=" + home,
		"TEMP=" + filepath.Join(home, "tmp"), "TMP=" + filepath.Join(home, "tmp"),
		"CODEX_HOME=" + home,
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

func startWorker(data string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "worker", "--data", data)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
	// The worker uses only its private DPAPI state. Workspace identity
	// credentials belong to the separate dashboard process.
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "WINDIR=" + os.Getenv("WINDIR")}
	if err = cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func autostart(data string, enable bool) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	name := "MyAgent-" + fingerprint([]byte(strings.ToUpper(data)))[:16]
	if !enable {
		err = key.DeleteValue(name)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	command := windows.ComposeCommandLine([]string{exe, "--headless", "--data", data, "--resume"})
	if len(command) > 260 {
		return errors.New("choose a shorter installation and data path for Windows logon")
	}
	return key.SetStringValue(name, command)
}

func showError(message string) {
	window := windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW")
	text, _ := windows.UTF16PtrFromString(message)
	title, _ := windows.UTF16PtrFromString("My Agent")
	window.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), 0x10)
}
