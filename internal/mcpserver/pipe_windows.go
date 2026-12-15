//go:build windows

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/script"
)

// startupWait is how long a call waits for a SnipGlyph it started to accept requests.
const startupWait = 30 * time.Second

// NamedPipeDispatcher forwards calls to the running SnipGlyph, starting it in the
// background first when it is not running.
func NamedPipeDispatcher() ToolDispatcher {
	return func(ctx context.Context, name string, args json.RawMessage) (ToolResult, error) {
		req := script.IPCRequest{MCPTool: name, MCPArgs: args}
		resp, err := script.SendIPCRequest(req)
		if notRunning(err) {
			resp, err = startAndSend(ctx, req)
		}
		if err != nil {
			return ToolResult{}, err
		}
		if !resp.OK {
			if resp.Error == "" {
				return ToolResult{}, errors.New("SnipGlyph rejected the request")
			}
			return ToolResult{}, errors.New(resp.Error)
		}
		var out ToolResult
		if err := json.Unmarshal([]byte(resp.Output), &out); err != nil {
			return ToolResult{Text: resp.Output}, nil
		}
		return out, nil
	}
}

// notRunning reports whether err means no SnipGlyph instance has the pipe open.
func notRunning(err error) bool { return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) }

func startAndSend(ctx context.Context, req script.IPCRequest) (script.IPCResponse, error) {
	if err := startPrimary(); err != nil {
		return script.IPCResponse{}, fmt.Errorf("SnipGlyph is not running and could not be started: %w", err)
	}
	deadline := time.Now().Add(startupWait)
	for {
		resp, err := script.SendIPCRequest(req)
		if !notRunning(err) {
			return resp, err
		}
		if time.Now().After(deadline) {
			return script.IPCResponse{}, fmt.Errorf("started SnipGlyph, but it did not accept requests within %s", startupWait)
		}
		select {
		case <-ctx.Done():
			return script.IPCResponse{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// startPrimary launches this executable as the tray app. It leaves the client's job object
// when allowed, so closing the AI client does not take SnipGlyph down with it.
func startPrimary() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	const createBreakawayFromJob = 0x01000000
	base := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS)
	var startErr error
	for _, flags := range []uint32{base | createBreakawayFromJob, base} {
		cmd := exec.Command(exe, "--background")
		cmd.Dir = filepath.Dir(exe)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		if startErr = cmd.Start(); startErr == nil {
			return cmd.Process.Release()
		}
	}
	return startErr
}
