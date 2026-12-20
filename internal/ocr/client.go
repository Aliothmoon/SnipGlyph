package ocr

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// startTimeout bounds loading the engine in a fresh worker; it normally
// takes well under a second.
const startTimeout = 30 * time.Second

// builtinMaxIdle caps idle residency for the built-in engine, which reloads in
// ~45 ms (unlike OneOCR's ~850 ms), so post-4K RAM is returned promptly.
const builtinMaxIdle = 2 * time.Minute

// Client runs OCR in a worker process started on demand and stopped after
// it has been idle for a while, so the OCR engine is only resident while
// in use. A crashed or misbehaving worker is replaced on the next request.
// Requests are served one at a time. Safe for concurrent use.
type Client struct {
	newCmd func() *exec.Cmd
	idle   time.Duration

	semOnce sync.Once
	reqSem  chan struct{} // 1-slot context-aware request & lifecycle serializer

	mu      sync.Mutex
	w       *worker // nil when not running
	gen     int     // bumps whenever w changes, to void stale idle timers
	timer   *time.Timer
	version string
	source  Source
}

type worker struct {
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *bufio.Reader
	rawOut *os.File
	job    windows.Handle
	exited chan struct{}
}

// NewClient returns a client that starts workers with newCmd, a command
// whose process calls ServeWorker on its stdin/stdout.
func NewClient(newCmd func() *exec.Cmd, idle time.Duration) *Client {
	c := &Client{newCmd: newCmd, idle: idle}
	c.initSem()
	return c
}

func (c *Client) initSem() {
	c.semOnce.Do(func() {
		c.reqSem = make(chan struct{}, 1)
	})
}

func (c *Client) acquireReq(ctx context.Context) error {
	c.initSem()
	// Fast-fail if ctx is already cancelled even when the queue is free.
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	select {
	case c.reqSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) releaseReq() {
	c.initSem()
	<-c.reqSem
}

// Warm starts the worker in the background if it is not running, so that a
// following Recognize does not wait for the engine to load.
func (c *Client) Warm() {
	go func() {
		if err := c.acquireReq(context.Background()); err != nil {
			return
		}
		defer c.releaseReq()
		if err := c.ensure(context.Background()); err != nil {
			slog.Warn("ocr warm-up failed", "err", err)
			return
		}
		c.armTimer()
	}()
}

// Version is the version of the engine the last worker since Close loaded:
// the Snipping Tool version for OneOCR, the model name for the built-in
// engine, or "".
func (c *Client) Version() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.version
}

// Source is where the engine of the last worker since Close came from
// (SourceBuiltin for the built-in engine), or "".
func (c *Client) Source() Source {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.source
}

// Recognize runs OCR on img. Cancelling ctx aborts queue wait, startup handshake, or active I/O.
func (c *Client) Recognize(ctx context.Context, img Image) (Result, error) {
	if err := c.acquireReq(ctx); err != nil {
		return Result{}, err
	}
	defer c.releaseReq()

	if err := c.ensure(ctx); err != nil {
		return Result{}, err
	}
	defer c.armTimer()

	type reply struct {
		resp response
		err  error
	}
	c.mu.Lock()
	w := c.w
	c.mu.Unlock()
	if w == nil {
		return Result{}, &Error{Code: ErrCodeWorkerStart}
	}

	// For large valid frames (>= 256 KB, e.g. 1080p/4K), pass pixels over a
	// pagefile-backed shared memory section instead of Windows' 4 KB anonymous pipe.
	var shm *shmHandle
	if len(img.Pix) >= shmThreshold && img.Width > 0 && img.Height > 0 && img.Width*img.Height*4 == len(img.Pix) {
		if s, err := createFrameSHM(img.Pix); err == nil {
			shm = s
			defer shm.close()
		}
	}

	ch := make(chan reply, 1)
	go func() {
		var r reply
		if shm != nil {
			r.err = writeSHMRequest(w.stdin, img.Width, img.Height, len(img.Pix), shm.name)
		} else {
			r.err = writeRequest(w.stdin, img)
		}
		if r.err == nil {
			r.err = readJSON(w.stdout, &r.resp)
		}
		ch <- r
	}()
	var r reply
	select {
	case r = <-ch:
	case <-ctx.Done():
		c.stop(false)
		<-ch
		return Result{}, ctx.Err()
	}
	if r.err != nil {
		c.stop(false)
		return Result{}, wrapErr(ErrCodeWorkerIO, "", r.err)
	}
	if err := r.resp.err(); err != nil {
		return Result{}, err
	}
	postprocess(&r.resp.Result)
	return r.resp.Result, nil
}

// Close stops the worker synchronously and forgets its engine, as the next one
// may load another. The client may still be used afterwards.
func (c *Client) Close() {
	_ = c.acquireReq(context.Background())
	defer c.releaseReq()
	c.stop(true)
	c.mu.Lock()
	c.version, c.source = "", ""
	c.mu.Unlock()
}

