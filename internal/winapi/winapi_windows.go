//go:build windows

// Package winapi centralizes shared Windows system DLL and procedure handles
// loaded strictly from System32 via windows.NewLazySystemDLL so packages do not
// duplicate lazy DLL/proc declarations.
package winapi

import "golang.org/x/sys/windows"

// Shared Windows system DLLs (loaded strictly from System32).
var (
	User32   = windows.NewLazySystemDLL("user32.dll")
	Kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	Gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	Shell32  = windows.NewLazySystemDLL("shell32.dll")
	Ole32    = windows.NewLazySystemDLL("ole32.dll")
	Dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	Shcore   = windows.NewLazySystemDLL("shcore.dll")
	Shlwapi  = windows.NewLazySystemDLL("shlwapi.dll")
)

// Shared user32.dll procedures.
var (
	AllowSetForegroundWindow     = User32.NewProc("AllowSetForegroundWindow")
	AttachThreadInput            = User32.NewProc("AttachThreadInput")
	BeginPaint                   = User32.NewProc("BeginPaint")
	CallNextHookEx               = User32.NewProc("CallNextHookEx")
	CreateWindowExW              = User32.NewProc("CreateWindowExW")
	DefWindowProcW               = User32.NewProc("DefWindowProcW")
	DestroyWindow                = User32.NewProc("DestroyWindow")
	DispatchMessageW             = User32.NewProc("DispatchMessageW")
	EndPaint                     = User32.NewProc("EndPaint")
	GetAncestor                  = User32.NewProc("GetAncestor")
	GetAsyncKeyState             = User32.NewProc("GetAsyncKeyState")
	GetClassNameW                = User32.NewProc("GetClassNameW")
	GetClientRect                = User32.NewProc("GetClientRect")
	GetCursorInfo                = User32.NewProc("GetCursorInfo")
	GetCursorPos                 = User32.NewProc("GetCursorPos")
	GetDoubleClickTime           = User32.NewProc("GetDoubleClickTime")
	GetDpiForWindow              = User32.NewProc("GetDpiForWindow")
	GetForegroundWindow          = User32.NewProc("GetForegroundWindow")
	GetGUIThreadInfo             = User32.NewProc("GetGUIThreadInfo")
	GetIconInfo                  = User32.NewProc("GetIconInfo")
	GetKeyState                  = User32.NewProc("GetKeyState")
	GetMessageW                  = User32.NewProc("GetMessageW")
	GetMonitorInfoW              = User32.NewProc("GetMonitorInfoW")
	GetWindowLongPtrW            = User32.NewProc("GetWindowLongPtrW")
	GetWindowRect                = User32.NewProc("GetWindowRect")
	GetWindowTextW               = User32.NewProc("GetWindowTextW")
	GetWindowThreadProcessId     = User32.NewProc("GetWindowThreadProcessId")
	IsIconic                     = User32.NewProc("IsIconic")
	IsWindow                     = User32.NewProc("IsWindow")
	IsWindowVisible              = User32.NewProc("IsWindowVisible")
	IsZoomed                     = User32.NewProc("IsZoomed")
	LoadCursorW                  = User32.NewProc("LoadCursorW")
	MonitorFromPoint             = User32.NewProc("MonitorFromPoint")
	MonitorFromRect              = User32.NewProc("MonitorFromRect")
	PeekMessageW                 = User32.NewProc("PeekMessageW")
	PostMessageW                 = User32.NewProc("PostMessageW")
	PostQuitMessage              = User32.NewProc("PostQuitMessage")
	PostThreadMessageW           = User32.NewProc("PostThreadMessageW")
	PrintWindow                  = User32.NewProc("PrintWindow")
	RegisterClassExW             = User32.NewProc("RegisterClassExW")
	ReleaseCapture               = User32.NewProc("ReleaseCapture")
	ScreenToClient               = User32.NewProc("ScreenToClient")
	ClientToScreen               = User32.NewProc("ClientToScreen")
	SendInput                    = User32.NewProc("SendInput")
	SendMessageTimeoutW          = User32.NewProc("SendMessageTimeoutW")
	SetCursor                    = User32.NewProc("SetCursor")
	SetCursorPos                 = User32.NewProc("SetCursorPos")
	SetForegroundWindow          = User32.NewProc("SetForegroundWindow")
	SetLayeredWindowAttributes   = User32.NewProc("SetLayeredWindowAttributes")
	SetThreadDpiAwarenessContext = User32.NewProc("SetThreadDpiAwarenessContext")
	SetWindowDisplayAffinity     = User32.NewProc("SetWindowDisplayAffinity")
	SetWindowLongPtrW            = User32.NewProc("SetWindowLongPtrW")
	SetWindowPos                 = User32.NewProc("SetWindowPos")
	SetWindowTextW               = User32.NewProc("SetWindowTextW")
	SetWindowsHookExW            = User32.NewProc("SetWindowsHookExW")
	SystemParametersInfoW        = User32.NewProc("SystemParametersInfoW")
	ShowWindow                   = User32.NewProc("ShowWindow")
	TranslateMessage             = User32.NewProc("TranslateMessage")
	UnhookWindowsHookEx          = User32.NewProc("UnhookWindowsHookEx")
	WindowFromPoint              = User32.NewProc("WindowFromPoint")
)

