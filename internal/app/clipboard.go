package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/input"
	"SnipGlyph/internal/netx"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
)

// clipboard is the clipboard history part of App.
type clipOCRJob struct {
	id       int64
	pngBytes []byte
}

type clipWebGIFJob struct {
	id          int64
	copiedSeq   uint32
	imgURL      string
	fallbackURL string
	referer     string
	inFlight    *clipGIFInFlight
}

type clipGIFInFlight struct {
	seq  uint32
	done chan struct{}
	gif  []byte
}

// clipboard is the clipboard history part of App.
type clipboard struct {
	clip          *cliphist.Store    // nil when the database could not be opened
	clipStop      context.CancelFunc // stops the watcher; nil when not watching
	clipOCRStop   context.CancelFunc // stops the background image OCR worker
	clipOCRCh     chan clipOCRJob    // bounded queue for async image OCR indexing
	clipGIFStop   context.CancelFunc // stops the background web-GIF upgrade worker
	clipGIFCh     chan clipWebGIFJob // bounded queue for browser-copied web GIF recovery
	clipGIFMu     sync.Mutex         // guards clipGIFActive
	clipGIFActive *clipGIFInFlight   // latest in-flight/completed web-GIF upgrade for a clipboard sequence
	clipWriteMu   sync.Mutex         // serializes SnipGlyph's own clipboard writes
	clipPrev      win.HWND           // the window in front before the panel opened

	// clipPaused is > 0 while 划词 sends Ctrl+C or SnipGlyph writes to the clipboard;
	// clipIgnore is the last clipboard sequence number that SnipGlyph itself caused.
	clipPaused atomic.Int32
	clipIgnore atomic.Uint32
}

