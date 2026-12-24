//go:build windows

// Package ui implements SnipGlyph's pure-Go GPU-accelerated Fluent/Mica windows
// and system tray on top of Direct3D 11, DirectComposition, Direct2D, and DirectWrite.
package ui

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/shellexec"
	"SnipGlyph/internal/winclip"
)

// Init initializes the single UI thread, GPU pipeline, and message loop.
func Init() error { return host.Init() }

// Shutdown releases GPU resources after Run exits.
func Shutdown() { host.Shutdown() }

// Run pumps the Win32 UI message loop until Exit is called.
func Run() { host.Run() }

// Exit terminates the UI message loop cleanly from any goroutine.
func Exit(code int) { host.Exit(code) }

// Context returns a context canceled when Exit is called.
func Context() context.Context { return host.Context() }

// Do runs f synchronously on the UI thread (directly if already on it).
//
//go:noinline
func Do(f func()) { host.Do(f) }

// Post schedules f asynchronously on the UI thread.
//
//go:noinline
func Post(f func()) { host.Post(f) }

// SignalExisting wakes an already-running SnipGlyph instance and brings its main window forward.
func SignalExisting() bool { return host.SignalExistingInstance() }

// OnShowExisting registers a UI-thread handler when a second launch requests the main window.
func OnShowExisting(f func()) { host.OnShowExisting(f) }

// ApplyAppearance updates the live theme, backdrop, accent, and animation mode.
func ApplyAppearance(a config.Appearance) {
	theme.Configure(theme.Settings{
		Theme:      theme.Mode(a.Theme),
		Backdrop:   theme.Backdrop(a.Backdrop),
		Accent:     theme.AccentMode(a.Accent),
		Animations: theme.AnimationMode(a.Animations),
	})
}

// Rect is an integer pixel rectangle (X, Y, Width, Height) for window placement.
type Rect struct {
	X, Y, Width, Height int
}

// centerIn places a w x h window in the center of work, shrinking if needed.
func centerIn(work image.Rectangle, w, h int) Rect {
	w = min(w, work.Dx())
	h = min(h, work.Dy())
	return Rect{
		X:      work.Min.X + (work.Dx()-w)/2,
		Y:      work.Min.Y + (work.Dy()-h)/2,
		Width:  w,
		Height: h,
	}
}

// resizeAround resizes b to w x h keeping its center, clamped inside work.
func resizeAround(b Rect, w, h int, work image.Rectangle) Rect {
	w = min(w, work.Dx())
	h = min(h, work.Dy())
	x := b.X + (b.Width-w)/2
	y := b.Y + (b.Height-h)/2
	x = max(work.Min.X, min(x, work.Max.X-w))
	y = max(work.Min.Y, min(y, work.Max.Y-h))
	return Rect{X: x, Y: y, Width: w, Height: h}
}

// growDown resizes b to w x h keeping its top edge, clamped inside work.
func growDown(b Rect, w, h int, work image.Rectangle) Rect {
	w = min(w, work.Dx())
	h = min(h, work.Dy())
	x := b.X + (b.Width-w)/2
	x = max(work.Min.X, min(x, work.Max.X-w))
	y := max(work.Min.Y, min(b.Y, work.Max.Y-h))
	return Rect{X: x, Y: y, Width: w, Height: h}
}

func lf(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// ago formats a brief relative timestamp for clipboard items.
func ago(t, now time.Time) string {
	tr := i18n.Current()
	d := now.Sub(t)
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	switch {
	case d < time.Minute:
		return tr.AgoJustNow
	case d < time.Hour:
		return fmt.Sprintf(tr.AgoMinutes, int(d/time.Minute))
	case y1 == y2 && m1 == m2 && d1 == d2:
		return t.Format("15:04")
	case isSameDay(now.AddDate(0, 0, -1), y1, m1, d1):
		return fmt.Sprintf(tr.AgoYesterday, t.Format("15:04"))
	case y1 == y2:
		return t.Format("01-02 15:04")
	}
	return t.Format("2006-01-02 15:04")
}

// shortTime formats a translation history entry timestamp.
func isSameDay(ref time.Time, y int, m time.Month, d int) bool {
	ry, rm, rd := ref.Date()
	return ry == y && rm == m && rd == d
}

func shortTime(t, now time.Time) string {
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	switch {
	case y1 == y2 && m1 == m2 && d1 == d2:
		return t.Format("15:04")
	case y1 == y2:
		return t.Format("01-02 15:04")
	}
	return t.Format("2006-01-02 15:04")
}

func copyTextAsync(text string, onDone func(err error)) {
	winclip.SetTextAsync(text, winclip.WriteOptions{}, func(err error) {
		if onDone != nil {
			Post(func() { onDone(err) })
		}
	})
}

// clipboardText reads the clipboard; tests swap it so they leave the user's clipboard alone.
var clipboardText = winclip.Text

// pasteTextAsync reads the clipboard's text away from the UI thread and hands it to onDone on
// the UI thread, "" when the clipboard holds none.
func pasteTextAsync(onDone func(s string)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		s, _ := clipboardText(ctx)
		Post(func() { onDone(s) })
	}()
}

// flashButton shows msg on btn for a moment, then puts back its label while alive holds. UI thread.
func flashButton(btn *widget.Button, timer **time.Timer, msg string, label func() string, alive func() bool, invalidate func()) {
	btn.Text = msg
	if *timer != nil {
		(*timer).Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(1600*time.Millisecond, func() {
		Post(func() {
			// A later flash owns the button now if the timer was replaced: one that fired
			// before Stop could catch it must not cut that one short.
			if *timer != t || !alive() {
				return
			}
			*timer = nil
			btn.Text = label()
			invalidate()
		})
	})
	*timer = t
	invalidate()
}

func openURL(u string) { shellexec.Start(u, "", "") }
