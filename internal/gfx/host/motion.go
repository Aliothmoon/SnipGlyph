//go:build windows

package host

import (
	"SnipGlyph/internal/winapi"
	"math"
	"time"
	"unsafe"
)

var (
	procGetLayeredWindowAttributes = winapi.User32.NewProc("GetLayeredWindowAttributes")
)

const (
	gwlExStyle  = ^uintptr(19) // -20 (GWL_EXSTYLE)
	wsExLayered = 0x00080000
	lwaAlpha    = 0x00000002

	defaultFadeShowDur = 180 * time.Millisecond
	defaultFadeHideDur = 140 * time.Millisecond
)

type fadeGoal uint8

const (
	fadeNone fadeGoal = iota
	fadeShow
	fadeHide
	fadeClose
)

// windowFade drives interruptible whole-window hardware alpha fades on a
// DirectComposition + Mica HWND by temporarily adding WS_EX_LAYERED and
// stepping LWA_ALPHA on the VSync compositor clock. Because DWM multiplies the
// Mica backdrop, border, shadow, and swapchain together as one node, there is
// zero empty-frame flash and rapid toggles smoothly reverse from curAlpha.
type windowFade struct {
	active      bool
	goal        fadeGoal
	fromAlpha   uint8
	curAlpha    uint8
	started     bool
	startAt     time.Time
	dur         time.Duration
	ownsLayered bool
	ownsTrans   bool
	onDone      func()
	onStep      func(progress float32, entering bool)
}

// FadeAlpha returns the window's current opacity byte (0..255).
func (w *Window) FadeAlpha() uint8 {
	if w == nil || w.closed {
		return 0
	}
	if w.fade.active || w.fade.ownsLayered {
		return w.fade.curAlpha
	}
	if w.visible {
		return 255
	}
	return 0
}

// FadeShow smoothly fades the whole window (Mica + shadow + content) into view
// using EaseOutCubic over 180ms, seamlessly reversing from the current opacity
// if called mid-fade-out. Returns false only if layered alpha is unavailable.
func (w *Window) FadeShow(activate, reducedMotion bool) bool {
	return w.FadeShowCustom(activate, reducedMotion, defaultFadeShowDur, nil)
}

// FadeShowCustom is FadeShow with a custom duration and optional per-frame hook.
func (w *Window) FadeShowCustom(activate, reducedMotion bool, fullDur time.Duration, onStep func(progress float32, entering bool)) bool {
	if w == nil || w.closed {
		return false
	}
	cancelIdleGPUSuspend()
	if w.Minimized() {
		// Un-minimize via SW_RESTORE so Windows restores exact pre-minimize bounds
		// with its native taskbar fly-up animation instead of staying iconic at (-32000,-32000).
		w.cancelFadeToSolid()
		w.restoreTransitionsAfterFade()
		w.visible = true
		w.minimized = false
		winapi.ShowWindow.
			Call(w.hwnd, swRestore)
		w.RenderNow()
		if activate && !w.cfg.NoActivate {
			ForceForeground(w.hwnd)
		}
		if onStep != nil {
			onStep(1, true)
		}
		return true
	}
	if reducedMotion || fullDur <= 0 {
		w.Show(activate)
		if onStep != nil {
			onStep(1, true)
		}
		return true
	}

	// If already visible and not fading, just bring forward without re-fading.
	if w.visible && !w.minimized && !w.fade.active {
		if activate && !w.cfg.NoActivate {
			ForceForeground(w.hwnd)
		}
		return true
	}
	// If already fading in toward 255, keep the active curve uninterrupted.
	if w.fade.active && w.fade.goal == fadeShow {
		if activate && !w.cfg.NoActivate {
			ForceForeground(w.hwnd)
		}
		return true
	}

	wasVisible := w.visible && !w.minimized
	from := uint8(0)
	if wasVisible {
		if w.fade.active || w.fade.ownsLayered {
			from = w.fade.curAlpha
		} else {
			from = 255
		}
	}

	// Suppress competing native DWM show/hide transitions while we fade.
	w.suppressTransitionsForFade()
	if !w.beginLayered(from) {
		w.restoreTransitionsAfterFade()
		w.Show(activate)
		return false
	}

	if !wasVisible {
		w.visible = true
		w.minimized = false
		w.RenderNow()
		winapi.
			// Reveal at alpha=0 (completely invisible) BEFORE activating so there is
			// zero blank-box flash while DWM prepares the Mica backdrop.
			ShowWindow.
			Call(w.hwnd, swShowNoActivate)
	}
	if activate && !w.cfg.NoActivate {
		ForceForeground(w.hwnd)
	}

	rem := float64(255-from) / 255.0
	dur := time.Duration(math.Round(float64(fullDur) * rem))
	if dur < 16*time.Millisecond {
		dur = 16 * time.Millisecond
	}
	w.fade.active = true
	w.fade.goal = fadeShow
	w.fade.fromAlpha = from
	w.fade.curAlpha = from
	w.fade.started = false
	w.fade.dur = dur
	w.fade.onDone = nil
	w.fade.onStep = onStep
	requestAnyFrame()
	return true
}

