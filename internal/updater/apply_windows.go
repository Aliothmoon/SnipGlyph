//go:build windows

package updater

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// CleanupOldBinary removes the previous executable left behind as `<exe>.old` after a self-update.
func CleanupOldBinary(currentExe string) {
	if currentExe == "" {
		return
	}
	_ = os.Remove(currentExe + ".old")
}

// WaitForPIDExit waits up to timeoutMs for the given process ID to exit cleanly
// (used by a self-updated binary before acquiring the single-instance mutex).
func WaitForPIDExit(pid int, timeoutMs uint32) {
	if pid <= 0 {
		return
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_, _ = windows.WaitForSingleObject(h, timeoutMs)
}

// ApplyAndRelaunch atomically swaps the running Windows executable with the SHA256-verified
// staged binary and launches the updated process detached with `--wait-pid <oldPID>` so
// the new instance waits for the old process to exit and release its single-instance mutex.
func ApplyAndRelaunch(currentExe, stagedExe string, extraArgs []string) error {
	if currentExe == "" || stagedExe == "" {
		return errors.New("updater: missing executable path")
	}
	st, err := os.Stat(stagedExe)
	if err != nil {
		return fmt.Errorf("updater: staged binary invalid: %w", err)
	}
	if st.Size() < 1024 {
		return fmt.Errorf("updater: staged binary too small (%d bytes)", st.Size())
	}

	backup := currentExe + ".old"
	_ = os.Remove(backup)

	if err := os.Rename(currentExe, backup); err != nil {
		return fmt.Errorf("updater: rename running binary: %w", err)
	}

	if err := moveOrCopyFile(stagedExe, currentExe); err != nil {
		_ = os.Rename(backup, currentExe)
		return fmt.Errorf("updater: install updated binary: %w", err)
	}

	launchArgs := make([]string, 0, len(extraArgs)+2)
	launchArgs = append(launchArgs, "--wait-pid", strconv.Itoa(os.Getpid()))
	launchArgs = append(launchArgs, extraArgs...)

	cmd := exec.Command(currentExe, launchArgs...)
	cmd.Dir = filepath.Dir(currentExe)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		_ = os.Remove(currentExe)
		_ = os.Rename(backup, currentExe)
		return fmt.Errorf("updater: relaunch updated binary: %w", err)
	}
	return nil
}

func moveOrCopyFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	_ = os.Remove(src)
	return nil
}
