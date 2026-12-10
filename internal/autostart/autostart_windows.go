// Package autostart starts the program at sign-in through a per-user Startup
// folder shortcut (.lnk), which needs no administrator rights, appears cleanly
// in Task Manager's Startup Apps list, and survives Explorer crash-restarts
// that skip HKCU\...\Run.
//
// Legacy HKCU\...\Run entries written by older versions are recognized by
// Status, migrated automatically on Enable, and cleaned up on Disable.
package autostart

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"SnipGlyph/internal/winapi"
)

// Keys under HKEY_CURRENT_USER and Startup folder resolver; variables so tests
// can point at throwaway scratch keys and a temp directory.
var (
	// Legacy Run key, kept for seamless migration and cleanup.
	runKey         = `Software\Microsoft\Windows\CurrentVersion\Run`
	runApprovedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`

	// Task Manager / Windows Settings Startup Apps approval state for Startup folder .lnk items.
	startupApprovedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\StartupFolder`

	startupDirFunc = defaultStartupDir
)

// approvedEnabled is the canonical 12-byte REG_BINARY value Windows writes
// when a startup item is enabled in Task Manager / Settings.
var approvedEnabled = []byte{0x02, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}

var (
	clsidShellLink  = windows.GUID{Data1: 0x00021401, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellLinkW  = windows.GUID{Data1: 0x000214f9, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIPersistFile = windows.GUID{Data1: 0x0000010b, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

const (
	clsctxInprocServer      = 0x1
	coinitApartmentThreaded = 0x2
	stgmRead                = 0x0
	slgpRawPath             = 0x4
)

// IShellLinkW vtable (shobjidl.h).
type iShellLinkWVtbl struct {
	QueryInterface      uintptr
	AddRef              uintptr
	Release             uintptr
	GetPath             uintptr
	GetIDList           uintptr
	SetIDList           uintptr
	GetDescription      uintptr
	SetDescription      uintptr
	GetWorkingDirectory uintptr
	SetWorkingDirectory uintptr
	GetArguments        uintptr
	SetArguments        uintptr
	GetHotkey           uintptr
	SetHotkey           uintptr
	GetShowCmd          uintptr
	SetShowCmd          uintptr
	GetIconLocation     uintptr
	SetIconLocation     uintptr
	SetRelativePath     uintptr
	Resolve             uintptr
	SetPath             uintptr
}

type iShellLinkW struct {
	vtbl *iShellLinkWVtbl
}

// IPersistFile vtable (objidl.h).
type iPersistFileVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	GetClassID     uintptr
	IsDirty        uintptr
	Load           uintptr
	Save           uintptr
	SaveCompleted  uintptr
	GetCurFile     uintptr
}

type iPersistFile struct {
	vtbl *iPersistFileVtbl
}

func defaultStartupDir() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Startup, windows.KF_FLAG_CREATE)
	if err == nil && dir != "" {
		return dir, nil
	}
	appData := os.Getenv("APPDATA")
	if appData == "" {
		if err != nil {
			return "", fmt.Errorf("resolve Startup folder: %w", err)
		}
		return "", errors.New("resolve Startup folder: APPDATA is empty")
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup"), nil
}

func linkFileName(name string) string {
	if strings.HasSuffix(strings.ToLower(name), ".lnk") {
		return name
	}
	return name + ".lnk"
}

func linkFullPath(name string) (string, error) {
	dir, err := startupDirFunc()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, linkFileName(name)), nil
}

// NormalizeExePath resolves archived upgrade backup paths (both "<stem>.exe.old.<ts>"
// and "<stem>.old.<ts>.exe") back to the canonical sibling "<stem>.exe" when present,
// preventing temporary upgrade backups from being written into Windows autostart entries.
func NormalizeExePath(exe string) string {
	if exe == "" {
		return ""
	}
	base := filepath.Base(exe)
	lower := strings.ToLower(base)
	var canonical string
	if idx := strings.Index(lower, ".exe.old."); idx > 0 {
		canonical = base[:idx+4]
	} else if strings.HasSuffix(lower, ".exe.old") && len(lower) > len(".exe.old") {
		canonical = base[:len(lower)-len(".old")]
	} else if strings.HasSuffix(lower, ".exe") {
		stem := base[:len(base)-4]
		stemLower := lower[:len(lower)-4]
		if idx := strings.LastIndex(stemLower, ".old."); idx > 0 {
			canonical = stem[:idx] + ".exe"
		} else if strings.HasSuffix(stemLower, ".old") && len(stemLower) > len(".old") {
			canonical = stem[:len(stem)-4] + ".exe"
		}
	}
	if canonical == "" {
		return exe
	}
	candidate := filepath.Join(filepath.Dir(exe), canonical)
	if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
		return candidate
	}
	return exe
}