// FadeHide smoothly dissolves the entire window to alpha=0 over 140ms (EaseInQuad)
// and then hides the HWND. Calling FadeShow mid-flight reverses smoothly in place.
func (w *Window) FadeHide(reducedMotion bool) {
	w.FadeHideCustom(reducedMotion, defaultFadeHideDur, nil, nil)
}

// FadeHideCustom is FadeHide with custom duration, step hook, and completion hook.
func (w *Window) FadeHideCustom(reducedMotion bool, fullDur time.Duration, onStep func(progress float32, entering bool), onDone func()) {
	w.startLeaveFade(fadeHide, reducedMotion, fullDur, onStep, onDone)
}

// FadeClose smoothly dissolves the entire window to alpha=0 and then closes it.
func (w *Window) FadeClose(reducedMotion bool, onDone func()) {
	w.startLeaveFade(fadeClose, reducedMotion, defaultFadeHideDur, nil, onDone)
}

// Leaving reports whether the window is fading out to hide or close.
func (w *Window) Leaving() bool {
	return w != nil && w.fade.active && (w.fade.goal == fadeHide || w.fade.goal == fadeClose)
}

func (w *Window) startLeaveFade(goal fadeGoal, reducedMotion bool, fullDur time.Duration, onStep func(progress float32, entering bool), onDone func()) {
	if w == nil || w.closed {
		if onDone != nil {
			onDone()
		}
		return
	}
	if !w.visible || w.Minimized() {
		if goal == fadeClose {
			w.Close()
		} else if goal == fadeHide {
			w.Hide()
		}
		if onDone != nil {
			onDone()
		}
		return
	}
	if reducedMotion || fullDur <= 0 {
		if goal == fadeClose {
			w.Close()
		} else {
			w.suppressTransitionsForFade()
			w.Hide()
			w.restoreTransitionsAfterFade()
		}
		if onDone != nil {
			onDone()
		}
		return
	}
	// Already leaving toward the same goal: preserve current smooth trajectory.
	if w.fade.active && w.fade.goal == goal {
		if onDone != nil {
			w.fade.onDone = onDone
		}
		return
	}

	from := uint8(255)
	if w.fade.active || w.fade.ownsLayered {
		from = w.fade.curAlpha
	}
	if from == 0 {
		w.finishFade(goal, onDone)
		return
	}

	w.suppressTransitionsForFade()
	if !w.beginLayered(from) {
		w.restoreTransitionsAfterFade()
		if goal == fadeClose {
			w.Close()
		} else {
			w.Hide()
		}
		if onDone != nil {
			onDone()
		}
		return
	}

	rem := float64(from) / 255.0
	dur := time.Duration(math.Round(float64(fullDur) * rem))
	if dur < 16*time.Millisecond {
		dur = 16 * time.Millisecond
	}
	w.fade.active = true
	w.fade.goal = goal
	w.fade.fromAlpha = from
	w.fade.curAlpha = from
	w.fade.started = false
	w.fade.dur = dur
	w.fade.onDone = onDone
	w.fade.onStep = onStep
	requestAnyFrame()
}

// stepFade advances the active fade by one VSync tick. Returns true while active.
func (w *Window) stepFade(now time.Time) bool {
	if !w.fade.active || w.closed {
		return false
	}
	if !w.fade.started {
		w.fade.started = true
		w.fade.startAt = now
	}
	elapsed := now.Sub(w.fade.startAt)
	if elapsed < 0 {
		elapsed = 0
	}
	t := float32(1)
	if w.fade.dur > 0 {
		t = float32(elapsed) / float32(w.fade.dur)
		if t > 1 {
			t = 1
		}
	}

	var alpha uint8
	switch w.fade.goal {
	case fadeShow:
		// Cubic ease-out: fast responsive launch, silky deceleration into full clarity.
		inv := 1 - t
		eased := 1 - inv*inv*inv
		val := float32(w.fade.fromAlpha) + float32(255-w.fade.fromAlpha)*eased
		alpha = uint8(math.Round(float64(val)))
		if w.fade.onStep != nil {
			w.fade.onStep(eased, true)
		}
	case fadeHide, fadeClose:
		// Quadratic ease-in: brisk, clean exit without dragging tail.
		eased := 1 - t*t
		val := float32(w.fade.fromAlpha) * eased
		alpha = uint8(math.Round(float64(val)))
		if w.fade.onStep != nil {
			w.fade.onStep(1-eased, false)
		}
	}

	if alpha != w.fade.curAlpha {
		if !w.applyLayeredAlpha(alpha) {
			w.finishFade(w.fade.goal, w.fade.onDone)
			return false
		}
		w.fade.curAlpha = alpha
	}

	if t >= 1 {
		w.finishFade(w.fade.goal, w.fade.onDone)
		return false
	}
	return true
}

