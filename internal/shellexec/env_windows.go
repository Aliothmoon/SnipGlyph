//go:build windows

package shellexec

import (
	"os"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"SnipGlyph/internal/winapi"
)

// The keys the logon environment is built from: the machine's and the user's variables.
var envKeys = []struct {
	root registry.Key
	path string
}{
	{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
	{registry.CURRENT_USER, `Environment`},
}

var envState struct {
	sync.Mutex
	seen time.Time         // registry writes up to here are applied (initially: this process's start)
	last map[string]string // the environment last built from the registry
}

// Init notes the environment the registry gives now, so a variable deleted later is also
// dropped. Call it once at startup, off the UI thread.
func Init() {
	envState.Lock()
	defer envState.Unlock()
	if envState.seen.IsZero() {
		envState.seen = processStart()
	}
	if envState.last == nil {
		envState.last, _ = registryEnv()
	}
}

// RefreshEnv brings this process's environment, and explorer's, up to date with the
// registry when a variable was set or deleted there since the last look. Programs started
// afterwards, by explorer or as children of this process, see the change. It reports
// whether anything had changed.
func RefreshEnv() bool {
	envState.Lock()
	defer envState.Unlock()
	if envState.seen.IsZero() {
		envState.seen = processStart()
	}
	written := registryEnvWritten()
	if !written.After(envState.seen) {
		return false
	}
	fresh, err := registryEnv()
	if err != nil {
		return false
	}
	applyEnv(envState.last, fresh)
	envState.last = fresh
	envState.seen = written
	notifyExplorer()
	return true
}

// applyEnv sets this process's variables to fresh, and drops those that were in prev but
// are gone from fresh. Variables of this process the registry never had are kept.
func applyEnv(prev, fresh map[string]string) {
	for k, v := range fresh {
		if cur, ok := os.LookupEnv(k); !ok || cur != v {
			_ = os.Setenv(k, v)
		}
	}
	for k := range prev {
		if _, ok := fresh[k]; !ok {
			_ = os.Unsetenv(k)
		}
	}
}

// registryEnv is the environment a fresh logon of this user gets (system, user and volatile
// variables, expanded), as explorer rebuilds it.
func registryEnv() (map[string]string, error) {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE|windows.TOKEN_IMPERSONATE, &tok); err != nil {
		return nil, err
	}
	defer tok.Close()
	list, err := tok.Environ(false)
	if err != nil {
		return nil, err
	}
	env := make(map[string]string, len(list))
	for _, kv := range list {
		// "=C:=C:\dir" entries are per-process drive directories, not variables.
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			env[k] = v
		}
	}
	return env, nil
}

// registryEnvWritten is when the environment keys were last written.
func registryEnvWritten() time.Time {
	var latest time.Time
	for _, ek := range envKeys {
		k, err := registry.OpenKey(ek.root, ek.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		if st, err := k.Stat(); err == nil && st.ModTime().After(latest) {
			latest = st.ModTime()
		}
		k.Close()
	}
	return latest
}

func processStart() time.Time {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user); err != nil {
		return time.Now()
	}
	return time.Unix(0, created.Nanoseconds())
}

var (
	procFindWindowW         = winapi.User32.NewProc("FindWindowW")
	procSendMessageTimeoutW = winapi.User32.NewProc("SendMessageTimeoutW")
)

// notifyExplorer tells explorer the environment changed, as the System Properties dialog
// does, so it rebuilds the environment it starts programs with. Only the shell's windows are
// told: the change may be one nobody announced, and other programs are not ours to disturb.
// The caller holds envState's lock.
func notifyExplorer() {
	shell := shellPID()
	if shell == 0 {
		return
	}
	notifyShell = shell
	_ = windows.EnumWindows(notifyEnumProc, nil)
}

// notifyShell is the shell process notifyEnumProc tells; envState's lock guards it.
var notifyShell uint32

var envArea, _ = windows.UTF16PtrFromString("Environment")

// notifyEnumProc is made once: Go never frees a callback, and a new closure each time
// would use up the process's fixed supply of them.
var notifyEnumProc = windows.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
	const (
		wmSettingChange = 0x001A
		smtoAbortIfHung = 0x0002
	)
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err == nil && pid == notifyShell {
		var res uintptr
		_, _, _ = procSendMessageTimeoutW.Call(uintptr(hwnd), wmSettingChange, 0, uintptr(unsafe.Pointer(envArea)),
			smtoAbortIfHung, 1000, uintptr(unsafe.Pointer(&res)))
	}
	return 1
})

// shellPID is the process of the taskbar, explorer when it is the shell, or 0.
func shellPID() uint32 {
	cls, _ := windows.UTF16PtrFromString("Shell_TrayWnd")
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	if hwnd == 0 {
		return 0
	}
	var pid uint32
	_, _ = windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
	return pid
}
