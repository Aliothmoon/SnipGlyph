package selbar

const (
	minDragDistancePx      int32  = 8
	maxDragDurationMs      uint32 = 8000
	doubleClickMaxDistPx   int32  = 3
	windowMoveTolerancePx  int32  = 2
	minDragDistanceSq      int64  = int64(minDragDistancePx) * int64(minDragDistancePx)
	doubleClickMaxDistSq   int64  = int64(doubleClickMaxDistPx) * int64(doubleClickMaxDistPx)
)

// MouseEventKind identifies raw events pushed from the low-level hook into the gesture state machine.
type MouseEventKind uint8

const (
	EventLeftDown MouseEventKind = iota + 1
	EventLeftUp
	EventMove
	EventWheel
	EventOtherDown
	EventKeyDown
	EventWake
)

// RawMouseEvent is an eager snapshot captured inside the low-level hook callback.
type RawMouseEvent struct {
	Kind              MouseEventKind
	Point             Point
	TimeMs            uint32 // MSLLHOOKSTRUCT.time (wraps every ~49.7 days)
	Shift             bool
	Ctrl              bool
	Alt               bool
	HWND              uintptr // WindowFromPoint, falling back to foreground window
	RootHWND          uintptr // GA_ROOT top-level window of HWND
	WindowRect        Rect
	ForegroundHWND    uintptr
	ForegroundRect    Rect
	Cursor            uintptr // CURSORINFO.hCursor
	SawIBeam          bool    // Observed IDC_IBEAM at any point during the left drag
	ClipboardSequence uint32  // GetClipboardSequenceNumber() sampled right on LeftUp
}

// Trigger represents a recognized selection or hold gesture ready for text capture.
type Trigger struct {
	Kind              TriggerKind
	MouseStart        Point
	MouseEnd          Point
	FallbackPosLevel  PosLevel
	HWND              uintptr
	DownCursor        uintptr
	UpCursor          uintptr
	SawIBeam          bool
	ReleaseMs         uint32
	ClipboardSequence uint32
}

// GestureAction is the output of GestureDetector.OnEvent / Tick.
type GestureAction uint8

const (
	GestureNone GestureAction = iota
	GestureDismiss
	GestureTrigger
)

// GestureOutput pairs an action with an optional Trigger payload.
type GestureOutput struct {
	Action  GestureAction
	Trigger Trigger
}

// GestureDetector is a pure, Win32-free state machine recognizing Drag, Double/Triple-click,
// Shift-click, and stationary Hold gestures.
type GestureDetector struct {
	doubleClickMs uint32

	lastDownTime   uint32
	lastDownPos    Point
	lastUpTime     uint32
	lastUpPos      Point
	prevUpPos      Point
	lastHWND       uintptr
	lastRootHWND   uintptr
	lastWinRect    Rect
	lastFgHWND     uintptr
	lastFgRect     Rect
	lastClickQuick bool
	downCursor     uintptr

	buttonDown   bool
	holdFired    bool
	holdTravelSq int64
}

// NewGestureDetector constructs a GestureDetector with the system double-click threshold.
func NewGestureDetector(doubleClickMs uint32) *GestureDetector {
	if doubleClickMs == 0 {
		doubleClickMs = 500
	}
	return &GestureDetector{doubleClickMs: doubleClickMs}
}

// OnEvent advances the state machine for one snapshotted hook event.
func (d *GestureDetector) OnEvent(ev RawMouseEvent) GestureOutput {
	switch ev.Kind {
	case EventLeftDown:
		d.lastDownTime = ev.TimeMs
		d.lastDownPos = ev.Point
		d.lastHWND = ev.HWND
		d.lastRootHWND = ev.RootHWND
		d.lastWinRect = ev.WindowRect
		d.lastFgHWND = ev.ForegroundHWND
		d.lastFgRect = ev.ForegroundRect
		d.downCursor = ev.Cursor
		d.buttonDown = true
		d.holdFired = false
		d.holdTravelSq = 0
		return GestureOutput{Action: GestureDismiss}

	case EventLeftUp:
		d.buttonDown = false
		kind, ok := d.classifyRelease(ev)
		d.prevUpPos = d.lastUpPos
		d.lastUpTime = ev.TimeMs
		d.lastUpPos = ev.Point
		if !ok {
			return GestureOutput{Action: GestureNone}
		}
		return GestureOutput{
			Action:  GestureTrigger,
			Trigger: d.buildTrigger(kind, ev),
		}

	case EventWheel, EventOtherDown:
		d.buttonDown = false
		d.holdFired = false
		return GestureOutput{Action: GestureDismiss}

	case EventMove:
		if d.buttonDown {
			dist := ev.Point.DistanceSq(d.lastDownPos)
			if dist > d.holdTravelSq {
				d.holdTravelSq = dist
			}
		}
		return GestureOutput{Action: GestureNone}

	case EventKeyDown:
		return GestureOutput{Action: GestureDismiss}

	default:
		return GestureOutput{Action: GestureNone}
	}
}

