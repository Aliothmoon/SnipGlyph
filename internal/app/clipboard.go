package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/png"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/input"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/winclip"
)

// clipboard is the clipboard history part of App.
type clipOCRJob struct {
	id       int64
	pngBytes []byte
}

// clipboard is the clipboard history part of App.
type clipboard struct {
	clip        *cliphist.Store    // nil when the database could not be opened
	clipStop    context.CancelFunc // stops the watcher; nil when not watching
	clipOCRStop context.CancelFunc // stops the background image OCR worker
	clipOCRCh   chan clipOCRJob    // bounded queue for async image OCR indexing
	clipPrev    win.HWND           // the window in front before the panel opened

	// clipPaused is set while 划词 sends its own Ctrl+C; clipIgnore is the
	// last clipboard sequence number that SnipGlyph itself caused.
	clipPaused atomic.Bool
	clipIgnore atomic.Uint32
}

// openClipboard opens the database and starts recording if enabled. It
// returns a problem to report, or "".
func (a *App) openClipboard() string {
	st, err := cliphist.Open(a.opts.ClipboardPath, a.cfg.Clipboard.Limit)
	if err != nil {
		slog.Error("open clipboard history", "path", a.opts.ClipboardPath, "err", err)
		return fmt.Sprintf(i18n.Current().ClipUnavailable, err.Error())
	}
	a.clip = st
	a.startClipOCRWorker()
	return a.applyClipboard()
}

// applyClipboard starts or stops recording to match the config. UI thread.
func (a *App) applyClipboard() string {
	if a.clip == nil {
		return ""
	}
	a.clip.SetLimit(a.cfg.Clipboard.Limit)
	on := a.cfg.Clipboard.Enabled
	if a.workspace != nil {
		a.workspace.SyncRecording(on, a.cfg.History.Enabled)
	}
	switch {
	case on && a.clipStop == nil:
		ctx, stop := context.WithCancel(context.Background())
		if err := winclip.Watch(ctx, a.clipChanged); err != nil {
			stop()
			slog.Error("watch clipboard", "err", err)
			return fmt.Sprintf(i18n.Current().ClipWatchFailed, err.Error())
		}
		a.clipStop = stop
		slog.Info("recording the clipboard")
	case !on && a.clipStop != nil:
		a.clipStop()
		a.clipStop = nil
		slog.Info("stopped recording the clipboard")
	}
	return ""
}

func (a *App) closeClipboard() {
	if a.clipStop != nil {
		a.clipStop()
	}
	if a.clipOCRStop != nil {
		a.clipOCRStop()
		a.clipOCRStop = nil
	}
	if a.clip != nil {
		a.clip.Close()
	}
}

// clipChanged records the new clipboard content. It runs on the watcher's
// goroutine, one change at a time.
func (a *App) clipChanged() {
	// Some programs open and close the clipboard several times while
	// copying; read once they are done.
	time.Sleep(40 * time.Millisecond)
	if a.clipPaused.Load() || winclip.Sequence() <= a.clipIgnore.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	began := time.Now()
	snap, err := cliphist.Read(ctx)
	if err != nil {
		slog.Warn("read clipboard", "err", err)
		return
	}
	it, err := snap.Item()
	switch {
	case errors.Is(err, cliphist.ErrSkip):
		if snap.Private {
			slog.Debug("clipboard content marked private, not recorded")
		}
		return
	case err != nil:
		slog.Warn("clipboard item", "err", err)
		return
	}
	if a.isIgnoredClipboardSource(it.Source) {
		slog.Debug("clipboard source ignored by process ignore list", "source", it.Source)
		return
	}
	id, err := a.clip.Record(ctx, it)
	if err != nil {
		slog.Warn("record clipboard", "err", err)
		return
	}
	if it.Kind == cliphist.Image && len(it.PNG) > 0 && id > 0 {
		a.enqueueClipImageOCR(id, it.PNG)
	}
	slog.Debug("clipboard recorded", "kind", it.Kind, "source", it.Source, "took", time.Since(began).Round(time.Millisecond))
	ui.Post(func() {
		if a.workspace != nil {
			a.workspace.RefreshClipboard()
		}
	})
}

func normalizeProcessName(name string) string {
	s := strings.ToLower(strings.TrimSpace(filepath.Base(strings.TrimSpace(name))))
	return strings.TrimSuffix(s, ".exe")
}

func matchIgnoredProcess(source string, ignoreLists ...[]string) bool {
	want := normalizeProcessName(source)
	if want == "" || want == "." {
		return false
	}
	for _, list := range ignoreLists {
		for _, entry := range list {
			if norm := normalizeProcessName(entry); norm != "" && norm == want {
				return true
			}
		}
	}
	return false
}

func (a *App) isIgnoredClipboardSource(source string) bool {
	return matchIgnoredProcess(source, a.cfg.Suite.ProcessIgnoreList, a.cfg.Suite.GlobalMouse.IgnoreProcesses)
}

func (a *App) startClipOCRWorker() {
	if a.clipOCRStop != nil {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	ch := make(chan clipOCRJob, 16)
	a.clipOCRStop = stop
	a.clipOCRCh = ch
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-ch:
				a.runClipImageOCR(ctx, job)
			}
		}
	}()
}

func (a *App) enqueueClipImageOCR(id int64, pngBytes []byte) {
	if a.ocr == nil || a.clip == nil || a.clipOCRCh == nil || len(pngBytes) == 0 {
		return
	}
	buf := append([]byte(nil), pngBytes...)
	select {
	case a.clipOCRCh <- clipOCRJob{id: id, pngBytes: buf}:
	default:
		slog.Debug("clip image OCR queue full, skipping", "id", id)
	}
}

