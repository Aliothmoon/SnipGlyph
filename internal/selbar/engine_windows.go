//go:build windows

package selbar

import (
	"context"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/input"
	"SnipGlyph/internal/winclip"
)

const (
	minInteriorProbeDistSq = int64(16 * 16)
	ctrlCBudgetAuto        = 60 * time.Millisecond
	ctrlCBudgetUser        = 80 * time.Millisecond
	responseSpinWindow     = 30 * time.Millisecond
	modifierReleaseBudget  = 150 * time.Millisecond
)

// ClipboardHooks allows the host application to pause clipboard-history recording around
// synthetic clipboard fallback copies so selection capture never pollutes history.
type ClipboardHooks struct {
	Pause   func()
	Resume  func(modified bool)
}

// Engine runs the tiered selection capture pipeline on the capture MTA thread.
type Engine struct {
	uia              *uiaClient
	rules            *CompiledRules
	clipboardEnabled bool
	clipHooks        ClipboardHooks
}

// NewEngine creates a capture Engine, warming up both UIA and the resident OLE STA clipboard thread.
func NewEngine(clipHooks ClipboardHooks) *Engine {
	winclip.WarmUpOLE()
	uia, err := newUIAClient()
	if err != nil {
		slog.Warn("UIA unavailable for selection bar; degrading to clipboard fallback", "err", err)
	}
	return &Engine{
		uia:              uia,
		rules:            &CompiledRules{},
		clipboardEnabled: true,
		clipHooks:        clipHooks,
	}
}

// Close releases the thread-bound UIA COM object.
func (e *Engine) Close() {
	if e != nil && e.uia != nil {
		e.uia.close()
	}
}

// SetClipboardEnabled toggles clipboard fallback.
func (e *Engine) SetClipboardEnabled(enabled bool) {
	e.clipboardEnabled = enabled
	if enabled {
		winclip.ResetFallbackStandDown()
	}
}

// SetCompiledRules swaps the active compiled ruleset.
func (e *Engine) SetCompiledRules(rules *CompiledRules) {
	if rules == nil {
		rules = &CompiledRules{}
	}
	e.rules = rules
}

