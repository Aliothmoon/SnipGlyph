//go:build windows

package script

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"syscall"
	"unsafe"

	"SnipGlyph/internal/winapi"
	"golang.org/x/sys/windows"
)

// Named Pipe single-instance CLI IPC so `--pin-file`, `-r "<js>"`, and `-f "<path>"`
// forward requests cleanly to an already-running SnipGlyph instance!

const PipeName = `\\.\pipe\SnipGlyph_ScriptIPC_v1`

// IPCRequest is sent from a CLI invocation (`--pin-file`, `-r`, or `-f`) to the primary SnipGlyph instance.
type IPCRequest struct {
	PinFiles       []string `json:"pin_files,omitempty"`
	ViewFiles      []string `json:"view_files,omitempty"`
	ViewOpen       bool     `json:"view_open,omitempty"`
	ViewFullscreen bool     `json:"view_fullscreen,omitempty"`
	ViewNewWindow  bool     `json:"view_new_window,omitempty"`
	ViewSlideshow  bool     `json:"view_slideshow,omitempty"`
	InlineCode     string          `json:"inline_code,omitempty"`
	FilePath       string          `json:"file_path,omitempty"`
	MCPTool        string          `json:"mcp_tool,omitempty"`
	MCPArgs        json.RawMessage `json:"mcp_args,omitempty"`
}