// Status reports whether name starts at sign-in, and the command it runs.
// An entry switched off in Task Manager counts as disabled.
//
// Startup folder shortcuts take precedence; if none exists, Status falls back
// to legacy HKCU\...\Run entries so upgrades migrate seamlessly.
func Status(name string) (enabled bool, command string, err error) {
	lnkPath, err := linkFullPath(name)
	if err != nil {
		return false, "", err
	}
	if _, statErr := os.Stat(lnkPath); statErr == nil {
		target, args, readErr := readShellLink(lnkPath)
		if readErr != nil {
			return false, "", readErr
		}
		cmd := joinCommand(target, args)
		return !disabledInTaskManager(startupApprovedKey, linkFileName(name)), cmd, nil
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return false, "", statErr
	}

	// Fall back to legacy HKCU\...\Run entry.
	legacyCmd, exists, err := readRunValue(name)
	if err != nil || !exists {
		return false, "", err
	}
	return !disabledInTaskManager(runApprovedKey, name), legacyCmd, nil
}

// NeedsSync reports whether an enabled autostart entry needs to be written or
// repaired — for example migrating from legacy HKCU\...\Run to a Startup folder
// shortcut, cleaning up a leftover duplicate Run entry, updating exe/args, or
// populating a missing StartupApproved\StartupFolder approval value.
func NeedsSync(name, exe string, args ...string) bool {
	lnkPath, err := linkFullPath(name)
	if err != nil {
		return false
	}
	if _, statErr := os.Stat(lnkPath); statErr != nil {
		return true
	}
	target, rawArgs, err := readShellLink(lnkPath)
	if err != nil {
		return true
	}
	if !Points(joinCommand(target, rawArgs), exe, args...) {
		return true
	}
	if !hasExplicitApproval(startupApprovedKey, linkFileName(name)) {
		return true
	}
	if _, legacyExists, err := readRunValue(name); err == nil && legacyExists {
		return true
	}
	return false
}

// Enable makes exe start at sign-in via a Startup folder shortcut under name
// (with optional args), writes an explicit enabled StartupApproved record, and
// removes any legacy HKCU\...\Run entry so Task Manager shows a single clean item.
func Enable(name, exe string, args ...string) error {
	lnkPath, err := linkFullPath(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lnkPath), 0o755); err != nil {
		return fmt.Errorf("create Startup folder: %w", err)
	}
	if err := writeShellLink(lnkPath, exe, formatArgs(args), name); err != nil {
		return err
	}
	if err := writeApprovedEnabled(startupApprovedKey, linkFileName(name)); err != nil {
		return err
	}
	// Clean up legacy Run key + its approval entry so Task Manager never shows duplicates.
	_ = deleteValue(runKey, name)
	_ = deleteValue(runApprovedKey, name)
	return nil
}

// Disable stops name from starting at sign-in, removing both the Startup folder
// shortcut and any legacy HKCU\...\Run entry along with their approval values.
func Disable(name string) error {
	lnkPath, err := linkFullPath(name)
	if err != nil {
		return err
	}
	if err := os.Remove(lnkPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := deleteValue(startupApprovedKey, linkFileName(name)); err != nil {
		return err
	}
	if err := deleteValue(runKey, name); err != nil {
		return err
	}
	return deleteValue(runApprovedKey, name)
}

func readRunValue(name string) (command string, exists bool, err error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer k.Close()
	command, _, err = k.GetStringValue(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return command, true, nil
}

// disabledInTaskManager reads the StartupApproved flag: the low bit of the
// first byte is set (e.g. 0x03, 0x05, 0x07) when switched off.
func disabledInTaskManager(key, valueName string) bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetBinaryValue(valueName)
	return err == nil && len(v) > 0 && v[0]&1 != 0
}

// hasExplicitApproval reports whether StartupApproved contains a valid enabled
// 12-byte binary record (first byte even, e.g. 0x02).
func hasExplicitApproval(key, valueName string) bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetBinaryValue(valueName)
	return err == nil && len(v) >= 12 && v[0]&1 == 0 && v[0] != 0
}

