package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"time"


	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/winclip"
)

const ocrTimeout = 30 * time.Second

// screenshotOCR lets the user pick a region and recognises its text. Silent
// mode copies the text straight to the clipboard and confirms with a toast;
// otherwise a popup centred on the region's screen shows it. Runs on its
// own goroutine.
// prepareDesktopForCapture immediately hides any open SnipGlyph Workspace or
// popup menu and flushes DWM composition so screen captures never include our own UI.
func (a *App) prepareDesktopForCapture(hideWorkspace bool) {
	changedUI := false
	ui.Do(func() {
		if widget.IsMenuOpen() {
			widget.DismissActiveMenu()
			changedUI = true
		}
		if a.workspace != nil && a.workspace.ActuallyVisible() {
			if hideWorkspace {
				a.workspace.HideImmediate()
				changedUI = true
			} else {
				a.workspace.FinishFadeImmediate()
			}
		}
	})
	if changedUI {
		host.DwmFlush()
		time.Sleep(18 * time.Millisecond)
		host.DwmFlush()
	}
}

func (a *App) screenshotOCR(act Action, silent bool) {
	a.screenshotOCREx(act, silent, false)
}

func (a *App) screenshotOCREx(act Action, silent, hideWorkspace bool) {
	if !a.busy.CompareAndSwap(false, true) {
		return // one screenshot at a time; a second hotkey press is ignored
	}
	defer a.busy.Store(false)

	if a.floatBall != nil {
		a.floatBall.SetCaptureActive(true)
		defer a.floatBall.SetCaptureActive(false)
	}
	if !hideWorkspace {
		ui.Do(func() {
			if a.workspace != nil {
				a.workspace.SetCaptureActive(true)
			}
		})
		defer ui.Post(func() {
			if a.workspace != nil {
				a.workspace.SetCaptureActive(false)
			}
		})
	}
	a.prepareDesktopForCapture(hideWorkspace)

	// Load the engine while the user is still dragging.
	a.ocr.Warm()
	ctx := ui.Context()
	shot, err := capture.Select(ctx)
	tr := i18n.Current()
	switch {
	case errors.Is(err, capture.ErrCanceled), errors.Is(err, capture.ErrBusy), errors.Is(err, context.Canceled):
		return
	case err != nil:
		slog.Error("capture", "err", err)
		a.tray.Warn(act.String(), fmt.Sprintf(tr.CaptureFailed, err.Error()))
		return
	}
	b := shot.Bounds
	img := ocr.Image{Width: b.Dx(), Height: b.Dy(), Pix: shot.Pix}
	anchor := image.Rect(b.Left, b.Top, b.Right, b.Bottom)

	translating := act == ScreenshotTranslate
	kind := history.OCR
	if translating {
		kind = history.Screenshot
	}
	var s *session
	if !silent {
		ui.Do(func() {
			s, err = a.newSession("SnipGlyph · "+act.String(), anchor, kind)
			if err == nil {
				s.popup.SetSourceBusy(i18n.Current().OCRRecognizing)
			}
		})
		if err != nil {
			slog.Error("open popup", "err", err)
			a.tray.Warn(act.String(), fmt.Sprintf(i18n.Current().OpenPopupFailed, err.Error()))
			return
		}
	}

	began := time.Now()
	rctx, cancel := context.WithTimeout(ctx, ocrTimeout)
	res, err := a.ocr.Recognize(rctx, img)
	cancel()
	slog.Info("ocr done", "size", fmt.Sprintf("%dx%d", b.Dx(), b.Dy()), "lines", len(res.Lines), "took", time.Since(began).Round(time.Millisecond), "err", err)
	text := res.Text()
	tr = i18n.Current()

	if silent {
		// A toast on the selection's screen, not a system notification:
		// lighter, and it does not pile up in the notification centre.
		switch {
		case err != nil:
			toast.Show(fmt.Sprintf(tr.OCRFailed, formatOCRError(err)), anchor)
		case text == "":
			toast.Show(tr.OCRNoText, anchor)
		default:
			wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err = winclip.SetText(wctx, text, winclip.WriteOptions{})
			cancel()
			if err != nil {
				toast.Show(fmt.Sprintf(tr.CopyToClipFailed, err.Error()), anchor)
				return
			}
			ui.Do(func() { a.remember(&record{kind: kind}, text, "", "") })
			toast.Show(tr.CopiedLines(len(res.Lines)), anchor)
		}
		return
	}

	ui.Do(func() {
		cur := i18n.Current()
		switch {
		case err != nil:
			s.popup.SetSourceError(fmt.Sprintf(cur.OCRFailed, formatOCRError(err)))
		case text == "":
			s.popup.SetSourceError(cur.OCRNoText)
		default:
			s.popup.SetSource(text)
			a.remember(s.rec, text, "", "")
			if translating {
				a.translate(s, text, a.defaultEngine)
			}
		}
	})
}
