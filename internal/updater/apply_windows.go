//go:build windows

package updater

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// CleanupOldBinary removes the previous executable left behind as `<exe>.old` after a self-update.
func CleanupOldBinary(currentExe string) {
	if currentExe == "" {
		return
	}
	_ = os.Remove(currentExe + ".old")
}

// ApplyAndRelaunch atomically swaps the running Windows executable with the SHA256-verified
// staged binary and launches the updated process detached so the caller can exit cleanly.
func ApplyAndRelaunch(currentExe, stagedExe string, extraArgs []string) error {
	if currentExe == "" || stagedExe == "" {
		return errors.New("updater: missing executable path")
	}
	st, err := os.Stat(stagedExe)
	if err != nil || st.Size() < 1024 {
		return fmt.Errorf("updater: staged binary invalid: %w", err)
	}

	backup := currentExe + ".old"
	_ = os.Remove(backup)

	// Windows allows renaming a currently executing image while running.
	if err := os.Rename(currentExe, backup); err != nil {
		return fmt.Errorf("updater: rename running binary: %w", err)
	}

	if err := moveOrCopyFile(stagedExe, currentExe); err != nil {
		// Roll back immediately so the user is never left without a binary.
		_ = os.Rename(backup, currentExe)
		return fmt.Errorf("updater: install updated binary: %w", err)
	}

	cmd := exec.Command(currentExe, extraArgs...)
	cmd.Dir = filepath.Dir(currentExe)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		// Roll back if the new binary failed to spawn.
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
