//go:build windows

package filesearch

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/winapi"
)

// ErrServiceUnavailable indicates the SnipGlyphIndex Windows service is not running.
var ErrServiceUnavailable = errors.New("snipglyph-idx service unavailable")

var (
	modKernel32FS     = windows.NewLazySystemDLL("kernel32.dll")
	procWaitNamedPipe = modKernel32FS.NewProc("WaitNamedPipeW")
)

const (
	securitySQOSPresent = 0x00100000
	// Identification lets the service check what this user may list; it cannot act as us.
	securityIdentification = 0x00010000
	errorPipeBusy          = windows.Errno(231)
	maxIdlePipeConns       = 4
)

type pipeConn struct {
	mu     sync.Mutex
	h      windows.Handle
	closed bool
}

func (c *pipeConn) rawHandle() windows.Handle {
	c.mu.Lock()
	h := c.h
	c.mu.Unlock()
	return h
}

func (c *pipeConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	h := c.rawHandle()
	if h == 0 || h == windows.InvalidHandle {
		return 0, io.ErrClosedPipe
	}
	var n uint32
	if err := windows.ReadFile(h, p, &n, nil); err != nil {
		return int(n), err
	}
	if n == 0 {
		return 0, io.EOF
	}
	return int(n), nil
}

func (c *pipeConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	h := c.rawHandle()
	if h == 0 || h == windows.InvalidHandle {
		return 0, io.ErrClosedPipe
	}
	var n uint32
	if err := windows.WriteFile(h, p, &n, nil); err != nil {
		return int(n), err
	}
	return int(n), nil
}

func (c *pipeConn) CancelIO() {
	c.mu.Lock()
	h := c.h
	closed := c.closed
	c.mu.Unlock()
	if !closed && h != 0 && h != windows.InvalidHandle {
		_ = windows.CancelIoEx(h, nil)
	}
}

func (c *pipeConn) Close() error {
	c.mu.Lock()
	if c.closed || c.h == 0 || c.h == windows.InvalidHandle {
		c.closed = true
		c.h = windows.InvalidHandle
		c.mu.Unlock()
		return nil
	}
	h := c.h
	c.closed = true
	c.h = windows.InvalidHandle
	c.mu.Unlock()
	_ = windows.CancelIoEx(h, nil)
	return windows.CloseHandle(h)
}

func dialPipe() (*pipeConn, error) {
	p, err := windows.UTF16PtrFromString(PipeName)
	if err != nil {
		return nil, err
	}
	for attempt := range 3 {
		h, cerr := windows.CreateFile(
			p,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
			nil,
			windows.OPEN_EXISTING,
			securitySQOSPresent|securityIdentification,
			0,
		)
		runtime.KeepAlive(p)
		if cerr == nil {
			return &pipeConn{h: h}, nil
		}
		if cerr == errorPipeBusy && attempt < 2 {
			r1, _, _ := procWaitNamedPipe.Call(uintptr(unsafe.Pointer(p)), 300)
			runtime.KeepAlive(p)
			if r1 != 0 {
				continue
			}
		}
		break
	}
	return nil, ErrServiceUnavailable
}

// Client talks to the SnipGlyphIndex Rust service over \\.\pipe\SnipGlyphIdx_v1.
// Uses a small idle connection pool so Status/Ping and concurrent Searches never
// suffer head-of-line blocking behind a single mutex.
type Client struct {
	poolMu sync.Mutex
	idle   []*pipeConn
	closed bool
	reqID  atomic.Uint64
}

func NewClient() *Client {
	return &Client{}
}

