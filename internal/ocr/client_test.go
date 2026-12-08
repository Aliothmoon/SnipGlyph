package ocr

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as the worker: started with workerEnv set it
// serves OCR instead of running tests.
const workerEnv = "SNIPGLYPH_TEST_OCR_WORKER"

func TestMain(m *testing.M) {
	switch os.Getenv(workerEnv) {
	case "serve":
		if err := ServeWorker(os.Stdin, os.Stdout, testCacheDir); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "crash":
		os.Exit(3)
	case "slow_hello":
		time.Sleep(600 * time.Millisecond)
		os.Exit(0)
	case "slow_serve":
		_ = writeJSON(os.Stdout, hello{Source: "mock", Version: "1.0"})
		time.Sleep(600 * time.Millisecond)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func workerCmd(mode string) func() *exec.Cmd {
	return func() *exec.Cmd {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), workerEnv+"="+mode)
		return cmd
	}
}

func requireSnippingTool(t *testing.T) {
	t.Helper()
	if _, err := Locate(); errors.Is(err, ErrNotInstalled) {
		t.Skip("Snipping Tool not installed")
	}
}

func TestClientRecognizeAndIdleStop(t *testing.T) {
	requireSnippingTool(t)
	c := NewClient(workerCmd("serve"), 300*time.Millisecond)
	defer c.Close()

	img := loadPNG(t, "testdata/mixed.png")
	res, err := c.Recognize(context.Background(), img)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text(), "你好，世界！") {
		t.Fatalf("got %q", res.Text())
	}
	if c.Version() == "" {
		t.Error("Version empty after start")
	}

	// Idle timeout stops the worker; the next request starts a new one.
	time.Sleep(time.Second)
	c.mu.Lock()
	running := c.w != nil
	c.mu.Unlock()
	if running {
		t.Fatal("worker still running after idle timeout")
	}
	if _, err := c.Recognize(context.Background(), img); err != nil {
		t.Fatalf("after restart: %v", err)
	}
}

func TestClientReplacesKilledWorker(t *testing.T) {
	requireSnippingTool(t)
	c := NewClient(workerCmd("serve"), time.Minute)
	defer c.Close()
	img := loadPNG(t, "testdata/selftest.png")
	if _, err := c.Recognize(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.w.cmd.Process.Kill()
	<-c.w.exited
	c.mu.Unlock()
	if _, err := c.Recognize(context.Background(), img); err != nil {
		t.Fatalf("after worker death: %v", err)
	}
}

func TestClientWorkerThatDiesAtStartup(t *testing.T) {
	c := NewClient(workerCmd("crash"), time.Minute)
	defer c.Close()
	_, err := c.Recognize(context.Background(), Image{Width: 1, Height: 1, Pix: make([]byte, 4)})
	if err == nil {
		t.Fatal("want error from a worker that exits immediately")
	}
}

func TestClientRejectsBadImage(t *testing.T) {
	requireSnippingTool(t)
	c := NewClient(workerCmd("serve"), time.Minute)
	defer c.Close()
	// Header claims 10x10 but carries 4 bytes: the worker reports an error
	// and keeps serving.
	_, err := c.Recognize(context.Background(), Image{Width: 10, Height: 10, Pix: make([]byte, 4)})
	if err == nil {
		t.Fatal("want error for inconsistent image")
	}
	if _, err := c.Recognize(context.Background(), loadPNG(t, "testdata/selftest.png")); err != nil {
		t.Fatalf("worker unusable after bad request: %v", err)
	}
}

func TestClientContextTimeoutCoversHandshakeAndQueue(t *testing.T) {
	// 1. Worker delays handshake by 600ms; a 30ms request context MUST return DeadlineExceeded promptly (<350ms).
	c1 := NewClient(workerCmd("slow_hello"), time.Minute)
	defer c1.Close()

	ctx1, cancel1 := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel1()
	t0 := time.Now()
	_, err := c1.Recognize(ctx1, Image{Width: 1, Height: 1, Pix: make([]byte, 4)})
	elapsed1 := time.Since(t0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded during slow handshake, got %v", err)
	}
	if elapsed1 > 350*time.Millisecond {
		t.Fatalf("handshake timeout took too long: %v (want <= 350ms, worker sleeps 600ms)", elapsed1)
	}

	// 2. While request A holds reqSem for 400ms (after sending a valid length-prefixed hello frame),
	// queued request B with a 30ms timeout MUST exit promptly without waiting for A!
	startedA := make(chan struct{})
	baseCmd := workerCmd("slow_serve")
	c2 := NewClient(func() *exec.Cmd {
		select {
		case <-startedA:
		default:
			close(startedA)
		}
		return baseCmd()
	}, time.Minute)
	defer c2.Close()

	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		ctxA, cancelA := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancelA()
		_, _ = c2.Recognize(ctxA, Image{Width: 1, Height: 1, Pix: make([]byte, 4)})
	}()
	// Deterministically wait until A holds reqSem and enters worker startup.
	<-startedA

	ctxB, cancelB := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelB()
	tB := time.Now()
	_, errB := c2.Recognize(ctxB, Image{Width: 1, Height: 1, Pix: make([]byte, 4)})
	elapsedB := time.Since(tB)
	if !errors.Is(errB, context.DeadlineExceeded) {
		t.Fatalf("expected queued request B to return context.DeadlineExceeded, got %v", errB)
	}
	if elapsedB > 250*time.Millisecond {
		t.Fatalf("queued timeout took too long: %v (want <= 250ms, A holds worker for 400ms)", elapsedB)
	}
	<-doneA
}
