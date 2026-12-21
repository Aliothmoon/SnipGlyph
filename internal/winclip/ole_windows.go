//go:build windows

package winclip

import (
	"context"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
	"golang.org/x/sys/windows"
)

const (
	wmRenderFormat  = 0x0305
	smtoAbortIfHung = 0x0002
	dvAspectContent = 1
	tymedHGlobal    = 1
	pmRemove        = 0x0001

	clipbrdECantOpen = 0x800401D0

	// IDataObject vtable slots verified against Windows SDK 10.0.26100.0 objidl.h.
	dataObjSlotRelease = 2
	dataObjSlotGetData = 3

	oleReadTimeout   = 3 * time.Second
	oleBusyBudget    = 1500 * time.Millisecond
	oleSpinDuration  = 30 * time.Millisecond
	olePumpInterval  = 250 * time.Millisecond
	renderTimeoutMs  = 150
	maxLostRestores  = 2
	bgRestoreRounds  = 40
	bgRestoreGap     = 50 * time.Millisecond
)

// formatEtc matches Windows FORMATETC on amd64 (32 bytes).
type formatEtc struct {
	CfFormat uint16
	_        [6]byte
	Ptd      uintptr
	DwAspect uint32
	Lindex   int32
	Tymed    uint32
	_        uint32
}

// stgMedium matches Windows STGMEDIUM on amd64 (24 bytes).
type stgMedium struct {
	Tymed          uint32
	_              uint32
	Handle         uintptr
	PUnkForRelease uintptr
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	PtX     int32
	PtY     int32
}

type oleReq struct {
	reply chan oleResp
}

type oleResp struct {
	text string
	ok   bool
}

var (
	oleOnce   sync.Once
	oleReqCh  chan oleReq
	oleReady  atomic.Bool

	lostRestores atomic.Int32
)

// WarmUpOLE starts the resident STA OLE clipboard thread early so the first clipboard read
// does not pay thread creation + OleInitialize latency while racing clipboard managers.
func WarmUpOLE() {
	oleOnce.Do(func() {
		ch := make(chan oleReq, 4)
		oleReqCh = ch
		go runOLEReader(ch)
	})
}

func runOLEReader(ch <-chan oleReq) {
	runtime.LockOSThread()
	// Keep thread pinned for lifetime of process; never UnlockOSThread after OleInitialize.
	hr, _, _ := winapi.OleInitialize.Call(0)
	if int32(hr) < 0 {
		slog.Debug("OleInitialize failed", "hr", uint32(hr))
		return
	}
	oleReady.Store(true)
	defer winapi.OleUninitialize.Call()

	ticker := time.NewTicker(olePumpInterval)
	defer ticker.Stop()

	for {
		select {
		case req, ok := <-ch:
			if !ok {
				return
			}
			text, got := readTextViaOLEOnSTA()
			req.reply <- oleResp{text: text, ok: got}
			pumpSTAMessages()
		case <-ticker.C:
			pumpSTAMessages()
		}
	}
}