// Capture executes the tiered capture strategy for trigger.
// When triggeredByUser is true (manual hotkey), gesture heuristics and app suppression are bypassed.
func (e *Engine) Capture(trigger Trigger, triggeredByUser bool) (Selection, bool) {
	fgHWND := ForegroundWindow()
	if fgHWND == 0 {
		return Selection{}, false
	}
	if !triggeredByUser && (IsCurrentProcessWindow(fgHWND) || IsCurrentProcessWindow(trigger.HWND)) {
		return Selection{}, false
	}

	process := ProcessName(fgHWND)
	isIBeam := IsCursorIBeam(trigger.DownCursor) || IsCursorIBeam(trigger.UpCursor)

	pointHWND := WindowFromPoint(trigger.MouseEnd)
	startHWND := WindowFromPoint(trigger.MouseStart)
	dragOvershot := trigger.Kind == TriggerDrag && pointHWND != 0 && !SameRootWindow(pointHWND, fgHWND)

	fgSnap := SnapshotWindow(fgHWND, process)
	snapOther := func(h uintptr) *WindowSnapshot {
		if h == 0 || h == fgHWND {
			return nil
		}
		s := SnapshotWindow(h, "")
		return &s
	}
	trigSnap := snapOther(trigger.HWND)
	pointSnap := snapOther(pointHWND)
	startSnap := pointSnap
	if startHWND != pointHWND {
		startSnap = snapOther(startHWND)
	}
	effectivePointSnap := pointSnap
	if dragOvershot {
		effectivePointSnap = startSnap
	}

	profile := e.rules.ResolveProfile(fgSnap, trigSnap, effectivePointSnap, startSnap, effectivePointSnap)

	if !triggeredByUser && !isIBeam {
		if IsDesktopOrTaskbarWindow(fgHWND) ||
			(startHWND != 0 && IsDesktopOrTaskbarWindow(startHWND)) ||
			(!dragOvershot && pointHWND != 0 && IsDesktopOrTaskbarWindow(pointHWND)) ||
			(trigger.HWND != 0 && IsDesktopOrTaskbarWindow(trigger.HWND)) {
			return Selection{}, false
		}
		if profile.SuppressNonIB {
			return Selection{}, false
		}
		if !profile.ClientInsets.IsZero() {
			if !IsPointInsideClientInsets(fgHWND, trigger.MouseStart, profile.ClientInsets) ||
				(trigger.Kind != TriggerDrag && !IsPointInsideClientInsets(fgHWND, trigger.MouseEnd, profile.ClientInsets)) {
				return Selection{}, false
			}
		}
	}

	if !triggeredByUser && profile.IsTriggerDisabled(trigger.Kind) {
		return Selection{}, false
	}
	if !triggeredByUser && profile.Mode == CaptureModeDisabled {
		return Selection{}, false
	}

	// Website exclusion check (automatic triggers only, when active window is a browser).
	browserURL := ""
	if !triggeredByUser && len(e.rules.WebsitePatterns()) > 0 {
		isBrowser := profile.IsBrowser || IsBrowserWindowHeuristic(fgHWND, process)
		if isBrowser && e.uia != nil {
			browserURL = e.uia.activeBrowserURL(fgHWND, process, profile.AddressBarIDs, profile.IsBrowser)
		}
		if isBrowser && e.rules.IsWebsiteExcluded(browserURL, fgSnap.Title, profile.TitleSuffixes) {
			return Selection{}, false
		}
	}

	base := Selection{
		MouseStart:  trigger.MouseStart,
		MouseEnd:    trigger.MouseEnd,
		Process:     process,
		HWND:        fgHWND,
		WindowTitle: fgSnap.Title,
		BrowserURL:  browserURL,
		TriggerKind: trigger.Kind,
		PreferPlace: profile.PreferPlace,
		Profile:     profile,
	}

	// Fast path: Hold gesture (paste into editable input).
	if trigger.Kind == TriggerHold {
		isEd, viaUIA := e.resolveEditability(fgHWND, trigger, pointHWND, process, profile, isIBeam)
		if !isEd {
			return Selection{}, false
		}
		sel := base
		sel.PosLevel = trigger.FallbackPosLevel
		sel.IsEditable = true
		if viaUIA {
			sel.Method = CaptureUIAutomation
		} else {
			sel.Method = CaptureClipboard
		}
		return sel, true
	}

	// Tier 0 (uia_skip): auto-copy terminal listener before UIA.
	autoCopyEligible := profile.AutoCopyMs > 0 &&
		!triggeredByUser &&
		SameRootWindow(trigger.HWND, fgHWND) &&
		trigger.ClipboardSequence != 0 &&
		profile.Mode != CaptureModePureUIA &&
		(e.clipboardEnabled || profile.Mode == CaptureModeAggressive)

	if profile.UiaSkip && autoCopyEligible {
		if text, ok := readAutoCopy(trigger, profile.AutoCopyMs); ok {
			isEd, _ := e.resolveEditability(fgHWND, trigger, pointHWND, process, profile, isIBeam)
			sel := base
			sel.Text = text
			sel.IsEditable = isEd
			sel.Method = CaptureAutoCopy
			sel.PosLevel = trigger.FallbackPosLevel
			return sel, true
		}
	}

	// Tier 1: UI Automation.
	cursorInFG := pointHWND != 0 && SameRootWindow(pointHWND, fgHWND)
	var attempt uiaAttempt
	if !profile.UiaSkip && e.uia != nil {
		uiaPt := trigger.MouseEnd
		if dragOvershot {
			uiaPt = trigger.MouseStart
		}
		if triggeredByUser {
			attempt = e.uia.captureForHotkey(uiaPt, cursorInFG)
		} else {
			attempt = e.uia.capture(uiaPt)
		}
	}

	editableResolved := false
	editableCached := false
	resolveEd := func() bool {
		if editableResolved {
			return editableCached
		}
		editableResolved = true
		if profile.Editable == EditablePolicyNever {
			editableCached = false
		} else if triggeredByUser && attempt.focusedEditable != nil {
			if *attempt.focusedEditable {
				editableCached = true
			} else {
				editableCached = !profile.IsBrowser && IsWindowEditable(fgHWND)
			}
		} else {
			editableCached, _ = e.resolveEditability(fgHWND, trigger, pointHWND, process, profile, isIBeam)
		}
		return editableCached
	}

	if attempt.outcome != nil {
		sel := base
		sel.Text = attempt.outcome.text
		sel.Method = CaptureUIAutomation
		sel.IsEditable = attempt.outcome.isEditable
		sel.PosLevel = PosSelFull
		sel.StartTop = Point{X: attempt.outcome.firstRect.Left, Y: attempt.outcome.firstRect.Top}
		sel.StartBottom = Point{X: attempt.outcome.firstRect.Left, Y: attempt.outcome.firstRect.Bottom}
		sel.EndTop = Point{X: attempt.outcome.lastRect.Right, Y: attempt.outcome.lastRect.Top}
		sel.EndBottom = Point{X: attempt.outcome.lastRect.Right, Y: attempt.outcome.lastRect.Bottom}
		return sel, true
	}

	if attempt.textOnly != "" {
		sel := base
		sel.Text = attempt.textOnly
		sel.Method = CaptureUIAutomation
		sel.IsEditable = resolveEd()
		sel.PosLevel = trigger.FallbackPosLevel
		return sel, true
	}

	// Tier 0 (after UIA miss): auto-copy terminals (e.g. Windows Terminal copyOnSelect / TUI OSC 52).
	if !profile.UiaSkip && autoCopyEligible {
		if text, ok := readAutoCopy(trigger, profile.AutoCopyMs); ok {
			sel := base
			sel.Text = text
			sel.Method = CaptureAutoCopy
			sel.IsEditable = resolveEd()
			sel.PosLevel = trigger.FallbackPosLevel
			return sel, true
		}
	}

	// Tier 2: Gated non-destructive clipboard fallback.
	allowSynth := false
	if profile.AllowCtrlC {
		switch profile.Mode {
		case CaptureModePureUIA:
			allowSynth = false
		case CaptureModeAggressive:
			allowSynth = !winclip.FallbackStoodDown()
		default:
			allowSynth = e.clipboardEnabled && shouldAttemptClipboard(trigger, attempt.controlType, attempt.hasControlType, triggeredByUser, profile.SuppressNonIB, profile.CursorExempt, profile.IsBrowser)
		}
	}

	// Mid-drag I-Beam or drag-interior UIA Text/Edit probe when mouse drifted off text on release.
	if !allowSynth &&
		profile.AllowCtrlC &&
		!profile.SuppressNonIB &&
		profile.Mode != CaptureModePureUIA &&
		profile.Mode != CaptureModeDisabled &&
		e.clipboardEnabled &&
		!winclip.FallbackStoodDown() &&
		trigger.Kind == TriggerDrag &&
		trigger.MouseStart.DistanceSq(trigger.MouseEnd) >= minInteriorProbeDistSq &&
		IsArrowOrHandCursor(trigger.UpCursor) &&
		!IsDesktopOrTaskbarWindow(fgHWND) &&
		(trigger.HWND == 0 || !IsDesktopOrTaskbarWindow(trigger.HWND)) {

		startSameRoot := startHWND != 0 && SameRootWindow(startHWND, fgHWND)
		var startCT int32
		hasStartCT := false
		if startSameRoot && !profile.UiaSkip && e.uia != nil {
			startCT, hasStartCT = e.uia.controlTypeAt(trigger.MouseStart)
		}
		if startSameRoot && (!hasStartCT || !isInteractiveDragStart(startCT)) {
			if trigger.SawIBeam {
				allowSynth = true
			} else if !profile.UiaSkip && e.uia != nil {
				for _, pt := range dragInteriorProbePoints(trigger.MouseStart, trigger.MouseEnd) {
					ph := WindowFromPoint(pt)
					if ph == 0 || !SameRootWindow(ph, fgHWND) {
						continue
					}
					if pct, ok := e.uia.controlTypeAt(pt); ok && (pct == ctText || pct == ctEdit) {
						allowSynth = true
						break
					}
				}
			}
		}
	}

	if allowSynth {
		text, html, ok := e.fetchViaClipboard(profile.StagedWriteMs, profile.CopyShortcut, triggeredByUser)
		if ok && strings.TrimSpace(text) != "" {
			sel := base
			sel.Text = text
			sel.HTML = html
			sel.Method = CaptureClipboard
			sel.IsEditable = resolveEd()
			sel.PosLevel = trigger.FallbackPosLevel
			return sel, true
		}
	}

	// Empty double-click or hotkey inside editable input still offers Paste.
	if trigger.Kind == TriggerDoubleClick || triggeredByUser {
		if resolveEd() {
			sel := base
			sel.IsEditable = true
			sel.PosLevel = trigger.FallbackPosLevel
			if profile.UiaSkip {
				sel.Method = CaptureClipboard
			} else {
				sel.Method = CaptureUIAutomation
			}
			return sel, true
		}
		if trigger.Kind == TriggerDoubleClick {
			return Selection{}, false
		}
	}

	// Tier 3: Non-invasive deferred capture (bar opens instantly on I-Beam drag, reads only on action click).
	isControlDrag := attempt.hasControlType && isScrollbarOrControl(attempt.controlType)
	textCursor := isIBeam || (profile.CursorExempt && (!IsStandardNonTextCursor(trigger.DownCursor) || !IsStandardNonTextCursor(trigger.UpCursor)))
	deferredOK := textCursor || triggeredByUser || (trigger.SawIBeam && attempt.hasControlType && attempt.controlType == ctText)

	if profile.AllowDeferred && !allowSynth && deferredOK && !isControlDrag {
		sel := base
		sel.Deferred = true
		sel.Method = CaptureDeferred
		sel.IsEditable = resolveEd()
		sel.PosLevel = trigger.FallbackPosLevel
		return sel, true
	}

	return Selection{}, false
}

