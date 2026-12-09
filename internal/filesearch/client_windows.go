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
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/winapi"
)

// ErrServiceUnavailable indicates the SnipGlyphIndex Windows service is not running.
var ErrServiceUnavailable = errors.New("snipglyph-idx service unavailable")

type pipeConn struct {
	h windows.Handle
}

func (c *pipeConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	var n uint32
	if err := windows.ReadFile(c.h, p, &n, nil); err != nil {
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
	var n uint32
	if err := windows.WriteFile(c.h, p, &n, nil); err != nil {
		return int(n), err
	}
	return int(n), nil
}

func (c *pipeConn) Close() error {
	if c.h == 0 || c.h == windows.InvalidHandle {
		return nil
	}
	h := c.h
	c.h = windows.InvalidHandle
	return windows.CloseHandle(h)
}

func dialPipe() (*pipeConn, error) {
	p, err := windows.UTF16PtrFromString(PipeName)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return nil, ErrServiceUnavailable
	}
	return &pipeConn{h: h}, nil
}

// Client talks to the SnipGlyphIndex Rust service over \\.\pipe\SnipGlyphIdx_v1.
type Client struct {
	mu    sync.Mutex
	conn  *pipeConn
	reqID atomic.Uint64
}

func NewClient() *Client {
	return &Client{}
}

func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
}

func (c *Client) ensureConnLocked() (*pipeConn, error) {
	if c.conn != nil {
		return c.conn, nil
	}
	conn, err := dialPipe()
	if err != nil {
		return nil, err
	}
	c.conn = conn
	return conn, nil
}

func (c *Client) dropConnLocked() {
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
}

func (c *Client) roundTrip(ctx context.Context, msgType uint16, payload []byte) (FrameHeader, []byte, error) {
	if err := ctx.Err(); err != nil {
		return FrameHeader{}, nil, err
	}
	id := c.reqID.Add(1)

	c.mu.Lock()
	defer c.mu.Unlock()

	for attempt := range 2 {
		conn, err := c.ensureConnLocked()
		if err != nil {
			return FrameHeader{}, nil, err
		}
		// If context cancels mid-call, close handle to abort blocking ReadFile cleanly.
		stopCancel := context.AfterFunc(ctx, func() {
			// Best-effort separate cancel packet or immediate close
			if cancelConn, cerr := dialPipe(); cerr == nil {
				var cpay [8]byte
				binary.LittleEndian.PutUint64(cpay[:], id)
				_ = WriteFrame(cancelConn, MsgSearchCancel, 0, id, cpay[:])
				_ = cancelConn.Close()
			}
		})

		werr := WriteFrame(conn, msgType, 0, id, payload)
		if werr != nil {
			stopCancel()
			c.dropConnLocked()
			if attempt == 0 {
				continue
			}
			return FrameHeader{}, nil, ErrServiceUnavailable
		}
		hdr, resp, rerr := ReadFrame(conn, MaxRespBytes)
		stopCancel()
		if rerr != nil {
			c.dropConnLocked()
			if attempt == 0 && ctx.Err() == nil {
				continue
			}
			if ctx.Err() != nil {
				return FrameHeader{}, nil, ctx.Err()
			}
			return FrameHeader{}, nil, ErrServiceUnavailable
		}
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
	return runElevatedIdx(idxExe, "--install")
}

// UninstallServiceElevated invokes `snipglyph-idx.exe --uninstall` via Windows UAC elevation.
func UninstallServiceElevated(idxExe string) error {
	return runElevatedIdx(idxExe, "--uninstall")
}

func runElevatedIdx(idxExe, flag string) error {
	if idxExe == "" {
		return errors.New("snipglyph-idx.exe not found next to snipglyph.exe")
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(idxExe)
	params, _ := windows.UTF16PtrFromString(flag)
	dir, _ := windows.UTF16PtrFromString(filepath.Dir(idxExe))
	r1, _, err := winapi.ShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(params)),
		uintptr(unsafe.Pointer(dir)),
		0, // SW_HIDE
	)
	if r1 <= 32 {
		if err != nil && err != windows.ERROR_SUCCESS {
			return fmt.Errorf("ShellExecuteW(runas %s): %w", flag, err)
		}
		return fmt.Errorf("ShellExecuteW(runas %s) failed: code %d", flag, r1)
	}
	return nil
}