func (w *Window) finishFade(goal fadeGoal, onDone func()) {
	w.fade.active = false
	w.fade.goal = fadeNone
	w.fade.onDone = nil
	w.fade.onStep = nil

	switch goal {
	case fadeShow:
		w.fade.curAlpha = 255
		w.endLayered()
		w.restoreTransitionsAfterFade()
	case fadeHide:
		w.fade.curAlpha = 0
		w.visible = false
		w.animating = false
		// Hide while DWM transitions are still suppressed so Windows does not
		// play a competing close animation on the already-transparent window.
		hideWindow(w.hwnd)
		w.endLayered()
		w.restoreTransitionsAfterFade()
		scheduleIdleGPUSuspend()
	case fadeClose:
		w.fade.curAlpha = 0
		w.Close()
	}
	if onDone != nil {
		onDone()
	}
}

// CancelFadeToSolid immediately completes any active fade-in to 100% solid non-layered state.
func (w *Window) CancelFadeToSolid() {
	w.cancelFadeToSolid()
}

func (w *Window) cancelFadeToSolid() {
	w.fade.active = false
	w.fade.goal = fadeNone
	w.fade.onDone = nil
	w.fade.onStep = nil
	w.fade.curAlpha = 255
	w.endLayered()
	w.restoreTransitionsAfterFade()
}

func (w *Window) cancelFadeForHide() {
	w.fade.active = false
	w.fade.goal = fadeNone
	w.fade.onDone = nil
	w.fade.onStep = nil
	w.fade.curAlpha = 0
	w.endLayered()
	w.restoreTransitionsAfterFade()
}

func (w *Window) suppressTransitionsForFade() {
	if !w.cfg.DisableTransitions && !w.fade.ownsTrans {
		SetTransitionsDisabled(w.hwnd, true)
		w.fade.ownsTrans = true
	}
}

func (w *Window) restoreTransitionsAfterFade() {
	if w.fade.ownsTrans {
		if !w.cfg.DisableTransitions && !w.closed && w.hwnd != 0 {
			SetTransitionsDisabled(w.hwnd, false)
		}
		w.fade.ownsTrans = false
	}
}

func (w *Window) beginLayered(initialAlpha uint8) bool {
	if w.hwnd == 0 {
		return false
	}
	if !w.fade.ownsLayered {
		ex, _, _ := winapi.GetWindowLongPtrW.Call(w.hwnd, gwlExStyle)
		if ex&wsExLayered == 0 {
			winapi.SetWindowLongPtrW.
				Call(w.hwnd, gwlExStyle, ex|wsExLayered)
			w.fade.ownsLayered = true
		} else {
			// Respect external owner if WS_EX_LAYERED was already present.
			var cur uint8
			var flags uint32
			r1, _, _ := procGetLayeredWindowAttributes.Call(w.hwnd, 0, uintptr(unsafe.Pointer(&cur)), uintptr(unsafe.Pointer(&flags)))
			if r1 != 0 && flags&lwaAlpha != 0 && cur > 0 && cur < initialAlpha {
				initialAlpha = cur
			}
		}
	}
	if !w.applyLayeredAlpha(initialAlpha) {
		w.endLayered()
		return false
	}
	w.fade.curAlpha = initialAlpha
	return true
}

func (w *Window) applyLayeredAlpha(alpha uint8) bool {
	if w.hwnd == 0 {
		return false
	}
	r1, _, _ := winapi.SetLayeredWindowAttributes.Call(w.hwnd, 0, uintptr(alpha), lwaAlpha)
	return r1 != 0
}

func (w *Window) endLayered() {
	if !w.fade.ownsLayered || w.closed || w.hwnd == 0 {
		w.fade.ownsLayered = false
		return
	}
	winapi.SetLayeredWindowAttributes.
		Call(w.hwnd, 0, 255, lwaAlpha)
	ex, _, _ := winapi.GetWindowLongPtrW.Call(w.hwnd, gwlExStyle)
	if ex&wsExLayered != 0 {
		winapi.SetWindowLongPtrW.
			Call(w.hwnd, gwlExStyle, ex&^wsExLayered)
	}
	w.fade.ownsLayered = false
}