func (e *Engine) resolveEditability(
	fgHWND uintptr,
	trigger Trigger,
	pointHWND uintptr,
	process string,
	profile EffectiveProfile,
	isIBeam bool,
) (editable bool, viaUIA bool) {
	switch profile.Editable {
	case EditablePolicyNever:
		return false, false
	case EditablePolicyAlways:
		return true, false
	case EditablePolicyWin32EditOnly:
		return IsWin32EditOnly(pointHWND), false
	case EditablePolicyClientCursors:
		ok := SameRootWindow(pointHWND, fgHWND) &&
			(trigger.HWND == 0 || SameRootWindow(trigger.HWND, fgHWND)) &&
			CursorMatches(trigger.DownCursor, profile.EditableCursors) &&
			CursorMatches(trigger.UpCursor, profile.EditableCursors) &&
			(!profile.ClientAreaOnly || IsClientPoint(pointHWND, trigger.MouseEnd))
		return ok, false
	default:
		if !profile.IsBrowser && (IsWindowEditable(fgHWND) || IsPointWindowEditable(trigger.MouseEnd)) {
			return true, false
		}
		if profile.UiaSkip || e.uia == nil {
			return isIBeam, false
		}
		switch e.uia.pointEditability(trigger.MouseEnd, isIBeam) {
		case EditabilityEditable:
			return true, true
		case EditabilityReadOnly:
			return false, false
		default:
			return isIBeam, false
		}
	}
}

