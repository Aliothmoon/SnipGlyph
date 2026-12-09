//go:build windows

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"SnipGlyph/internal/script"
)

func NamedPipeDispatcher() ToolDispatcher {
	return func(_ context.Context, name string, args json.RawMessage) (ToolResult, error) {
		resp, err := script.SendIPCRequest(script.IPCRequest{
			MCPTool: name,
			MCPArgs: args,
		})
		if err != nil {
			return ToolResult{}, fmt.Errorf("failed to connect to running SnipGlyph instance over Named Pipe: %w", err)
		}
		if !resp.OK {
			if resp.Error == "" {
				return ToolResult{}, errors.New("SnipGlyph rejected MCP request")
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