// IPCResponse is returned synchronously after the primary instance processes the request.
type IPCResponse struct {
	OK     bool   `json:"ok"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

var (
	procCreateNamedPip = winapi.Kernel32.NewProc("CreateNamedPipeW")
	procConnectNamedP  = winapi.Kernel32.NewProc("ConnectNamedPipe")
	procDisconnectNP   = winapi.Kernel32.NewProc("DisconnectNamedPipe")
	procWaitNamedPipe         = winapi.Kernel32.NewProc("WaitNamedPipeW")
	procSetNamedPipeHandleSt = winapi.Kernel32.NewProc("SetNamedPipeHandleState")
)

const (
	pipeAccessDuplex          = 0x00000003
	fileFlagFirstPipeInstance = 0x00080000
	fileFlagOverlapped        = 0x40000000

	pipeTypeMessage         = 0x00000004
	pipeReadModeMessage     = 0x00000002
	pipeWait                = 0x00000000
	pipeRejectRemoteClients = 0x00000008

	ipcIOMaxBytes     = 64 * 1024
	ipcMaxPayloadSize = 8 * 1024 * 1024 // 8 MiB ceiling for base64 screenshot MCP replies
	ipcIOTimeout      = 15000           // ms (allows OneOCR/capture calls over named pipe)
)

// buildCurrentUserPipeSecurityAttributes constructs a protected DACL granting GENERIC_ALL
// exclusively to the current process's user SID so other local accounts cannot access the IPC pipe.
func buildCurrentUserPipeSecurityAttributes() (*windows.SecurityAttributes, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("get process token user: %w", err)
	}
	sid := tu.User.Sid.String()
	sddl := fmt.Sprintf("O:%sG:%sD:P(A;;GA;;;%s)", sid, sid, sid)
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("build pipe security descriptor: %w", err)
	}
	return &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}, nil
}

// SendIPCRequest forwards a CLI request to a running SnipGlyph instance over PipeName.
// Returns an error if no primary instance is listening.
func SendIPCRequest(req IPCRequest) (IPCResponse, error) {
	return SendIPCRequestNamed(PipeName, req)
}

// SendIPCRequestNamed forwards a CLI request over the specified named pipe path.
func SendIPCRequestNamed(pipeName string, req IPCRequest) (IPCResponse, error) {
	pName, err := syscall.UTF16PtrFromString(pipeName)
	if err != nil {
		return IPCResponse{}, err
	}
	_, _, _ = procWaitNamedPipe.Call(uintptr(unsafe.Pointer(pName)), 500)
	h, err := windows.CreateFile(pName, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return IPCResponse{}, err
	}
	defer windows.CloseHandle(h)

	const pipeReadModeMessage = 0x00000002 // PIPE_READMODE_MESSAGE
	readMode := uint32(pipeReadModeMessage)
	_, _, _ = procSetNamedPipeHandleSt.Call(uintptr(h), uintptr(unsafe.Pointer(&readMode)), 0, 0)

	raw, err := json.Marshal(req)
	if err != nil {
		return IPCResponse{}, err
	}
	raw = append(raw, '\n')
	for off := 0; off < len(raw); {
		var written uint32
		if err := windows.WriteFile(h, raw[off:], &written, nil); err != nil {
			return IPCResponse{}, err
		}
		if written == 0 {
			return IPCResponse{}, errors.New("ipc short write")
		}
		off += int(written)
	}

	var full []byte
	chunk := make([]byte, ipcIOMaxBytes)
	for len(full) < ipcMaxPayloadSize {
		var n uint32
		rErr := windows.ReadFile(h, chunk, &n, nil)
		if n > 0 {
			full = append(full, chunk[:n]...)
		}
		if rErr == nil {
			break
		}
		if errors.Is(rErr, windows.ERROR_MORE_DATA) {
			continue
		}
		if len(full) == 0 {
			return IPCResponse{}, rErr
		}
		break
	}
	var resp IPCResponse
	if err := json.Unmarshal(full, &resp); err != nil {
		return IPCResponse{}, err
	}
	return resp, nil
}

// StartIPCServer listens on PipeName in a background goroutine and dispatches each request to `handler`.
func StartIPCServer(handler func(IPCRequest) IPCResponse) (stop func()) {
	stopFn, err := StartIPCServerNamed(PipeName, handler)
	if err != nil {
		slog.Error("start hardened IPC pipe server failed", "pipe", PipeName, "err", err)
		return func() {}
	}
	return stopFn
}

// StartIPCServerNamed creates a hardened single-instance named pipe (current-user-only DACL,
// PIPE_REJECT_REMOTE_CLIENTS, FILE_FLAG_FIRST_PIPE_INSTANCE, maxInstances=1) and serves requests
// until the returned stop function is called.
func StartIPCServerNamed(pipeName string, handler func(IPCRequest) IPCResponse) (stop func(), err error) {
	pName, err := syscall.UTF16PtrFromString(pipeName)
	if err != nil {
		return nil, err
	}
	sa, err := buildCurrentUserPipeSecurityAttributes()
	if err != nil {
		return nil, err
	}

	hRaw, _, callErr := procCreateNamedPip.Call(
		uintptr(unsafe.Pointer(pName)),
		pipeAccessDuplex|fileFlagFirstPipeInstance|fileFlagOverlapped,
		pipeTypeMessage|pipeReadModeMessage|pipeWait|pipeRejectRemoteClients,
		1, // maxInstances = 1 prevents second-instance pipe squatting
		ipcIOMaxBytes,
		ipcIOMaxBytes,
		0,
		uintptr(unsafe.Pointer(sa)),
	)
	h := windows.Handle(hRaw)
	if h == windows.InvalidHandle || h == 0 {
		if callErr != nil {
			return nil, fmt.Errorf("CreateNamedPipeW(%s): %w", pipeName, callErr)
		}
		return nil, fmt.Errorf("CreateNamedPipeW(%s) failed", pipeName)
	}

	stopEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	ioEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(stopEv)
		_ = windows.CloseHandle(h)
		return nil, err
	}

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		defer windows.CloseHandle(ioEv)
		defer windows.CloseHandle(stopEv)
		defer windows.CloseHandle(h)

		buf := make([]byte, ipcIOMaxBytes)
		for {
			if err := windows.ResetEvent(ioEv); err != nil {
				return
			}
			var connOv windows.Overlapped
			connOv.HEvent = ioEv
			r, _, connErr := procConnectNamedP.Call(uintptr(h), uintptr(unsafe.Pointer(&connOv)))
			if r == 0 {
				if errors.Is(connErr, windows.ERROR_IO_PENDING) {
					waitRes, wErr := windows.WaitForMultipleObjects([]windows.Handle{ioEv, stopEv}, false, windows.INFINITE)
					if wErr != nil || waitRes != windows.WAIT_OBJECT_0 {
						_ = windows.CancelIoEx(h, &connOv)
						return
					}
					var dummy uint32
					if err := windows.GetOverlappedResult(h, &connOv, &dummy, false); err != nil {
						continue
					}
				} else if !errors.Is(connErr, windows.ERROR_PIPE_CONNECTED) {
					return
				}
			}

			payload, rErr := readPipeMessageOverlapped(h, buf, ioEv, stopEv)
			if rErr == nil && len(payload) > 0 {
				var req IPCRequest
				resp := IPCResponse{OK: false, Error: "invalid request"}
				if uErr := json.Unmarshal(payload, &req); uErr == nil && handler != nil {
					resp = handler(req)
				}
				if out, mErr := json.Marshal(resp); mErr == nil {
					_ = writePipeOverlapped(h, out, ioEv, stopEv)
					_ = windows.FlushFileBuffers(h)
				}
			}
			_, _, _ = procDisconnectNP.Call(uintptr(h))
		}
	}()

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			_ = windows.SetEvent(stopEv)
			<-doneCh
		})
	}, nil
}

func readPipeMessageOverlapped(h windows.Handle, buf []byte, ioEv, stopEv windows.Handle) ([]byte, error) {
	var full []byte
	for len(full) < ipcMaxPayloadSize {
		n, err := readPipeOverlapped(h, buf, ioEv, stopEv)
		if n > 0 {
			full = append(full, buf[:n]...)
		}
		if err == nil {
			return full, nil
		}
		if errors.Is(err, windows.ERROR_MORE_DATA) {
			continue
		}
		if len(full) > 0 {
			return full, nil
		}
		return nil, err
	}
	return full, nil
}

func readPipeOverlapped(h windows.Handle, buf []byte, ioEv, stopEv windows.Handle) (uint32, error) {
	if err := windows.ResetEvent(ioEv); err != nil {
		return 0, err
	}
	var ov windows.Overlapped
	ov.HEvent = ioEv
	var n uint32
	err := windows.ReadFile(h, buf, &n, &ov)
	if err == nil {
		if n == 0 {
			_ = windows.GetOverlappedResult(h, &ov, &n, false)
		}
		return n, nil
	}
	if errors.Is(err, windows.ERROR_MORE_DATA) {
		if n == 0 {
			_ = windows.GetOverlappedResult(h, &ov, &n, false)
		}
		return n, err
	}
	if !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	waitRes, wErr := windows.WaitForMultipleObjects([]windows.Handle{ioEv, stopEv}, false, ipcIOTimeout)
	if wErr != nil || waitRes != windows.WAIT_OBJECT_0 {
		_ = windows.CancelIoEx(h, &ov)
		return 0, errors.New("ipc read cancelled or timed out")
	}
	if err := windows.GetOverlappedResult(h, &ov, &n, false); err != nil {
		if errors.Is(err, windows.ERROR_MORE_DATA) {
			return n, err
		}
		return 0, err
	}
	return n, nil
}

func writePipeOverlapped(h windows.Handle, data []byte, ioEv, stopEv windows.Handle) error {
	for off := 0; off < len(data); {
		if err := windows.ResetEvent(ioEv); err != nil {
			return err
		}
		var ov windows.Overlapped
		ov.HEvent = ioEv
		var n uint32
		err := windows.WriteFile(h, data[off:], &n, &ov)
		if err == nil {
			if n == 0 {
				_ = windows.GetOverlappedResult(h, &ov, &n, false)
			}
			if n == 0 {
				return errors.New("ipc zero write")
			}
			off += int(n)
			continue
		}
		if !errors.Is(err, windows.ERROR_IO_PENDING) {
			return err
		}
		waitRes, wErr := windows.WaitForMultipleObjects([]windows.Handle{ioEv, stopEv}, false, ipcIOTimeout)
		if wErr != nil || waitRes != windows.WAIT_OBJECT_0 {
			_ = windows.CancelIoEx(h, &ov)
			return errors.New("ipc write cancelled or timed out")
		}
		if err := windows.GetOverlappedResult(h, &ov, &n, false); err != nil {
			return err
		}
		if n == 0 {
			return errors.New("ipc zero overlapped write")
		}
		off += int(n)
	}
	return nil
}