func shouldAttemptClipboard(
	trigger Trigger,
	ct int32,
	hasCT bool,
	triggeredByUser bool,
	suppressNonIB bool,
	cursorExempt bool,
	isBrowser bool,
) bool {
	if winclip.FallbackStoodDown() {
		return false
	}
	if triggeredByUser {
		return true
	}
	if IsCursorIBeam(trigger.DownCursor) || IsCursorIBeam(trigger.UpCursor) {
		return true
	}
	if suppressNonIB || (trigger.HWND != 0 && IsDesktopOrTaskbarWindow(trigger.HWND)) {
		return false
	}
	if !IsArrowOrHandCursor(trigger.UpCursor) {
		return cursorExempt
	}
	if !hasCT {
		return false
	}
	if ct == ctGroup || ct == ctDocument || ct == ctText {
		return true
	}
	return isBrowser && trigger.Kind == TriggerDrag && ct == ctHyperlink
}

func isInteractiveDragStart(ct int32) bool {
	switch ct {
	case ctScrollBar, ctThumb, ctSlider, ctTitleBar, ctTabItem, ctButton, ctSplitButton, ctHeader, ctHeaderItem, ctMenuItem:
		return true
	}
	return false
}

func isScrollbarOrControl(ct int32) bool {
	switch ct {
	case ctScrollBar, ctSlider, ctProgressBar, ctThumb, ctButton, ctHeader, ctHeaderItem, ctTabItem, ctSeparator, ctImage:
		return true
	}
	return false
}

