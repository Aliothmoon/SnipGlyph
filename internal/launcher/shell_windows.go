//go:build windows

package launcher

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/winapi"
)

var (
	modShellOle32       = windows.NewLazySystemDLL("ole32.dll")
	procShellCoInitEx   = modShellOle32.NewProc("CoInitializeEx")
	procShellCoUninit   = modShellOle32.NewProc("CoUninitialize")
	modPowrProf         = windows.NewLazySystemDLL("powrprof.dll")
	procSetSuspendState = modPowrProf.NewProc("SetSuspendState")
	procLockWorkStation = winapi.User32.NewProc("LockWorkStation")
	procSHEmptyRecycle  = winapi.Shell32.NewProc("SHEmptyRecycleBinW")
	procShellExecuteExW = winapi.Shell32.NewProc("ShellExecuteExW")
	procGetDriveTypeW   = winapi.Kernel32.NewProc("GetDriveTypeW")
)

// goShellRun executes blocking Win32 shell verbs on a dedicated STA goroutine so the
// UI pump never stalls on slow app launches, network paths, UAC prompts, or Recycle Bin I/O.
func goShellRun(fn func()) {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		const coinitSTA = 0x2 | 0x4 // COINIT_APARTMENTTHREADED | COINIT_DISABLE_OLE1DDE
		hr, _, _ := procShellCoInitEx.Call(0, coinitSTA)
		if int32(hr) >= 0 {
			defer procShellCoUninit.Call()
		}
		fn()
	}()
}

func shellExecVerb(verb, target, params, dir string, show int32) {
	goShellRun(func() {
		v, err := windows.UTF16PtrFromString(verb)
		if err != nil {
			return
		}
		t, err := windows.UTF16PtrFromString(target)
		if err != nil {
			return
		}
		var p, d *uint16
		var pPtr, dPtr uintptr
		if params != "" {
			p, err = windows.UTF16PtrFromString(params)
			if err != nil {
				return
			}
			pPtr = uintptr(unsafe.Pointer(p))
		}
		if dir != "" {
			d, err = windows.UTF16PtrFromString(dir)
			if err != nil {
				return
			}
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
		runtime.KeepAlive(v)
		runtime.KeepAlive(t)
		runtime.KeepAlive(p)
		runtime.KeepAlive(d)
	})
}

// IsURLLikeTarget reports whether s is a URL or shell URI scheme rather than a filesystem path.
func IsURLLikeTarget(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") ||
		strings.HasPrefix(l, "ms-settings:") || strings.HasPrefix(l, "mailto:") ||
		strings.HasPrefix(l, "shell:")
}

func ShellOpenPath(path string) {
	shellExecVerb("open", path, "", filepath.Dir(path), 1)
}

func ShellOpenAdmin(path string) {
	shellExecVerb("runas", path, "", filepath.Dir(path), 1)
}

func ShellOpenURL(u string) {
	l := strings.ToLower(strings.TrimSpace(u))
	if !strings.HasPrefix(l, "http://") && !strings.HasPrefix(l, "https://") {
		return
	}
	shellExecVerb("open", strings.TrimSpace(u), "", "", 1)
}

// ShellOpenTarget launches a local file/exe/folder or URL with optional args and working directory.
func ShellOpenTarget(target, args, workDir string) {
	t := strings.TrimSpace(target)
	if t == "" {
		return
	}
	if IsURLLikeTarget(t) {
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
	shellExecVerb("open", "explorer.exe", fmt.Sprintf(`/select,"%s"`, strings.ReplaceAll(path, "\"", "")), "", 1)
}

// formatWTDirArg safely formats a `-d` argument for Windows Terminal (wt.exe),
// avoiding trailing-backslash quote escapes (e.g. `C:\`) and `;` command-separator injection.
func formatWTDirArg(dir string) string {
	d := strings.TrimSpace(dir)
	if d == "" {
		return ""
	}
	d = strings.ReplaceAll(d, "\"", "")
	d = strings.ReplaceAll(d, ";", `\;`)
	if len(d) == 3 && d[1] == ':' && (d[2] == '\\' || d[2] == '/') {
		d = d[:2] + `\.`
	} else {
		d = strings.TrimRight(d, `\/`)
		if len(d) == 2 && d[1] == ':' {
			d += `\.`
		}
	}
	return fmt.Sprintf(`-d "%s"`, d)
}

func ShellOpenTerminalAt(dir string) {
	goShellRun(func() {
		if wt, err := exec.LookPath("wt.exe"); err == nil && wt != "" {
			v, _ := windows.UTF16PtrFromString("open")
			t, _ := windows.UTF16PtrFromString(wt)
			p, _ := windows.UTF16PtrFromString(formatWTDirArg(dir))
			var d *uint16
			var dPtr uintptr
			if dir != "" {
				d, _ = windows.UTF16PtrFromString(dir)
				if d != nil {
					dPtr = uintptr(unsafe.Pointer(d))
				}
			}
			_, _, _ = winapi.ShellExecuteW.Call(0, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(p)), dPtr, 1)
			runtime.KeepAlive(v)
			runtime.KeepAlive(t)
			runtime.KeepAlive(p)
			runtime.KeepAlive(d)
			return
		}
		v, _ := windows.UTF16PtrFromString("open")
		t, _ := windows.UTF16PtrFromString("powershell.exe")
		var d *uint16
		var dPtr uintptr
		if dir != "" {
			d, _ = windows.UTF16PtrFromString(dir)
			if d != nil {
				dPtr = uintptr(unsafe.Pointer(d))
			}
		}
		_, _, _ = winapi.ShellExecuteW.Call(0, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(t)), 0, dPtr, 1)
		runtime.KeepAlive(v)
		runtime.KeepAlive(t)
		runtime.KeepAlive(d)
	})
}

