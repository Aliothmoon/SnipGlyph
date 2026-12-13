//go:build windows

// Package shellexec opens programs, documents, folders and URLs the way the desktop does:
// explorer.exe starts them, so they are not in SnipGlyph's process tree (ending SnipGlyph
// with its tree leaves them running) and they get explorer's environment. When the
// environment in the registry has changed since SnipGlyph last looked, explorer and this
// process reload it first, so a variable changed while SnipGlyph runs is seen at once.
package shellexec

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

// SW_* show commands for StartVerb and Run.
const (
	ShowHidden = 0
	ShowNormal = 1
)

// Start opens file, with args from dir when given, without waiting.
func Start(file, args, dir string) { StartVerb("", file, args, dir, ShowNormal) }

// StartVerb runs verb ("" for the default, "open", "runas", ...) on file without waiting.
func StartVerb(verb, file, args, dir string, show int32) {
	Go(func() {
		if err := run(verb, file, args, dir, show); err != nil {
			slog.Warn("shellexec: open failed", "file", file, "verb", verb, "err", err)
		}
	})
}

// Run runs verb on file and waits until it has been handed over.
func Run(verb, file, args, dir string, show int32) error {
	errc := make(chan error, 1)
	Go(func() { errc <- run(verb, file, args, dir, show) })
	return <-errc
}

// Go runs fn on a goroutine of its own on a COM single-threaded apartment thread, so slow
// launches, network paths and UAC prompts never stall the caller.
func Go(fn func()) {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		const coinitSTA = 0x2 | 0x4 // COINIT_APARTMENTTHREADED | COINIT_DISABLE_OLE1DDE
		hr, _, _ := winapi.CoInitializeEx.Call(0, coinitSTA)
		if int32(hr) >= 0 {
			defer winapi.CoUninitialize.Call()
		}
		fn()
	}()
}

func run(verb, file, args, dir string, show int32) error {
	if strings.TrimSpace(file) == "" {
		return errors.New("shellexec: nothing to open")
	}
	RefreshEnv()
	// Whatever comes up may take the foreground: it is started by explorer, not by us.
	_, _, _ = winapi.AllowSetForegroundWindow.Call(asfwAny)
	err := viaExplorer(verb, file, args, dir, show)
	if err == nil {
		return nil
	}
	var tried *explorerTriedError
	if errors.As(err, &tried) {
		// Explorer ran it and failed (UAC declined, no such file, no association) and has
		// shown its own prompt or message: opening it again here would show them twice.
		return err
	}
	slog.Debug("shellexec: explorer did not take it, opening directly", "file", file, "err", err)
	return direct(verb, file, args, dir, show)
}

// explorerTriedError is a failure of explorer's own ShellExecute: the launch was attempted
// there, so it is not repeated from this process.
type explorerTriedError struct{ err error }

func (e *explorerTriedError) Error() string { return e.err.Error() }
func (e *explorerTriedError) Unwrap() error { return e.err }

// notDelivered reports whether hr says a call never reached explorer (it went away or
// restarted), so it did not run there and may be made from this process instead.
func notDelivered(hr com.HRESULT) bool {
	switch uint32(hr) {
	case 0x80010108, // RPC_E_DISCONNECTED
		0x80010012, // RPC_E_SERVER_DIED_DNE
		0x800706BA, // RPC_S_SERVER_UNAVAILABLE
		0x800706BF, // RPC_S_CALL_FAILED_DNE
		0x800401FD: // CO_E_OBJNOTCONNECTED
		return true
	}
	return false
}

const asfwAny = ^uintptr(0) // ASFW_ANY

var (
	oleaut32           = windows.NewLazySystemDLL("oleaut32.dll")
	procSysAllocString = oleaut32.NewProc("SysAllocString")
	procSysFreeString  = oleaut32.NewProc("SysFreeString")
)