func (a *App) pauseClipboard()  { a.clipPaused.Add(1) }
func (a *App) resumeClipboard() { a.clipPaused.Add(-1) }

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
	a.startClipGIFWorker()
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
	if a.clipGIFStop != nil {
		a.clipGIFStop()
		a.clipGIFStop = nil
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
	if a.clipPaused.Load() > 0 || winclip.Sequence() <= a.clipIgnore.Load() {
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
	copiedSeq := winclip.Sequence()
	if a.isIgnoredClipboardSource(snap.Source) {
		slog.Debug("clipboard source ignored by process ignore list", "source", snap.Source)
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
	id, err := a.clip.Record(ctx, it)
	if err != nil {
		slog.Warn("record clipboard", "err", err)
		return
	}
	if it.Kind == cliphist.Image && len(it.PNG) > 0 && id > 0 {
		if !winclip.IsGIFBytes(it.PNG) && len(it.HTML) > 0 {
			if imgURL, fallbackURL, referer, ok := cliphist.ExtractWebGIFCandidateURL(it.HTML); ok {
				a.enqueueClipWebGIF(id, copiedSeq, imgURL, fallbackURL, referer)
			}
		}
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
	select {
	case a.clipOCRCh <- clipOCRJob{id: id, pngBytes: pngBytes}:
	default:
		slog.Debug("clip image OCR queue full, skipping", "id", id)
	}
}

func (a *App) runClipImageOCR(parent context.Context, job clipOCRJob) {
	if a.ocr == nil || a.clip == nil || len(job.pngBytes) == 0 {
		return
	}
	if w, h := imgio.Size(job.pngBytes); w < 16 || h < 16 || int64(w)*int64(h) > 25_000_000 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	// An image copied again keeps the text found the first time.
	if text, err := a.clip.GetText(ctx, job.id); err == nil && text != "" && text != "GIF" {
		return
	}
	img, err := imgio.Decode(job.pngBytes)
	if err != nil {
		slog.Debug("clip image OCR decode skipped", "id", job.id, "err", err)
		return
	}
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

func (a *App) startClipGIFWorker() {
	if a.clipGIFStop != nil {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	ch := make(chan clipWebGIFJob, 8)
	a.clipGIFStop = stop
	a.clipGIFCh = ch
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-ch:
				a.runClipWebGIF(ctx, job)
			}
		}
	}()
}

func (a *App) enqueueClipWebGIF(id int64, copiedSeq uint32, imgURL, fallbackURL, referer string) {
	if a.clip == nil || a.clipGIFCh == nil || id <= 0 || imgURL == "" {
		return
	}
	inFlight := &clipGIFInFlight{seq: copiedSeq, done: make(chan struct{})}
	a.clipGIFMu.Lock()
	a.clipGIFActive = inFlight
	a.clipGIFMu.Unlock()
	select {
	case a.clipGIFCh <- clipWebGIFJob{
		id:          id,
		copiedSeq:   copiedSeq,
		imgURL:      imgURL,
		fallbackURL: fallbackURL,
		referer:     referer,
		inFlight:    inFlight,
	}:
	default:
		close(inFlight.done)
		slog.Debug("clip web GIF queue full, skipping", "id", id)
	}
}

func (a *App) runClipWebGIF(parent context.Context, job clipWebGIFJob) {
	var fetchedGIF []byte
	if job.inFlight != nil {
		defer func() {
			job.inFlight.gif = fetchedGIF
			close(job.inFlight.done)
		}()
	}
	if a.clip == nil || job.id <= 0 || job.imgURL == "" {
		return
	}
	client, err := netx.Client(netx.System)
	if err != nil {
		slog.Debug("clip web GIF http client failed", "err", err)
		return
	}
	fetchCtx, fetchCancel := context.WithTimeout(parent, 10*time.Second)
	raw, err := cliphist.FetchAnimatedGIF(fetchCtx, client, job.imgURL, job.fallbackURL, job.referer)
	fetchCancel()
	if err != nil {
		slog.Debug("clip web GIF fetch skipped", "id", job.id, "url", job.imgURL, "err", err)
		return
	}
	fetchedGIF = raw
	saveCtx, saveCancel := context.WithTimeout(parent, 5*time.Second)
	finalID, err := a.clip.UpgradeToGIF(saveCtx, job.id, raw)
	saveCancel()
	if err != nil {
		slog.Warn("clip web GIF store upgrade failed", "id", job.id, "err", err)
		return
	}
	if finalID <= 0 {
		return
	}

	// If the user hasn't copied anything else since copying from the browser, also upgrade the
	// live Windows clipboard from the browser's static 1-frame bitmap to the real animated GIF.
	a.clipWriteMu.Lock()
	if a.clipPaused.Load() == 0 && winclip.Sequence() == job.copiedSeq {
		if items, err := winclip.GIFClipboardItems(raw, ""); err == nil && len(items) > 0 {
			a.pauseClipboard()
			wctx, wcancel := context.WithTimeout(parent, 2*time.Second)
			if err := winclip.Write(wctx, items, winclip.WriteOptions{}); err == nil {
				a.ownClipboardChange()
			}
			wcancel()
			a.resumeClipboard()
		}
	}
	a.clipWriteMu.Unlock()

	slog.Debug("clip web GIF upgraded", "id", job.id, "finalID", finalID, "bytes", len(raw))
	ui.Post(func() {
		if a.workspace != nil {
			a.workspace.RefreshClipboard()
		}
	})
}

// waitInFlightWebGIF waits for an in-flight background web-GIF fetch matching clipboard sequence
// seq. It returns matched=true when seq corresponds to the tracked browser copy (even if the fetch
// completed with nil because the image wasn't an animated GIF).
func (a *App) waitInFlightWebGIF(ctx context.Context, seq uint32) (gif []byte, matched bool) {
	a.clipGIFMu.Lock()
	active := a.clipGIFActive
	a.clipGIFMu.Unlock()
	if active == nil || active.seq != seq {
		return nil, false
	}
	select {
	case <-active.done:
		return active.gif, true
	default:
	}
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tipTimer := time.AfterFunc(300*time.Millisecond, func() {
		toast.Show(i18n.Tr("正在获取动图…"), cursorAnchor())
	})
	defer tipTimer.Stop()
	select {
	case <-active.done:
		return active.gif, true
	case <-waitCtx.Done():
		return nil, true
	}
}

// resolveWebGIFForPin resolves a browser-copied CF_HTML payload to animated GIF bytes when F3
// PinFromClipboard runs before the background clipboard watcher finishes (or when clipboard
// history is disabled).
func (a *App) resolveWebGIFForPin(ctx context.Context, rawHTML []byte) []byte {
	imgURL, fallbackURL, referer, ok := cliphist.ExtractWebGIFCandidateURL(rawHTML)
	if !ok {
		return nil
	}
	if gif, matched := a.waitInFlightWebGIF(ctx, winclip.Sequence()); matched {
		return gif
	}
	client, err := netx.Client(netx.System)
	if err != nil {
		return nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tipTimer := time.AfterFunc(300*time.Millisecond, func() {
		toast.Show(i18n.Tr("正在获取动图…"), cursorAnchor())
	})
	defer tipTimer.Stop()
	raw, err := cliphist.FetchAnimatedGIF(fetchCtx, client, imgURL, fallbackURL, referer)
	if err != nil {
		return nil
	}
	return raw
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

func isValidWindow(hwnd win.HWND) bool {
	if hwnd == 0 {
		return false
	}
	r, _, _ := winapi.IsWindow.Call(uintptr(hwnd))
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
			a.clipWriteMu.Lock()
			a.pauseClipboard()
			err = winclip.Write(ctx, formats, winclip.WriteOptions{})
			if err == nil {
				a.ownClipboardChange()
			}
			a.resumeClipboard()
			a.clipWriteMu.Unlock()
			if err != nil {
				return err
			}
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