// Shared kernel32.dll procedures.
var (
	GetCurrentThreadId   = Kernel32.NewProc("GetCurrentThreadId")
	GetModuleHandleW     = Kernel32.NewProc("GetModuleHandleW")
	GetTickCount64       = Kernel32.NewProc("GetTickCount64")
	GlobalMemoryStatusEx = Kernel32.NewProc("GlobalMemoryStatusEx")
)

// Shared gdi32.dll procedures.
var (
	DeleteObject = Gdi32.NewProc("DeleteObject")
)

// Shared shell32.dll procedures.
var (
	IsUserAnAdmin                = Shell32.NewProc("IsUserAnAdmin")
	SHQueryUserNotificationState = Shell32.NewProc("SHQueryUserNotificationState")
	SHChangeNotify               = Shell32.NewProc("SHChangeNotify")
	SHCreateItemFromParsingName  = Shell32.NewProc("SHCreateItemFromParsingName")
	ShellExecuteExW              = Shell32.NewProc("ShellExecuteExW")
	ShellExecuteW                = Shell32.NewProc("ShellExecuteW")
	Shell_NotifyIconW            = Shell32.NewProc("Shell_NotifyIconW")
)

// Shared shlwapi.dll procedures.
var (
	StrCmpLogicalW = Shlwapi.NewProc("StrCmpLogicalW")
)

// Shared ole32.dll procedures.
var (
	CoCreateInstance = Ole32.NewProc("CoCreateInstance")
	CoInitializeEx   = Ole32.NewProc("CoInitializeEx")
	CoUninitialize   = Ole32.NewProc("CoUninitialize")
	OleInitialize    = Ole32.NewProc("OleInitialize")
	OleUninitialize  = Ole32.NewProc("OleUninitialize")
	OleGetClipboard  = Ole32.NewProc("OleGetClipboard")
	ReleaseStgMedium = Ole32.NewProc("ReleaseStgMedium")
)

// Shared shcore.dll procedures.
var (
	GetDpiForMonitor = Shcore.NewProc("GetDpiForMonitor")
)

// Shared dwmapi.dll procedures.
var (
	DwmFlush                     = Dwmapi.NewProc("DwmFlush")
	DwmQueryThumbnailSourceSize  = Dwmapi.NewProc("DwmQueryThumbnailSourceSize")
	DwmRegisterThumbnail         = Dwmapi.NewProc("DwmRegisterThumbnail")
	DwmSetWindowAttribute        = Dwmapi.NewProc("DwmSetWindowAttribute")
	DwmUnregisterThumbnail       = Dwmapi.NewProc("DwmUnregisterThumbnail")
	DwmUpdateThumbnailProperties = Dwmapi.NewProc("DwmUpdateThumbnailProperties")
)