// COM identities, from ExDisp.h, servprov.h, ShlGuid.h, ShObjIdl_core.h and ShlDisp.h.
var (
	clsidShellWindows       = windows.GUID{Data1: 0x9BA05972, Data2: 0xF6A8, Data3: 0x11CF, Data4: [8]byte{0xA4, 0x42, 0x00, 0xA0, 0xC9, 0x0A, 0x8F, 0x39}}
	iidIShellWindows        = windows.GUID{Data1: 0x85CB6900, Data2: 0x4D95, Data3: 0x11CF, Data4: [8]byte{0x96, 0x0C, 0x00, 0x80, 0xC7, 0xF4, 0xEE, 0x85}}
	iidIServiceProvider     = windows.GUID{Data1: 0x6D5140C1, Data2: 0x7436, Data3: 0x11CE, Data4: [8]byte{0x80, 0x34, 0x00, 0xAA, 0x00, 0x60, 0x09, 0xFA}}
	sidSTopLevelBrowser     = windows.GUID{Data1: 0x4C96BE40, Data2: 0x915C, Data3: 0x11CF, Data4: [8]byte{0x99, 0xD3, 0x00, 0xAA, 0x00, 0x4A, 0xE8, 0x37}}
	iidIShellBrowser        = windows.GUID{Data1: 0x000214E2, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDispatch            = windows.GUID{Data1: 0x00020400, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellFolderViewDual = windows.GUID{Data1: 0xE7A1AF80, Data2: 0x4D96, Data3: 0x11CF, Data4: [8]byte{0x96, 0x0C, 0x00, 0x80, 0xC7, 0xF4, 0xEE, 0x85}}
	iidIShellDispatch2      = windows.GUID{Data1: 0xA4C6892C, Data2: 0x3BA9, Data3: 0x11D2, Data4: [8]byte{0x9D, 0xEA, 0x00, 0xC0, 0x4F, 0xB1, 0x61, 0x62}}
)

// Vtable slots, checked against the Windows SDK 10.0.26100 headers.
const (
	slotShellWindowsFindWindowSW         = 15 // IShellWindows (IDispatch 0-6)
	slotServiceProviderQueryService      = 3
	slotShellBrowserQueryActiveShellView = 15 // IShellBrowser (IOleWindow 0-4)
	slotShellViewGetItemObject           = 15 // IShellView (IOleWindow 0-4)
	slotFolderViewDualGetApplication     = 7  // IShellFolderViewDual (IDispatch 0-6)
	slotShellDispatch2ShellExecute       = 31 // IShellDispatch2 (IShellDispatch 0-29)
)

const (
	clsctxLocalServer = 0x4
	csidlDesktop      = 0
	swcDesktop        = 0x8 // SWC_DESKTOP
	swfoNeedDispatch  = 0x1 // SWFO_NEEDDISPATCH
	svgioBackground   = 0   // SVGIO_BACKGROUND

	vtEmpty = 0
	vtI4    = 3
	vtBSTR  = 8
)

// variant is a Win64 VARIANT (24 bytes). Passed by value it goes by pointer to a copy.
type variant struct {
	vt  uint16
	_   [3]uint16
	val uintptr
	_   uintptr
}

func bstr(s string) uintptr {
	p, _ := com.UTF16Ptr(s)
	b, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(p)))
	return b
}

// bstrVariant is s as a VT_BSTR, or VT_EMPTY for "".
func bstrVariant(s string) variant {
	if s == "" {
		return variant{vt: vtEmpty}
	}
	return variant{vt: vtBSTR, val: bstr(s)}
}

func (v *variant) clear() {
	if v.vt == vtBSTR && v.val != 0 {
		_, _, _ = procSysFreeString.Call(v.val)
	}
	*v = variant{}
}

func release(p *unsafe.Pointer) {
	if *p != nil {
		com.Call(*p, 2)
		*p = nil
	}
}