// CloseAsync forgets the current engine immediately without blocking the caller
// (safe to call from the UI thread when OCR settings change) and stops the
// running worker asynchronously.
func (c *Client) CloseAsync() {
	c.mu.Lock()
	c.version, c.source = "", ""
	c.gen++
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	go func() {
		_ = c.acquireReq(context.Background())
		defer c.releaseReq()
		c.stop(true)
		c.mu.Lock()
		c.version, c.source = "", ""
		c.mu.Unlock()
	}()
}

// ensure starts a worker unless a live one exists. Caller must hold reqSem.
func (c *Client) ensure(ctx context.Context) error {
	c.mu.Lock()
	existing := c.w
	c.mu.Unlock()
	if existing != nil {
		select {
		case <-existing.exited:
			slog.Warn("ocr worker exited unexpectedly")
			c.stop(false)
		default:
			return nil
		}
	}
	w, h, err := c.start(ctx)
	if err != nil {
		return err
	}
	if err := h.err(); err != nil {
		c.mu.Lock()
		c.w = w
		c.mu.Unlock()
		c.stop(true)
		return err
	}
	c.mu.Lock()
	c.w, c.version, c.source = w, h.Version, h.Source
	c.gen++
	c.mu.Unlock()
	return nil
}

func (c *Client) start(ctx context.Context) (*worker, hello, error) {
	if err := ctx.Err(); err != nil {
		return nil, hello{}, err
	}
	began := time.Now()
	cmd := c.newCmd()
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, hello{}, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, hello{}, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return nil, hello{}, err
	}
	// *os.File ends mean exec starts no copying goroutines and Wait never
	// closes our ends of the pipes underneath a pending read.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	err = cmd.Start()
	inR.Close()
	outW.Close()
	errW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		errR.Close()
		return nil, hello{}, wrapErr(ErrCodeWorkerStart, "", err)
	}
	job := attachKillOnCloseJob(cmd.Process.Pid)
	w := &worker{
		cmd:    cmd,
		stdin:  inW,
		stdout: bufio.NewReaderSize(outR, 64*1024),
		rawOut: outR,
		job:    job,
		exited: make(chan struct{}),
	}
	go forwardLog(errR, cmd.Process.Pid)
	go func() {
		_ = cmd.Wait()
		close(w.exited)
	}()

	type result struct {
		h   hello
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var r result
		r.err = readJSON(w.stdout, &r.h)
		ch <- r
	}()
	timer := time.NewTimer(startTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			w.kill()
			return nil, hello{}, wrapErr(ErrCodeWorkerStart, "", r.err)
		}
		slog.Info("ocr worker ready", "pid", cmd.Process.Pid, "source", r.h.Source, "version", r.h.Version, "dir", r.h.Dir, "took", time.Since(began).Round(time.Millisecond), "err", r.h.Error)
		return w, r.h, nil
	case <-ctx.Done():
		w.kill()
		<-ch
		return nil, hello{}, ctx.Err()
	case <-timer.C:
		w.kill()
		<-ch
		return nil, hello{}, &Error{Code: ErrCodeWorkerTimeout}
	}
}

// stop shuts the worker down: politely (close stdin, wait briefly) or not.
// Caller must hold reqSem.
func (c *Client) stop(graceful bool) {
	c.mu.Lock()
	if c.w == nil {
		c.mu.Unlock()
		return
	}
	w := c.w
	c.w = nil
	c.gen++
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()

	if graceful {
		w.stdin.Close()
		select {
		case <-w.exited:
		case <-time.After(3 * time.Second):
		}
	}
	w.kill()
}

// armTimer schedules an idle shutdown. Caller must hold reqSem.
func (c *Client) armTimer() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.w == nil || c.idle <= 0 {
		return
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	wait := c.idle
	if c.source == SourceBuiltin && wait > builtinMaxIdle {
		wait = builtinMaxIdle
	}
	gen := c.gen
	c.timer = time.AfterFunc(wait, func() {
		if err := c.acquireReq(context.Background()); err != nil {
			return
		}
		defer c.releaseReq()
		c.mu.Lock()
		same := c.gen == gen && c.w != nil
		c.mu.Unlock()
		if same {
			slog.Info("ocr worker idle, stopping")
			c.stop(true)
		}
	})
}

func (w *worker) kill() {
	w.stdin.Close()
	_ = w.cmd.Process.Kill()
	<-w.exited
	w.rawOut.Close()
	closeJobHandle(w.job)
	w.job = 0
}

// forwardLog copies the worker's stderr (its slog output and any crash
// trace) into our log.
func forwardLog(r io.ReadCloser, pid int) {
	defer r.Close()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		slog.Info("ocr-worker", "pid", pid, "line", sc.Text())
	}
}