// HoldRemainingMs returns remaining milliseconds until a stationary press triggers Hold.
func (d *GestureDetector) HoldRemainingMs(nowMs, holdMs uint32) (uint32, bool) {
	if !d.buttonDown || d.holdFired || holdMs == 0 {
		return 0, false
	}
	if d.holdTravelSq >= minDragDistanceSq {
		return 0, false
	}
	held := nowMs - d.lastDownTime // uint32 wrap-safe subtraction
	if held >= holdMs {
		return 0, true
	}
	return holdMs - held, true
}

// Tick evaluates time-based stationary Hold recognition. Fires at most once per press.
func (d *GestureDetector) Tick(nowMs, holdMs uint32) GestureOutput {
	if !d.buttonDown || d.holdFired || holdMs == 0 {
		return GestureOutput{Action: GestureNone}
	}
	if d.holdTravelSq >= minDragDistanceSq {
		return GestureOutput{Action: GestureNone}
	}
	if nowMs-d.lastDownTime < holdMs {
		return GestureOutput{Action: GestureNone}
	}
	d.holdFired = true
	return GestureOutput{
		Action: GestureTrigger,
		Trigger: Trigger{
			Kind:             TriggerHold,
			MouseStart:       d.lastDownPos,
			MouseEnd:         d.lastDownPos,
			FallbackPosLevel: PosMouseSingle,
			HWND:             d.lastHWND,
			DownCursor:       d.downCursor,
			UpCursor:         d.downCursor,
		},
	}
}

func (d *GestureDetector) classifyRelease(ev RawMouseEvent) (TriggerKind, bool) {
	if d.holdFired {
		d.lastClickQuick = false
		return "", false
	}
	heldMs := ev.TimeMs - d.lastDownTime
	thisQuick := heldMs <= d.doubleClickMs
	travelSq := ev.Point.DistanceSq(d.lastDownPos)

	var (
		kind TriggerKind
		ok   bool
	)
	if heldMs <= maxDragDurationMs {
		if travelSq >= minDragDistanceSq {
			if d.dragWindowAllowed(ev) {
				kind, ok = TriggerDrag, true
			}
		} else if d.lastClickQuick && thisQuick &&
			travelSq <= doubleClickMaxDistSq &&
			ev.Point.DistanceSq(d.lastUpPos) <= doubleClickMaxDistSq &&
			(d.lastDownTime-d.lastUpTime) <= d.doubleClickMs {
			if d.sameUnmovedWindow(ev) {
				kind, ok = TriggerDoubleClick, true
			}
		}
	}

	if !ok && ev.Shift && !ev.Ctrl && !ev.Alt {
		kind, ok = TriggerShiftClick, true
	}

	// Keep lastClickQuick armed so a third quick click (line selection) re-triggers cleanly.
	d.lastClickQuick = thisQuick
	return kind, ok
}

func (d *GestureDetector) sameUnmovedWindow(ev RawMouseEvent) bool {
	return ev.HWND != 0 &&
		ev.HWND == d.lastHWND &&
		!ev.WindowRect.MovedBeyond(d.lastWinRect, windowMoveTolerancePx)
}

func (d *GestureDetector) dragWindowAllowed(ev RawMouseEvent) bool {
	if d.sameUnmovedWindow(ev) {
		return true
	}
	sameUnmovedFG := ev.ForegroundHWND != 0 &&
		ev.ForegroundHWND == d.lastFgHWND &&
		!ev.ForegroundRect.MovedBeyond(d.lastFgRect, windowMoveTolerancePx)
	if !sameUnmovedFG {
		return false
	}
	sameRoot := ev.RootHWND != 0 && ev.RootHWND == d.lastRootHWND
	overshotFromFG := d.lastHWND != 0 && d.lastRootHWND != 0 && d.lastRootHWND == d.lastFgHWND
	return sameRoot || overshotFromFG
}

func (d *GestureDetector) buildTrigger(kind TriggerKind, ev RawMouseEvent) Trigger {
	var start, end Point
	var posLevel PosLevel
	switch kind {
	case TriggerDrag:
		start, end, posLevel = d.lastDownPos, d.lastUpPos, PosMouseDual
	case TriggerDoubleClick:
		start, end, posLevel = d.lastUpPos, d.lastUpPos, PosMouseSingle
	case TriggerShiftClick:
		start, end, posLevel = d.prevUpPos, d.lastUpPos, PosMouseDual
	default:
		start, end, posLevel = d.lastDownPos, d.lastDownPos, PosMouseSingle
	}
	hwnd := ev.HWND
	if kind == TriggerDrag {
		hwnd = d.lastHWND
	}
	return Trigger{
		Kind:              kind,
		MouseStart:        start,
		MouseEnd:          end,
		FallbackPosLevel:  posLevel,
		HWND:              hwnd,
		DownCursor:        d.downCursor,
		UpCursor:          ev.Cursor,
		SawIBeam:          kind == TriggerDrag && ev.SawIBeam,
		ReleaseMs:         ev.TimeMs,
		ClipboardSequence: ev.ClipboardSequence,
	}
}

// IsStaleEvent returns true when eventTimeMs occurred before barShownAtMs, using
// wrap-safe signed 32-bit modular difference to survive the 49.7-day tick rollover.
func IsStaleEvent(eventTimeMs, barShownAtMs uint32) bool {
	return int32(eventTimeMs-barShownAtMs) < 0
}
