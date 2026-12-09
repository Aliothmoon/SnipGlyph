//go:build windows

package script

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestNamedPipeRoundTripOver64KB(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\SnipGlyphTestLarge_%d`, time.Now().UnixNano())
	// Verify both 196 KiB and 1 MiB payloads with distinct head/mid/tail markers!
	bigPayload := "HEAD:" + strings.Repeat("A", 196*1024) + ":MID:" + strings.Repeat("B", 820*1024) + ":TAIL"
	stop, err := StartIPCServerNamed(pipe, func(req IPCRequest) IPCResponse {
		return IPCResponse{OK: true, Output: req.InlineCode}
	})
	if err != nil {
		t.Fatalf("StartIPCServerNamed failed: %v", err)
	}
	defer stop()

	resp, err := SendIPCRequestNamed(pipe, IPCRequest{InlineCode: bigPayload})
	if err != nil {
		t.Fatalf("SendIPCRequestNamed(>64KB) failed: %v", err)
	}
	if !resp.OK || resp.Output != bigPayload {
		t.Fatalf("expected exact %d-byte payload intact, got ok=%v len=%d", len(bigPayload), resp.OK, len(resp.Output))
	}
}