func dragInteriorProbePoints(start, end Point) [3]Point {
	lerp := func(num, den int64) Point {
		return Point{
			X: int32(int64(start.X) + (int64(end.X)-int64(start.X))*num/den),
			Y: int32(int64(start.Y) + (int64(end.Y)-int64(start.Y))*num/den),
		}
	}
	return [3]Point{lerp(1, 2), lerp(1, 3), lerp(2, 3)}
}

func readAutoCopy(trigger Trigger, windowMs int) (string, bool) {
	if windowMs <= 0 || trigger.ClipboardSequence == 0 || trigger.HWND == 0 {
		return "", false
	}
	sourcePID := WindowPID(trigger.HWND)
	sameFG := func() bool {
		fg := ForegroundWindow()
		return fg != 0 && SameRootWindow(fg, trigger.HWND)
	}
	inWindow := func() bool {
		return sameFG() && int(TickCount32()-trigger.ReleaseMs) <= windowMs
	}
	var checkedSeq uint32
	for inWindow() {
		seq := winclip.Sequence()
		if seq != 0 && seq != trigger.ClipboardSequence && seq != checkedSeq {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			c, err := winclip.OpenFast(ctx)
			cancel()
			if err == nil {
				lockedSeq := winclip.Sequence()
				ownerPID := winclip.OwnerProcess()
				if lockedSeq != trigger.ClipboardSequence && lockedSeq != checkedSeq {
					if ownerPID != 0 && sourcePID != 0 && ownerPID != sourcePID {
						c.Close()
						return "", false
					}
					text, _ := c.Text()
					seqAfter := winclip.Sequence()
					c.Close()
					if seqAfter == lockedSeq && inWindow() {
						if strings.TrimSpace(text) != "" {
							return text, true
						}
						checkedSeq = lockedSeq
					}
				} else {
					c.Close()
				}
			}
		}
		time.Sleep(4 * time.Millisecond)
	}
	return "", false
}

func (e *Engine) fetchViaClipboard(stagedWriteMs int, shortcut CopyShortcut, waitModifiers bool) (string, string, bool) {
	return FetchDeferredSelection(stagedWriteMs, shortcut, waitModifiers, e.clipHooks)
}

// FetchDeferredSelection snapshots the clipboard, synthesizes copyShortcut, waits densely for
// a sequence bump, reads via OLE/Win32, and restores the original clipboard without pollution.
func FetchDeferredSelection(stagedWriteMs int, shortcut CopyShortcut, waitModifiers bool, hooks ClipboardHooks) (string, string, bool) {
	if shortcut == CopyShortcutNone {
		return "", "", false
	}
	if waitModifiers {
		input.WaitModifiersBrief(modifierReleaseBudget)
	}

	if hooks.Pause != nil {
		hooks.Pause()
	}
	modified := false
	defer func() {
		if hooks.Resume != nil {
			hooks.Resume(modified)
		}
	}()

	saveCtx, saveCancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	saved, err := winclip.Save(saveCtx)
	saveCancel()
	if err != nil {
		return "", "", false
	}

	before := winclip.Sequence()
	sentAt := time.Now()
	if err := input.SendCopyShortcut(string(shortcut)); err != nil {
		return "", "", false
	}

	budget := ctrlCBudgetAuto
	if waitModifiers {
		budget = ctrlCBudgetUser
	}
	changed := false
	for time.Since(sentAt) < budget {
		if winclip.Sequence() != before {
			changed = true
			break
		}
		if time.Since(sentAt) < responseSpinWindow {
			runtime.Gosched()
		} else {
			time.Sleep(2 * time.Millisecond)
		}
	}
	if !changed {
		// Target did not copy; clipboard was never cleared so no restore needed.
		return "", "", false
	}
	modified = true

	if stagedWriteMs > 0 {
		time.Sleep(time.Duration(stagedWriteMs) * time.Millisecond)
	}

	readCtx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer readCancel()
	text, html, ok := winclip.ReadResultAndRestore(readCtx, saved)
	if !ok || text == "" {
		return "", "", false
	}
	return text, html, true
}