func writeApprovedEnabled(key, valueName string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetBinaryValue(valueName, approvedEnabled)
}

func deleteValue(key, name string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// withSTA runs fn on a dedicated OS-locked STA goroutine so Shell COM calls
// never clash with the caller goroutine's thread or apartment state.
//
//go:uintptrescapes
func vtblCall(fn uintptr, args ...uintptr) (uintptr, uintptr, syscall.Errno) {
	return syscall.SyscallN(fn, args...)
}

func withSTA(fn func() error) error {
	ch := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := winapi.CoInitializeEx.Call(0, coinitApartmentThreaded)
		if int32(hr) < 0 {
			ch <- fmt.Errorf("CoInitializeEx: 0x%08x", uint32(hr))
			return
		}
		defer winapi.CoUninitialize.Call()
		ch <- fn()
	}()
	return <-ch
}

func writeShellLink(lnkPath, exe, rawArgs, desc string) error {
	return withSTA(func() error {
		var sl *iShellLinkW
		hr, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidShellLink)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIShellLinkW)),
			uintptr(unsafe.Pointer(&sl)),
		)
		if int32(hr) < 0 || sl == nil {
			return fmt.Errorf("CoCreateInstance(ShellLink): 0x%08x", uint32(hr))
		}
		defer vtblCall(sl.vtbl.Release, uintptr(unsafe.Pointer(sl)))

		exePtr, err := windows.UTF16PtrFromString(exe)
		if err != nil {
			return err
		}
		hr, _, _ = vtblCall(sl.vtbl.SetPath, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(exePtr)))
		if int32(hr) < 0 {
			return fmt.Errorf("IShellLinkW.SetPath: 0x%08x", uint32(hr))
		}

		argsPtr, err := windows.UTF16PtrFromString(rawArgs)
		if err != nil {
			return err
		}
		hr, _, _ = vtblCall(sl.vtbl.SetArguments, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(argsPtr)))
		if int32(hr) < 0 {
			return fmt.Errorf("IShellLinkW.SetArguments: 0x%08x", uint32(hr))
		}

		if workDir := filepath.Dir(exe); workDir != "" && workDir != "." {
			if dirPtr, dirErr := windows.UTF16PtrFromString(workDir); dirErr == nil {
				_, _, _ = vtblCall(sl.vtbl.SetWorkingDirectory, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(dirPtr)))
			}
		}
		_, _, _ = vtblCall(sl.vtbl.SetIconLocation, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(exePtr)), 0)
		if desc != "" {
			if descPtr, descErr := windows.UTF16PtrFromString(desc); descErr == nil {
				_, _, _ = vtblCall(sl.vtbl.SetDescription, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(descPtr)))
			}
		}

		var pf *iPersistFile
		hr, _, _ = vtblCall(
			sl.vtbl.QueryInterface,
			uintptr(unsafe.Pointer(sl)),
			uintptr(unsafe.Pointer(&iidIPersistFile)),
			uintptr(unsafe.Pointer(&pf)),
		)
		if int32(hr) < 0 || pf == nil {
			return fmt.Errorf("QueryInterface(IPersistFile): 0x%08x", uint32(hr))
		}
		defer vtblCall(pf.vtbl.Release, uintptr(unsafe.Pointer(pf)))

		lnkPtr, err := windows.UTF16PtrFromString(lnkPath)
		if err != nil {
			return err
		}
		hr, _, _ = vtblCall(pf.vtbl.Save, uintptr(unsafe.Pointer(pf)), uintptr(unsafe.Pointer(lnkPtr)), 1)
		if int32(hr) < 0 {
			return fmt.Errorf("IPersistFile.Save(%s): 0x%08x", lnkPath, uint32(hr))
		}
		return nil
	})
}