func (a *App) runClipImageOCR(parent context.Context, job clipOCRJob) {
	if a.ocr == nil || a.clip == nil || len(job.pngBytes) == 0 {
		return
	}
	img, _, err := image.Decode(bytes.NewReader(job.pngBytes))
	if err != nil {
		slog.Debug("clip image OCR decode skipped", "id", job.id, "err", err)
		return
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 16 || h < 16 || int64(w)*int64(h) > 25_000_000 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	res, err := a.ocr.Recognize(ctx, ocr.FromImage(img))
	if err != nil {
		slog.Debug("clip image OCR failed", "id", job.id, "err", err)
		return
	}
	text := strings.TrimSpace(res.Text())
	if text == "" {
		return
	}
	saveCtx, saveCancel := context.WithTimeout(parent, 3*time.Second)
	defer saveCancel()
	if err := a.clip.UpdateOCRText(saveCtx, job.id, text); err != nil {
		slog.Debug("clip image OCR index update failed", "id", job.id, "err", err)
		return
	}
	slog.Debug("clip image OCR indexed", "id", job.id, "chars", len([]rune(text)))
	ui.Post(func() {
		if a.workspace != nil {
			a.workspace.RefreshClipboard()
		}
	})
}

// ownClipboardChange marks the clipboard's current content as SnipGlyph's
// own doing, so the recorder leaves it alone.
func (a *App) ownClipboardChange() { a.clipIgnore.Store(winclip.Sequence()) }

// toggleClipPanel shows the unified workspace in quick clipboard paste mode,
// or hides it if already open on the clipboard page. UI thread.
func (a *App) toggleClipPanel() {
	if a.workspace != nil && a.workspace.Visible() && a.workspace.ActivePage() == ui.PageClipboard {
		a.workspace.Hide()
		return
	}
	tr := i18n.Current()
	if a.clip == nil {
		a.tray.Warn(ClipboardHistory.String(), tr.ClipUnavailableLog)
		return
	}
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open clipboard panel", "err", err)
		a.tray.Warn(ClipboardHistory.String(), fmt.Sprintf(tr.OpenClipPanelFailed, err.Error()))
		return
	}
	a.clipPrev = win.GetForegroundWindow()
	a.workspace.OpenQuickClip()
}

// pasteClip pastes an item into the window that was in front of the panel.
// UI thread.
var (
	user32ClipWin      = windows.NewLazySystemDLL("user32.dll")
	procIsWindowClip   = user32ClipWin.NewProc("IsWindow")
)

func isValidWindow(hwnd win.HWND) bool {
	if hwnd == 0 {
		return false
	}
	r, _, _ := procIsWindowClip.Call(uintptr(hwnd))
	return r != 0
}

func executeVerifiedPaste(
	prev win.HWND,
	isWin func(win.HWND) bool,
	setFG func(win.HWND) bool,
	getFG func() win.HWND,
	waitRel func(context.Context) error,
	sendPaste func() error,
) bool {
	if prev == 0 || !isWin(prev) {
		return false
	}
	setFG(prev)
	for deadline := time.Now().Add(500 * time.Millisecond); isWin(prev) && getFG() != prev && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if !isWin(prev) || getFG() != prev {
		slog.Warn("paste aborted: target window did not regain foreground", "hwnd", prev)
		return false
	}
	// Shift may still be down from Shift+Enter.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := waitRel(ctx); err != nil {
		slog.Warn("paste: keys held", "err", err)
		return false
	}
	// Re-verify immediately before sending Ctrl+V in case target closed or focus moved while releasing keys.
	if !isWin(prev) || getFG() != prev {
		slog.Warn("paste aborted: target window lost focus during key release", "hwnd", prev)
		return false
	}
	if err := sendPaste(); err != nil {
		slog.Warn("paste", "err", err)
		return false
	}
	return true
}

func (a *App) pasteClip(id int64, plain bool) {
	prev := a.clipPrev
	a.putClip(id, plain, func() {
		executeVerifiedPaste(
			prev,
			isValidWindow,
			win.SetForegroundWindow,
			win.GetForegroundWindow,
			func(ctx context.Context) error { return input.WaitReleased(ctx, 2*time.Second) },
			func() error { return input.Ctrl('V') },
		)
	})
}

// putClip puts an item on the clipboard, moves it to the top of its tab and
// then runs after, all off the UI thread. UI thread.
func (a *App) putClip(id int64, plain bool, after func()) {
	st := a.clip
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := func() error {
			it, err := st.Get(ctx, id)
			if err != nil {
				return err
			}
			formats, err := cliphist.Formats(it, plain)
			if err != nil {
				return err
			}
			// Not recorded again: the item is already there, and a plain
			// paste would strip its formatting.
			a.clipPaused.Store(true)
			defer a.clipPaused.Store(false)
			if err := winclip.Write(ctx, formats, winclip.WriteOptions{}); err != nil {
				return err
			}
			a.ownClipboardChange()
			return st.Touch(ctx, id)
		}()
		if err != nil {
			slog.Warn("put clipboard item", "id", id, "err", err)
			toast.Show(fmt.Sprintf(i18n.Current().PutToClipFailed, err.Error()), cursorAnchor())
			return
		}
		if after != nil {
			after()
		}
	}()
}
