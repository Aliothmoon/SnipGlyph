//go:build windows

package launcher

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/winapi"
)

var (
	modPowrProf         = windows.NewLazySystemDLL("powrprof.dll")
	procSetSuspendState = modPowrProf.NewProc("SetSuspendState")
	procLockWorkStation = winapi.User32.NewProc("LockWorkStation")
	procSHEmptyRecycle  = winapi.Shell32.NewProc("SHEmptyRecycleBinW")
)

func shellExecVerb(verb, target, params, dir string, show int32) {
	v, _ := windows.UTF16PtrFromString(verb)
	t, _ := windows.UTF16PtrFromString(target)
	var pPtr, dPtr uintptr
	if params != "" {
		p, _ := windows.UTF16PtrFromString(params)
		pPtr = uintptr(unsafe.Pointer(p))
	}
	if dir != "" {
		d, _ := windows.UTF16PtrFromString(dir)
		dPtr = uintptr(unsafe.Pointer(d))
	}
	_, _, _ = winapi.ShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(v)),
		uintptr(unsafe.Pointer(t)),
		pPtr,
		dPtr,
		uintptr(show),
	)
}

func ShellOpenPath(path string) {
	shellExecVerb("open", path, "", filepath.Dir(path), 1)
}

func ShellOpenAdmin(path string) {
	shellExecVerb("runas", path, "", filepath.Dir(path), 1)
}

func ShellOpenURL(u string) {
	shellExecVerb("open", u, "", "", 1)
}

// ShellOpenTarget launches a local file/exe/folder or URL with optional args and working directory.
func ShellOpenTarget(target, args, workDir string) {
	t := strings.TrimSpace(target)
	if t == "" {
		return
	}
	lower := strings.ToLower(t)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "ms-settings:") || strings.HasPrefix(lower, "mailto:") ||
		strings.HasPrefix(lower, "shell:") {
		shellExecVerb("open", t, args, "", 1)
		return
	}
	dir := strings.TrimSpace(workDir)
	if dir == "" {
		dir = filepath.Dir(t)
	}
	shellExecVerb("open", t, args, dir, 1)
}

func ShellRevealInExplorer(path string) {
	shellExecVerb("open", "explorer.exe", fmt.Sprintf(`/select,"%s"`, path), "", 1)
}

func ShellOpenTerminalAt(dir string) {
	if wt, err := exec.LookPath("wt.exe"); err == nil && wt != "" {
		shellExecVerb("open", wt, fmt.Sprintf(`-d "%s"`, dir), dir, 1)
		return
	}
	shellExecVerb("open", "powershell.exe", "", dir, 1)
}

func LockWorkstation() {
	_, _, _ = procLockWorkStation.Call()
}

func SleepComputer() {
	_, _, _ = procSetSuspendState.Call(0, 0, 0)
}

func EmptyRecycleBin() {
	const sherbNoConfirmation = 0x00000001
	_, _, _ = procSHEmptyRecycle.Call(0, 0, sherbNoConfirmation)
}

func RestartExplorer() {
	_ = exec.Command("cmd", "/c", "taskkill /f /im explorer.exe && start explorer.exe").Start()
}