func pumpSTAMessages() {
	var msg winMsg
	for {
		r, _, _ := winapi.PeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmRemove)
		if r == 0 {
			return
		}
		winapi.TranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		winapi.DispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

// CoaxOwnerToRender sends WM_RENDERFORMAT(CF_UNICODETEXT) to the clipboard owner without
// holding the clipboard lock. This resolves the ~1s standoff with delayed-rendering apps
// whose WM_RENDERFORMAT handler calls OpenClipboard.
func CoaxOwnerToRender() {
	owner, _, _ := procGetClipboardOwner.Call()
	if owner == 0 {
		return
	}
	var ignored uintptr
	winapi.SendMessageTimeoutW.Call(
		owner,
		wmRenderFormat,
		CFUnicodeText,
		0,
		smtoAbortIfHung,
		renderTimeoutMs,
		uintptr(unsafe.Pointer(&ignored)),
	)
}

// ReadTextOLE reads CF_UNICODETEXT through OleGetClipboard -> IDataObject::GetData on the
// resident STA thread so the global Win32 clipboard lock is not held during delayed rendering.
func ReadTextOLE() (string, bool) {
	WarmUpOLE()
	if oleReqCh == nil {
		return "", false
	}
	reply := make(chan oleResp, 1)
	select {
	case oleReqCh <- oleReq{reply: reply}:
	case <-time.After(200 * time.Millisecond):
		return "", false
	}
	select {
	case resp := <-reply:
		return resp.text, resp.ok
	case <-time.After(oleReadTimeout):
		return "", false
	}
}

func readTextViaOLEOnSTA() (string, bool) {
	dataObj := acquireOLEClipboardObject()
	if dataObj == nil {
		return "", false
	}
	defer com.Call(dataObj, dataObjSlotRelease)

	fe := formatEtc{
		CfFormat: CFUnicodeText,
		DwAspect: dvAspectContent,
		Lindex:   -1,
		Tymed:    tymedHGlobal,
	}
	var med stgMedium
	hr := com.Call(dataObj, dataObjSlotGetData, uintptr(unsafe.Pointer(&fe)), uintptr(unsafe.Pointer(&med)))
	if int32(hr) < 0 || med.Handle == 0 {
		return "", false
	}
	defer winapi.ReleaseStgMedium.Call(uintptr(unsafe.Pointer(&med)))

	data, err := globalBytes(med.Handle)
	if err != nil || len(data) < 2 {
		return "", false
	}
	return utf16Text(data), true
}

func acquireOLEClipboardObject() unsafe.Pointer {
	started := time.Now()
	for {
		var obj unsafe.Pointer
		hr, _, _ := winapi.OleGetClipboard.Call(uintptr(unsafe.Pointer(&obj)))
		if int32(hr) >= 0 && obj != nil {
			return obj
		}
		if uint32(hr) != clipbrdECantOpen {
			return nil
		}
		if time.Since(started) >= oleBusyBudget {
			return nil
		}
		if time.Since(started) < oleSpinDuration {
			runtime.Gosched()
		} else {
			time.Sleep(2 * time.Millisecond)
		}
	}
}

// HTML reads the "HTML Format" (CF_HTML) fragment from an already-open clipboard.
func (c *Clipboard) HTML() string {
	ensureRichFormats()
	if cfHTMLFormat == 0 {
		return ""
	}
	data, err := c.Data(cfHTMLFormat)
	if err != nil || len(data) == 0 || len(data) > 4*1024*1024 {
		return ""
	}
	raw := string(data)
	if i := strings.IndexByte(raw, 0); i >= 0 {
		raw = raw[:i]
	}
	return extractCFHTMLFragment(raw)
}

// OpenFast opens the clipboard with dense spin retries before jittered sleeps, reducing
// lock-contention latency against desktop clipboard managers.
func OpenFast(ctx context.Context) (*Clipboard, error) {
	runtime.LockOSThread()
	cls, _ := windows.UTF16PtrFromString("STATIC")
	const hwndMessage = ^uintptr(2) // HWND_MESSAGE (-3)
	hwnd, _, err := winapi.CreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
	if hwnd == 0 {
		runtime.UnlockOSThread()
		return nil, err
	}
	c := &Clipboard{hwnd}
	for attempt := 0; ; attempt++ {
		if ok, _, _ := procOpenClipboard.Call(hwnd); ok != 0 {
			return c, nil
		}
		if ctx.Err() != nil {
			winapi.DestroyWindow.Call(hwnd)
			runtime.UnlockOSThread()
			return nil, ErrBusy
		}
		if attempt < 40 {
			runtime.Gosched()
		} else {
			// Jitter 1..3ms to drift out of lockstep with fixed-interval clipboard managers.
			gap := time.Duration(1+(attempt%3)) * time.Millisecond
			select {
			case <-ctx.Done():
				winapi.DestroyWindow.Call(hwnd)
				runtime.UnlockOSThread()
				return nil, ErrBusy
			case <-time.After(gap):
			}
		}
	}
}

// FallbackStoodDown reports whether clipboard-based selection fallback has automatically stood
// down after consecutive failed restores to protect the user's clipboard.
func FallbackStoodDown() bool {
	return lostRestores.Load() >= maxLostRestores
}

// ResetFallbackStandDown resets the lost-restore circuit breaker (e.g. when re-enabling).
func ResetFallbackStandDown() {
	lostRestores.Store(0)
}

// ReadResultAndRestore reads the newly copied text (and optional CF_HTML) via OLE first,
// then restores saved formats under a content-checked lock. If inline restore is contended,
// it hands off to a background retry goroutine and trips the circuit breaker after repeated loss.
func ReadResultAndRestore(ctx context.Context, saved []Item) (text string, html string, ok bool) {
	CoaxOwnerToRender()

	if t, got := ReadTextOLE(); got {
		// Best-effort single-shot CF_HTML peek without blocking.
		hctx, hcancel := context.WithTimeout(ctx, 20*time.Millisecond)
		if c, err := OpenFast(hctx); err == nil {
			html = c.HTML()
			c.Close()
		}
		hcancel()
		restoreSavedWithRetry(saved, t, true)
		return t, html, true
	}

	// Fallback to Win32 single-lock read + restore.
	rctx, rcancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer rcancel()
	c, err := OpenFast(rctx)
	if err != nil {
		restoreSavedInBackground(saved, "", false)
		return "", "", false
	}
	t, _ := c.Text()
	html = c.HTML()
	if len(saved) > 0 {
		c.Empty()
		for _, it := range saved {
			_ = c.Set(it.Format, it.Data)
		}
		c.excludeFromHistory()
	}
	c.Close()
	lostRestores.Store(0)
	return t, html, t != ""
}

func restoreSavedWithRetry(saved []Item, provoked string, checkContent bool) {
	if len(saved) == 0 {
		return
	}
	if done := tryRestoreOnce(saved, provoked, checkContent, 150*time.Millisecond); done {
		return
	}
	restoreSavedInBackground(saved, provoked, checkContent)
}

func tryRestoreOnce(saved []Item, provoked string, checkContent bool, budget time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	c, err := OpenFast(ctx)
	if err != nil {
		return false
	}
	defer c.Close()

	// Compare content rather than sequence number: clipboard managers echo changes and bump seq.
	if checkContent && provoked != "" {
		if cur, err := c.Text(); err == nil && cur != "" && cur != provoked {
			// User copied something else meanwhile; do not clobber their choice.
			lostRestores.Store(0)
			return true
		}
	}

	c.Empty()
	for _, it := range saved {
		_ = c.Set(it.Format, it.Data)
	}
	c.excludeFromHistory()
	lostRestores.Store(0)
	return true
}

func restoreSavedInBackground(saved []Item, provoked string, checkContent bool) {
	if len(saved) == 0 {
		return
	}
	cloned := make([]Item, len(saved))
	for i, it := range saved {
		cloned[i] = Item{Format: it.Format, Data: append([]byte(nil), it.Data...)}
	}
	go func() {
		for range bgRestoreRounds {
			time.Sleep(bgRestoreGap)
			if tryRestoreOnce(cloned, provoked, checkContent, 80*time.Millisecond) {
				return
			}
		}
		lost := lostRestores.Add(1)
		slog.Warn("clipboard restore gave up in background", "consecutive_losses", lost)
	}()
}