func LockWorkstation() {
	_, _, _ = procLockWorkStation.Call()
}

func SleepComputer() {
	_, _, _ = procSetSuspendState.Call(0, 0, 0)
}

func EmptyRecycleBin() {
	goShellRun(func() {
		const sherbNoConfirmation = 0x00000001
		_, _, _ = procSHEmptyRecycle.Call(0, 0, sherbNoConfirmation)
	})
}

func RestartExplorer() {
	_ = exec.Command("cmd", "/c", "taskkill /f /im explorer.exe && start explorer.exe").Start()
}

type shellExecuteInfoW struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIconMonitor uintptr
	hProcess     uintptr
}

// ShellShowProperties opens the native Windows file/folder Properties dialog off the UI thread.
func ShellShowProperties(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	goShellRun(func() {
		verb, err := windows.UTF16PtrFromString("properties")
		if err != nil {
			return
		}
		file, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return
		}
		const seeMaskInvokeIDList = 0x0000000C
		sei := shellExecuteInfoW{
			cbSize: uint32(unsafe.Sizeof(shellExecuteInfoW{})),
			fMask:  seeMaskInvokeIDList,
			lpVerb: verb,
			lpFile: file,
			nShow:  1,
		}
		_, _, _ = procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
		runtime.KeepAlive(verb)
		runtime.KeepAlive(file)
		runtime.KeepAlive(&sei)
	})
}

// isSafeLocalPath reports whether path is on a local (non-UNC, non-network) drive
// so synchronous os.Stat checks never block the UI thread on unreachable SMB shares.
func isSafeLocalPath(path string) bool {
	p := strings.TrimSpace(path)
	if p == "" || strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) {
		return false
	}
	if len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' {
		root, err := windows.UTF16PtrFromString(strings.ToUpper(p[:2]) + `\`)
		if err != nil {
			return false
		}
		const driveRemote = 4
		dt, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(root)))
		runtime.KeepAlive(root)
		return dt != driveRemote
	}
	return true
}