func (c *Client) Close() {
	c.poolMu.Lock()
	c.closed = true
	conns := c.idle
	c.idle = nil
	c.poolMu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (c *Client) acquireConn() (*pipeConn, error) {
	c.poolMu.Lock()
	if c.closed {
		c.poolMu.Unlock()
		return nil, ErrServiceUnavailable
	}
	if n := len(c.idle); n > 0 {
		conn := c.idle[n-1]
		c.idle = c.idle[:n-1]
		c.poolMu.Unlock()
		return conn, nil
	}
	c.poolMu.Unlock()
	return dialPipe()
}

func (c *Client) releaseConn(conn *pipeConn) {
	if conn == nil {
		return
	}
	c.poolMu.Lock()
	if c.closed || len(c.idle) >= maxIdlePipeConns {
		c.poolMu.Unlock()
		_ = conn.Close()
		return
	}
	c.idle = append(c.idle, conn)
	c.poolMu.Unlock()
}

func (c *Client) sendCancelAsync(targetID uint64) {
	if cancelConn, err := dialPipe(); err == nil {
		var cpay [8]byte
		binary.LittleEndian.PutUint64(cpay[:], targetID)
		_ = WriteFrame(cancelConn, MsgSearchCancel, 0, targetID, cpay[:])
		_ = cancelConn.Close()
	}
}

func (c *Client) roundTrip(ctx context.Context, msgType uint16, payload []byte) (FrameHeader, []byte, error) {
	if err := ctx.Err(); err != nil {
		return FrameHeader{}, nil, err
	}
	id := c.reqID.Add(1)

	for attempt := range 2 {
		if err := ctx.Err(); err != nil {
			return FrameHeader{}, nil, err
		}
		conn, err := c.acquireConn()
		if err != nil {
			return FrameHeader{}, nil, err
		}
		if err := ctx.Err(); err != nil {
			c.releaseConn(conn)
			return FrameHeader{}, nil, err
		}

		// When ctx cancels mid-request: (1) signal the Rust global (pid, req_id) cancel
		// registry on a separate pipe, and (2) CancelIoEx on this pipe to unblock ReadFile immediately.
		stopCancel := context.AfterFunc(ctx, func() {
			if msgType == MsgSearchReq || msgType == MsgWatchReq {
				go c.sendCancelAsync(id)
			}
			conn.CancelIO()
		})

		werr := WriteFrame(conn, msgType, 0, id, payload)
		if werr != nil {
			stopCancel()
			_ = conn.Close()
			if ctx.Err() != nil {
				return FrameHeader{}, nil, ctx.Err()
			}
			if attempt == 0 {
				continue
			}
			return FrameHeader{}, nil, ErrServiceUnavailable
		}

		hdr, resp, rerr := ReadFrame(conn, MaxRespBytes)
		stopCancel()
		if rerr != nil {
			_ = conn.Close()
			if ctx.Err() != nil {
				return FrameHeader{}, nil, ctx.Err()
			}
			if attempt == 0 {
				continue
			}
			return FrameHeader{}, nil, ErrServiceUnavailable
		}
		if hdr.ReqID != id {
			_ = conn.Close()
			return FrameHeader{}, nil, fmt.Errorf("mismatched pipe req_id: got %d want %d", hdr.ReqID, id)
		}
		c.releaseConn(conn)
		if hdr.MsgType == MsgError {
			return hdr, nil, fmt.Errorf("snipglyph-idx error: %s", string(resp))
		}
		return hdr, resp, nil
	}
	return FrameHeader{}, nil, ErrServiceUnavailable
}

func (c *Client) Ping(ctx context.Context) error {
	hdr, _, err := c.roundTrip(ctx, MsgPing, nil)
	if err != nil {
		return err
	}
	if hdr.MsgType != MsgPong {
		return fmt.Errorf("unexpected ping reply 0x%x", hdr.MsgType)
	}
	return nil
}

func (c *Client) Status(ctx context.Context) (StatusResp, error) {
	hdr, payload, err := c.roundTrip(ctx, MsgStatusReq, nil)
	if err != nil {
		return StatusResp{}, err
	}
	if hdr.MsgType != MsgStatusResp {
		return StatusResp{}, fmt.Errorf("unexpected status reply 0x%x", hdr.MsgType)
	}
	return DecodeStatusResp(payload)
}

func (c *Client) Search(ctx context.Context, req SearchReq) (SearchResp, error) {
	hdr, payload, err := c.roundTrip(ctx, MsgSearchReq, req.Encode())
	if err != nil {
		return SearchResp{}, err
	}
	if hdr.MsgType != MsgSearchResp {
		return SearchResp{}, fmt.Errorf("unexpected search reply 0x%x", hdr.MsgType)
	}
	return DecodeSearchResp(payload)
}

// Watch waits on the service until an entry matching req.Search changes after req.Since,
// or req.TimeoutMs passes. It holds a pipe connection for that long.
func (c *Client) Watch(ctx context.Context, req WatchReq) (WatchResp, error) {
	hdr, payload, err := c.roundTrip(ctx, MsgWatchReq, req.Encode())
	if err != nil {
		return WatchResp{}, err
	}
	if hdr.MsgType != MsgWatchResp {
		return WatchResp{}, fmt.Errorf("unexpected watch reply 0x%x", hdr.MsgType)
	}
	return DecodeWatchResp(payload)
}

func (c *Client) Rescan(ctx context.Context) error {
	_, _, err := c.roundTrip(ctx, MsgRescanReq, nil)
	return err
}

// FindIndexServiceExe locates bin/snipglyph-idx.exe next to the running SnipGlyph executable.
func FindIndexServiceExe(mainExe string) string {
	dir := filepath.Dir(mainExe)
	cand := filepath.Join(dir, "snipglyph-idx.exe")
	if st, err := os.Stat(cand); err == nil && !st.IsDir() {
		return cand
	}
	return ""
}

// InstallServiceElevated invokes `snipglyph-idx.exe --install` via Windows UAC elevation.
func InstallServiceElevated(idxExe string) error {
	return runElevatedIdx(idxExe, "--install", nil)
}

// UninstallServiceElevated invokes `snipglyph-idx.exe --uninstall` via Windows UAC elevation.
func UninstallServiceElevated(idxExe string) error {
	return runElevatedIdx(idxExe, "--uninstall", nil)
}

func installServiceForMain(mainExe string) error {
	exe, cleanup, err := resolveIdxExe(mainExe, false)
	if err != nil {
		return err
	}
	return runElevatedIdx(exe, "--install", cleanup)
}

func uninstallServiceForMain(mainExe string) error {
	exe, cleanup, err := resolveIdxExe(mainExe, true)
	if err != nil {
		return err
	}
	return runElevatedIdx(exe, "--uninstall", cleanup)
}

// resolveIdxExe picks the snipglyph-idx.exe to elevate; cleanup is non-nil only for a
// staged embedded copy. The embedded payload wins because it always matches this build:
// a side-by-side copy may be a leftover from an older zip release, which exe-only in-app
// updates and newer (idx-less) zips never replace. allowInstalled additionally accepts the
// Program Files copy, which is good enough for --uninstall.
func resolveIdxExe(mainExe string, allowInstalled bool) (exe string, cleanup func(), err error) {
	var extractErr error
	if HasEmbeddedIndexService() {
		sweepIdxStaging()
		staged, done, err := extractEmbeddedIdx(embeddedIdxGZ)
		if err == nil {
			return staged, done, nil
		}
		extractErr = err
	}
	if side := FindIndexServiceExe(mainExe); side != "" {
		return side, nil, nil
	}
	if allowInstalled {
		if installed := FindInstalledServiceExe(); installed != "" {
			return installed, nil, nil
		}
	}
	if extractErr != nil {
		return "", nil, extractErr
	}
	return "", nil, errors.New("snipglyph-idx.exe not found next to snipglyph.exe")
}

type idxShellExecuteInfoW struct {
	Size       uint32
	Mask       uint32
	Hwnd       uintptr
	Verb       *uint16
	File       *uint16
	Parameters *uint16
	Directory  *uint16
	Show       int32
	InstApp    uintptr
	IDList     uintptr
	Class      *uint16
	HkeyClass  uintptr
	HotKey     uint32
	IconOrMon  uintptr
	Process    uintptr
}

const seeMaskNoCloseProcess = 0x00000040

// idxExitWait bounds how long onExit waits for the elevated process; a staged copy left
// behind after a timeout (or an app exit) is reclaimed later by sweepIdxStaging.
const idxExitWait = 120 * time.Second

// runElevatedIdx launches idxExe elevated and runs onExit (if any) exactly once: right away
// when the launch fails, otherwise after the elevated process exits.
func runElevatedIdx(idxExe, flag string, onExit func()) error {
	proc, err := shellExecuteRunas(idxExe, flag)
	if err != nil {
		if onExit != nil {
			onExit()
		}
		return err
	}
	if onExit == nil {
		if proc != 0 {
			_ = windows.CloseHandle(proc)
		}
		return nil
	}
	go func() {
		if proc != 0 {
			_, _ = windows.WaitForSingleObject(proc, uint32(idxExitWait.Milliseconds()))
			_ = windows.CloseHandle(proc)
		} else {
			time.Sleep(30 * time.Second)
		}
		onExit()
	}()
	return nil
}

// shellExecuteRunas starts idxExe through the UAC "runas" verb and returns its process
// handle, or 0 when the shell did not hand one back.
func shellExecuteRunas(idxExe, flag string) (windows.Handle, error) {
	if idxExe == "" {
		return 0, errors.New("snipglyph-idx.exe not found next to snipglyph.exe")
	}
	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return 0, err
	}
	file, err := windows.UTF16PtrFromString(idxExe)
	if err != nil {
		return 0, err
	}
	params, err := windows.UTF16PtrFromString(flag)
	if err != nil {
		return 0, err
	}
	dir, err := windows.UTF16PtrFromString(filepath.Dir(idxExe))
	if err != nil {
		return 0, err
	}
	sei := idxShellExecuteInfoW{
		Size:       uint32(unsafe.Sizeof(idxShellExecuteInfoW{})),
		Mask:       seeMaskNoCloseProcess,
		Verb:       verb,
		File:       file,
		Parameters: params,
		Directory:  dir,
		Show:       0, // SW_HIDE
	}
	r1, _, callErr := winapi.ShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	runtime.KeepAlive(&sei)
	runtime.KeepAlive(verb)
	runtime.KeepAlive(file)
	runtime.KeepAlive(params)
	runtime.KeepAlive(dir)
	if r1 == 0 {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return 0, fmt.Errorf("ShellExecuteExW(runas %s): %w", flag, callErr)
		}
		return 0, fmt.Errorf("ShellExecuteExW(runas %s) failed", flag)
	}
	return windows.Handle(sei.Process), nil
}