// viaExplorer has the desktop's shell, in explorer.exe, run ShellExecute (Raymond Chen's
// "launch from the desktop" recipe): the desktop view's background dispatch is a Shell
// object living in explorer.
func viaExplorer(verb, file, args, dir string, show int32) error {
	var windowsObj, disp, sp, browser, view, bg, fv, app, shell unsafe.Pointer
	defer func() {
		for _, p := range []*unsafe.Pointer{&shell, &app, &fv, &bg, &view, &browser, &sp, &disp, &windowsObj} {
			release(p)
		}
	}()
	step := func(op string, hr uintptr) error {
		if r := com.HRESULT(hr); r != com.S_OK {
			return fmt.Errorf("%s: %s", op, r.Error())
		}
		return nil
	}
	r, _, _ := winapi.CoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidShellWindows)), 0, clsctxLocalServer,
		uintptr(unsafe.Pointer(&iidIShellWindows)), uintptr(unsafe.Pointer(&windowsObj)))
	if err := step("CoCreateInstance(ShellWindows)", r); err != nil {
		return err
	}
	loc, root := variant{vt: vtI4, val: csidlDesktop}, variant{vt: vtEmpty}
	var hwnd int32
	// S_FALSE: no desktop window (explorer is not the shell).
	if err := step("FindWindowSW", com.Call(windowsObj, slotShellWindowsFindWindowSW,
		uintptr(unsafe.Pointer(&loc)), uintptr(unsafe.Pointer(&root)), swcDesktop,
		uintptr(unsafe.Pointer(&hwnd)), swfoNeedDispatch, uintptr(unsafe.Pointer(&disp)))); err != nil {
		return err
	}
	if disp == nil {
		return errors.New("FindWindowSW: no desktop")
	}
	if err := step("QueryInterface(IServiceProvider)", com.Call(disp, 0, uintptr(unsafe.Pointer(&iidIServiceProvider)), uintptr(unsafe.Pointer(&sp)))); err != nil {
		return err
	}
	if err := step("QueryService(STopLevelBrowser)", com.Call(sp, slotServiceProviderQueryService,
		uintptr(unsafe.Pointer(&sidSTopLevelBrowser)), uintptr(unsafe.Pointer(&iidIShellBrowser)), uintptr(unsafe.Pointer(&browser)))); err != nil {
		return err
	}
	if err := step("QueryActiveShellView", com.Call(browser, slotShellBrowserQueryActiveShellView, uintptr(unsafe.Pointer(&view)))); err != nil {
		return err
	}
	if err := step("GetItemObject", com.Call(view, slotShellViewGetItemObject, svgioBackground,
		uintptr(unsafe.Pointer(&iidIDispatch)), uintptr(unsafe.Pointer(&bg)))); err != nil {
		return err
	}
	if err := step("QueryInterface(IShellFolderViewDual)", com.Call(bg, 0, uintptr(unsafe.Pointer(&iidIShellFolderViewDual)), uintptr(unsafe.Pointer(&fv)))); err != nil {
		return err
	}
	if err := step("get_Application", com.Call(fv, slotFolderViewDualGetApplication, uintptr(unsafe.Pointer(&app)))); err != nil {
		return err
	}
	if err := step("QueryInterface(IShellDispatch2)", com.Call(app, 0, uintptr(unsafe.Pointer(&iidIShellDispatch2)), uintptr(unsafe.Pointer(&shell)))); err != nil {
		return err
	}

	f := bstr(file)
	defer procSysFreeString.Call(f)
	vArgs, vDir, vOp := bstrVariant(args), bstrVariant(dir), bstrVariant(verb)
	defer vArgs.clear()
	defer vDir.clear()
	defer vOp.clear()
	vShow := variant{vt: vtI4, val: uintptr(show)}
	hr := com.HRESULT(com.Call(shell, slotShellDispatch2ShellExecute, f,
		uintptr(unsafe.Pointer(&vArgs)), uintptr(unsafe.Pointer(&vDir)), uintptr(unsafe.Pointer(&vOp)), uintptr(unsafe.Pointer(&vShow))))
	err := step("IShellDispatch2.ShellExecute", uintptr(hr))
	if err == nil || notDelivered(hr) {
		return err
	}
	return &explorerTriedError{err}
}

// direct opens file from this process, for when explorer is not running or not the shell.
func direct(verb, file, args, dir string, show int32) error {
	ptr := func(s string) *uint16 {
		if s == "" {
			return nil
		}
		p, _ := com.UTF16Ptr(s)
		return p
	}
	v, f, a, d := ptr(verb), ptr(file), ptr(args), ptr(dir)
	r, _, _ := winapi.ShellExecuteW.Call(0, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(f)),
		uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(d)), uintptr(show))
	runtime.KeepAlive(v)
	runtime.KeepAlive(f)
	runtime.KeepAlive(a)
	runtime.KeepAlive(d)
	if r <= 32 {
		return fmt.Errorf("ShellExecuteW(%s): %d", file, r)
	}
	return nil
}