// ---------- Service: Event-Driven Background Consumer ----------

// ServiceCallbacks delivers captured selections and dismiss requests to the UI layer.
type ServiceCallbacks struct {
	OnShow    func(sel Selection, hotkey bool)
	OnDismiss func()
	ClipHooks ClipboardHooks
}

// Service owns the selection hook, gesture detector, and capture engine on a dedicated MTA thread.
type Service struct {
	mu          sync.RWMutex
	cfg         Config
	rules       *CompiledRules
	cb          ServiceCallbacks
	barHWND     atomic.Uintptr
	hotkeyReq   atomic.Bool
	rulesGen    atomic.Uint64
	stopCh      chan struct{}
	doneCh      chan struct{}
	hook        *MouseHook
	running     bool
}

// NewService constructs a stopped selection capture service.
func NewService(cfg Config, rules *CompiledRules, cb ServiceCallbacks) *Service {
	cfg.Normalize()
	if rules == nil {
		rules = &CompiledRules{}
	}
	s := &Service{
		cfg:   cfg,
		rules: rules,
		cb:    cb,
	}
	s.rulesGen.Store(1)
	return s
}

// SetBarHWND publishes the floating toolbar HWND so clicks on the bar itself do not dismiss it.
func (s *Service) SetBarHWND(hwnd uintptr) {
	if s != nil {
		s.barHWND.Store(hwnd)
	}
}

// UpdateConfig hot-reloads configuration and rules, starting or stopping the hook as needed.
func (s *Service) UpdateConfig(cfg Config, rules *CompiledRules) {
	if s == nil {
		return
	}
	cfg.Normalize()
	if rules == nil {
		rules = &CompiledRules{}
	}

	s.mu.Lock()
	s.cfg = cfg
	s.rules = rules
	s.rulesGen.Add(1)
	wantRunning := cfg.Enabled
	isRunning := s.running
	hk := s.hook
	s.mu.Unlock()

	if wantRunning && !isRunning {
		if err := s.Start(); err != nil {
			slog.Warn("start selection service failed", "err", err)
		}
		return
	}
	if !wantRunning && isRunning {
		s.Stop()
		return
	}
	if hk != nil {
		hk.Wake()
	}
}

// TriggerHotkey requests an explicit capture at the current cursor / focus regardless of auto-trigger.
func (s *Service) TriggerHotkey() {
	if s == nil {
		return
	}
	s.mu.RLock()
	running := s.running
	hk := s.hook
	rules := s.rules
	cfg := s.cfg
	cb := s.cb
	s.mu.RUnlock()

	if running && hk != nil {
		s.hotkeyReq.Store(true)
		hk.Wake()
		return
	}
	// One-off capture even when background mouse hook is off.
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		eng := NewEngine(cb.ClipHooks)
		defer eng.Close()
		eng.SetClipboardEnabled(cfg.ClipboardFallback)
		eng.SetCompiledRules(rules)
		if sel, ok := captureAtCursor(eng); ok && cb.OnShow != nil {
			cb.OnShow(sel, true)
		}
	}()
}

// Start installs the selection hook and spawns the dedicated MTA capture thread.
func (s *Service) Start() error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	hk, err := StartMouseHook()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	s.hook = hk
	s.stopCh = stopCh
	s.doneCh = doneCh
	s.running = true
	s.mu.Unlock()

	go s.runLoop(hk, stopCh, doneCh)
	return nil
}

// Stop uninstalls the hook and waits for the capture thread to exit cleanly.
func (s *Service) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	hk := s.hook
	stopCh := s.stopCh
	doneCh := s.doneCh
	s.hook = nil
	s.running = false
	s.mu.Unlock()

	close(stopCh)
	if hk != nil {
		hk.Wake()
		hk.Stop()
	}
	if doneCh != nil {
		<-doneCh
	}
	SetBarActive(false)
}

