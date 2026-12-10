//go:build windows

package script

import (
	"fmt"
	"os"
	"strings"
	"sync"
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

// A slow request (an MCP OCR call) must not keep another client from being served: the
// second request arrives and is answered while the first is still running.
func TestIPCServerServesWhileARequestIsSlow(t *testing.T) {
	pipeName := fmt.Sprintf(`\\.\pipe\SnipGlyph_TestIPCSlow_%d_%d`, os.Getpid(), time.Now().UnixNano())
	release := make(chan struct{})
	stop, err := StartIPCServerNamed(pipeName, func(req IPCRequest) IPCResponse {
		if req.MCPTool == "slow" {
			<-release
		}
		return IPCResponse{OK: true, Output: req.MCPTool + "done"}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	slowDone := make(chan IPCResponse, 1)
	go func() {
		resp, _ := SendIPCRequestNamed(pipeName, IPCRequest{MCPTool: "slow"})
		slowDone <- resp
	}()
	time.Sleep(150 * time.Millisecond) // the slow request is now being handled

	start := time.Now()
	resp, err := SendIPCRequestNamed(pipeName, IPCRequest{PinFiles: []string{"a.png"}})
	if err != nil || !resp.OK {
		t.Fatalf("request during a slow one: %+v, %v", resp, err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("request during a slow one took %v", d)
	}
	close(release)
	select {
	case r := <-slowDone:
		if r.Output != "slowdone" {
			t.Fatalf("slow request answered %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("slow request never answered")
	}

	// More clients than the server handles at once still all get through.
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, err := SendIPCRequestNamed(pipeName, IPCRequest{MCPTool: "x"}); err != nil || !r.OK {
				errs <- fmt.Errorf("%+v %v", r, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
