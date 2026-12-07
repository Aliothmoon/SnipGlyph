//go:build windows

package script

import (
	"encoding/json"
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Named Pipe single-instance CLI IPC so `snipglyph.exe -r "<js>"` and `snipglyph.exe -f "<path>"`
// forward scripts cleanly to an already-running SnipGlyph instance!

const PipeName = `\\.\pipe\SnipGlyph_ScriptIPC_v1`

// IPCRequest is sent from a CLI invocation (`-r` or `-f`) to the primary SnipGlyph instance.
type IPCRequest struct {
	InlineCode string `json:"inline_code,omitempty"`
	FilePath   string `json:"file_path,omitempty"`
}

// IPCResponse is returned synchronously after the primary instance executes the script.
type IPCResponse struct {
	OK     bool   `json:"ok"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

var (
	kernel32IPC        = syscall.NewLazyDLL("kernel32.dll")
	procCreateNamedPip = kernel32IPC.NewProc("CreateNamedPipeW")
	procConnectNamedP  = kernel32IPC.NewProc("ConnectNamedPipe")
	procDisconnectNP   = kernel32IPC.NewProc("DisconnectNamedPipe")
	procWaitNamedPipe  = kernel32IPC.NewProc("WaitNamedPipeW")
)

const (
	pipeAccessDuplex     = 0x00000003
	pipeTypeMessage      = 0x00000004
	pipeReadModeMessage  = 0x00000002
	pipeWait             = 0x00000000
	pipeUnlimitedInst    = 255
)

// SendIPCRequest forwards a CLI script request to a running SnipGlyph instance over PipeName.
// Returns an error if no primary instance is listening.
func SendIPCRequest(req IPCRequest) (IPCResponse, error) {
	pName, err := syscall.UTF16PtrFromString(PipeName)
	if err != nil {
		return IPCResponse{}, err
	}
	_, _, _ = procWaitNamedPipe.Call(uintptr(unsafe.Pointer(pName)), 500)
	h, err := windows.CreateFile(pName, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return IPCResponse{}, err
	}
	defer windows.CloseHandle(h)

	raw, err := json.Marshal(req)
	if err != nil {
		return IPCResponse{}, err
	}
	raw = append(raw, '\n')
	var written uint32
	if err := windows.WriteFile(h, raw, &written, nil); err != nil {
		return IPCResponse{}, err
	}

	buf := make([]byte, 64*1024)
	var n uint32
	if err := windows.ReadFile(h, buf, &n, nil); err != nil && n == 0 {
		return IPCResponse{}, err
	}
	var resp IPCResponse
	if err := json.Unmarshal(buf[:n], &resp); err != nil {
		return IPCResponse{}, err
	}
	return resp, nil
}

// StartIPCServer listens on PipeName in a background goroutine and dispatches each request to `handler`.
func StartIPCServer(handler func(IPCRequest) IPCResponse) (stop func()) {
	stopCh := make(chan struct{})
	go func() {
		pName, err := syscall.UTF16PtrFromString(PipeName)
		if err != nil {
			return
		}
		for {
			select {
			case <-stopCh:
				return
			default:
			}
			hRaw, _, _ := procCreateNamedPip.Call(
				uintptr(unsafe.Pointer(pName)),
				pipeAccessDuplex,
				pipeTypeMessage|pipeReadModeMessage|pipeWait,
				pipeUnlimitedInst,
				64*1024,
				64*1024,
				0,
				0,
			)
			h := windows.Handle(hRaw)
			if h == windows.InvalidHandle || h == 0 {
				return
			}
			r, _, callErr := procConnectNamedP.Call(uintptr(h), 0)
			if r == 0 && !errors.Is(callErr, windows.ERROR_PIPE_CONNECTED) {
				_ = windows.CloseHandle(h)
				continue
			}
			buf := make([]byte, 64*1024)
			var n uint32
			if err := windows.ReadFile(h, buf, &n, nil); err == nil && n > 0 {
				var req IPCRequest
				resp := IPCResponse{OK: false, Error: "invalid request"}
				if err := json.Unmarshal(buf[:n], &req); err == nil && handler != nil {
					resp = handler(req)
				}
				if out, err := json.Marshal(resp); err == nil {
					var w uint32
					_ = windows.WriteFile(h, out, &w, nil)
				}
			}
			_, _, _ = procDisconnectNP.Call(uintptr(h))
			_ = windows.CloseHandle(h)
		}
	}()
	return func() {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
	}
}