func readShellLink(lnkPath string) (exe, rawArgs string, err error) {
	err = withSTA(func() error {
		var sl *iShellLinkW
		hr, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidShellLink)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIShellLinkW)),
			uintptr(unsafe.Pointer(&sl)),
		)
		if int32(hr) < 0 || sl == nil {
			return fmt.Errorf("CoCreateInstance(ShellLink): 0x%08x", uint32(hr))
		}
		defer vtblCall(sl.vtbl.Release, uintptr(unsafe.Pointer(sl)))

		var pf *iPersistFile
		hr, _, _ = vtblCall(
			sl.vtbl.QueryInterface,
			uintptr(unsafe.Pointer(sl)),
			uintptr(unsafe.Pointer(&iidIPersistFile)),
			uintptr(unsafe.Pointer(&pf)),
		)
		if int32(hr) < 0 || pf == nil {
			return fmt.Errorf("QueryInterface(IPersistFile): 0x%08x", uint32(hr))
		}
		defer vtblCall(pf.vtbl.Release, uintptr(unsafe.Pointer(pf)))

		lnkPtr, ptrErr := windows.UTF16PtrFromString(lnkPath)
		if ptrErr != nil {
			return ptrErr
		}
		hr, _, _ = vtblCall(pf.vtbl.Load, uintptr(unsafe.Pointer(pf)), uintptr(unsafe.Pointer(lnkPtr)), stgmRead)
		if int32(hr) < 0 {
			return fmt.Errorf("IPersistFile.Load(%s): 0x%08x", lnkPath, uint32(hr))
		}

		pathBuf := make([]uint16, 4096)
		hr, _, _ = vtblCall(
			sl.vtbl.GetPath,
			uintptr(unsafe.Pointer(sl)),
			uintptr(unsafe.Pointer(&pathBuf[0])),
			uintptr(len(pathBuf)),
			0,
			slgpRawPath,
		)
		if int32(hr) >= 0 {
			exe = windows.UTF16ToString(pathBuf)
		}
		if exe == "" {
			pathBuf[0] = 0
			hr, _, _ = vtblCall(
				sl.vtbl.GetPath,
				uintptr(unsafe.Pointer(sl)),
				uintptr(unsafe.Pointer(&pathBuf[0])),
				uintptr(len(pathBuf)),
				0,
				0,
			)
			if int32(hr) < 0 {
				return fmt.Errorf("IShellLinkW.GetPath: 0x%08x", uint32(hr))
			}
			exe = windows.UTF16ToString(pathBuf)
		}

		argsBuf := make([]uint16, 4096)
		hr, _, _ = vtblCall(
			sl.vtbl.GetArguments,
			uintptr(unsafe.Pointer(sl)),
			uintptr(unsafe.Pointer(&argsBuf[0])),
			uintptr(len(argsBuf)),
		)
		if int32(hr) < 0 {
			return fmt.Errorf("IShellLinkW.GetArguments: 0x%08x", uint32(hr))
		}
		rawArgs = strings.TrimSpace(windows.UTF16ToString(argsBuf))
		return nil
	})
	return exe, rawArgs, err
}

func joinCommand(exe, rawArgs string) string {
	if exe == "" {
		return ""
	}
	cmd := Quote(exe)
	if rawArgs = strings.TrimSpace(rawArgs); rawArgs != "" {
		cmd += " " + rawArgs
	}
	return cmd
}

// Quote returns the command for exe: the path in double quotes, so
// spaces in it are not taken as argument separators.
func Quote(exe string) string { return `"` + exe + `"` }

// Command returns the command line for exe and any extra arguments.
func Command(exe string, args ...string) string {
	return joinCommand(exe, formatArgs(args))
}

// Points reports whether command runs exe with the exact args. The executables are
// compared as files, so case and 8.3 short names (RUNNER~1) don't matter.
func Points(command, exe string, args ...string) bool {
	s := strings.TrimSpace(command)
	var cmdExe, rest string
	if strings.HasPrefix(s, `"`) {
		end := strings.Index(s[1:], `"`)
		if end < 0 {
			return false
		}
		cmdExe = s[1 : 1+end]
		rest = strings.TrimSpace(s[2+end:])
	} else if len(args) == 0 {
		return samePath(s, exe)
	} else {
		cmdExe, rest, _ = strings.Cut(s, " ")
		rest = strings.TrimSpace(rest)
	}
	if !samePath(cmdExe, exe) {
		return false
	}
	return rest == formatArgs(args)
}

// samePath reports whether a and b name the same file: equal ignoring case, or both
// existing and resolving to one file.
func samePath(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

func formatArgs(args []string) string {
	var parts []string
	for _, a := range args {
		if a == "" {
			continue
		}
		if strings.ContainsAny(a, " \t") {
			parts = append(parts, `"`+a+`"`)
		} else {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
}