func (s *Service) runLoop(hk *MouseHook, stopCh <-chan struct{}, doneCh chan struct{}) {
	defer close(doneCh)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	engine := NewEngine(s.cb.ClipHooks)
	defer engine.Close()

	detector := NewGestureDetector(DoubleClickTimeMs())
	var (
		lastGen        uint64
		lastClipEnable bool
		barShownAt     uint32
		hasBarShownAt  bool
	)

	syncSettings := func() Config {
		s.mu.RLock()
		cfg := s.cfg
		rules := s.rules
		gen := s.rulesGen.Load()
		s.mu.RUnlock()
		if gen != lastGen {
			engine.SetCompiledRules(rules)
			lastGen = gen
		}
		if cfg.ClipboardFallback != lastClipEnable {
			engine.SetClipboardEnabled(cfg.ClipboardFallback)
			lastClipEnable = cfg.ClipboardFallback
		}
		return cfg
	}

	events := hk.Events()
	var holdTimer *time.Timer
	stopTimer := func() {
		if holdTimer != nil {
			if !holdTimer.Stop() {
				select {
				case <-holdTimer.C:
				default:
				}
			}
			holdTimer = nil
		}
	}
	defer stopTimer()

	for {
		cfg := syncSettings()

		if s.hotkeyReq.Swap(false) {
			if sel, ok := captureAtCursor(engine); ok && s.cb.OnShow != nil {
				barShownAt = TickCount32()
				hasBarShownAt = true
				s.cb.OnShow(sel, true)
			}
		}

		if cfg.HoldTrigger {
			out := detector.Tick(TickCount32(), uint32(cfg.HoldDelayMs))
			if out.Action == GestureTrigger && out.Trigger.Kind == TriggerHold && SelectionAllowed() {
				if sel, ok := engine.Capture(out.Trigger, false); ok && s.cb.OnShow != nil {
					barShownAt = TickCount32()
					hasBarShownAt = true
					s.cb.OnShow(sel, false)
				}
			}
		}

		var holdCh <-chan time.Time
		stopTimer()
		if cfg.HoldTrigger {
			if rem, armed := detector.HoldRemainingMs(TickCount32(), uint32(cfg.HoldDelayMs)); armed {
				if rem == 0 {
					rem = 1
				}
				holdTimer = time.NewTimer(time.Duration(rem) * time.Millisecond)
				holdCh = holdTimer.C
			}
		}

		var raw RawMouseEvent
		select {
		case <-stopCh:
			return
		case <-holdCh:
			continue
		case ev, ok := <-events:
			if !ok {
				return
			}
			raw = ev
		}

		if raw.Kind == EventWake {
			continue
		}

		barHWND := s.barHWND.Load()
		onBar := (barHWND != 0 && (raw.HWND == barHWND || raw.RootHWND == barHWND)) ||
			IsCurrentProcessOverlayWindow(raw.HWND) ||
			IsCurrentProcessOverlayWindow(raw.RootHWND)

		out := detector.OnEvent(raw)
		switch out.Action {
		case GestureDismiss:
			if onBar {
				continue
			}
			if raw.HWND != 0 && raw.Kind == EventLeftDown {
				WakeChromiumUIA(raw.HWND)
			}
			if hasBarShownAt && IsStaleEvent(raw.TimeMs, barShownAt) {
				continue
			}
			hasBarShownAt = false
			if s.cb.OnDismiss != nil {
				s.cb.OnDismiss()
			}
		case GestureTrigger:
			if !cfg.AutoTrigger || !SelectionAllowed() {
				continue
			}
			sel, ok := engine.Capture(out.Trigger, false)
			if !ok {
				continue
			}
			barShownAt = TickCount32()
			hasBarShownAt = true
			if s.cb.OnShow != nil {
				s.cb.OnShow(sel, false)
			}
		}
	}
}

func captureAtCursor(engine *Engine) (Selection, bool) {
	pt := CursorPos()
	fg := ForegroundWindow()
	if fg != 0 {
		WakeChromiumUIA(fg)
	}
	trig := Trigger{
		Kind:             TriggerDrag,
		MouseStart:       pt,
		MouseEnd:         pt,
		FallbackPosLevel: PosMouseSingle,
		HWND:             fg,
	}
	return engine.Capture(trig, true)
}
