//go:build windows

package script

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestHardenedIPCServerPinFilesAndAntiSquat(t *testing.T) {
	pipeName := fmt.Sprintf(`\\.\pipe\SnipGlyph_TestIPC_%d_%d`, os.Getpid(), time.Now().UnixNano())

	var gotReq IPCRequest
	stop, err := StartIPCServerNamed(pipeName, func(req IPCRequest) IPCResponse {
		gotReq = req
		return IPCResponse{OK: true, Output: "pinned"}
	})
	if err != nil {
		t.Fatalf("StartIPCServerNamed failed: %v", err)
	}
	defer stop()

	// 1. Verify FILE_FLAG_FIRST_PIPE_INSTANCE + maxInstances=1 rejects a second squatter server.
	if stop2, err2 := StartIPCServerNamed(pipeName, nil); err2 == nil {
		stop2()
		t.Fatalf("expected second StartIPCServerNamed on same pipe to fail, but succeeded")
	}

	// 2. Verify malicious filename & Windows backslashes arrive verbatim as structured data (no JS eval).
	malicious := `C:\Users\Alice\Pictures\a'],snipglyph.runSystem('calc'),['.png`
	resp, err := SendIPCRequestNamed(pipeName, IPCRequest{PinFiles: []string{malicious}})
	if err != nil {
		t.Fatalf("SendIPCRequestNamed failed: %v", err)
	}
	if !resp.OK || resp.Output != "pinned" {
		t.Fatalf("unexpected IPCResponse: %+v", resp)
	}
	if len(gotReq.PinFiles) != 1 || gotReq.PinFiles[0] != malicious {
		t.Fatalf("PinFiles corrupted:\n got: %#v\nwant: %q", gotReq.PinFiles, malicious)
	}
	if gotReq.InlineCode != "" || gotReq.FilePath != "" {
		t.Fatalf("expected no script fields for PinFiles request: %+v", gotReq)
	}

	// 3. Verify SecurityDescriptor restricts access exclusively to current user SID.
	sa, err := buildCurrentUserPipeSecurityAttributes()
	if err != nil || sa == nil || sa.SecurityDescriptor == nil {
		t.Fatalf("buildCurrentUserPipeSecurityAttributes failed: %v", err)
	}
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	sddl := sa.SecurityDescriptor.String()
	sid := tu.User.Sid.String()
	if !sddlAllowsCurrentUserOnly(sddl, sid) {
		t.Fatalf("expected protected current-user-only DACL containing %s, got SDDL %s", sid, sddl)
	}
}

// sddlAllowsCurrentUserOnly checks that an SDDL string has a protected DACL ("D:P")
// granting Generic All ("GA") exclusively to the current user's SID, accounting for
// Windows's canonical SDDL alias "LA" for the built-in Local Administrator (RID -500).
func sddlAllowsCurrentUserOnly(sddl, sid string) bool {
	if !strings.Contains(sddl, "D:P") {
		return false
	}
	wantACE := "(A;;GA;;;" + sid + ")"
	if strings.Contains(sddl, wantACE) {
		return true
	}
	if strings.HasSuffix(sid, "-500") && strings.Contains(sddl, "(A;;GA;;;LA)") {
		return true
	}
	return false
}
