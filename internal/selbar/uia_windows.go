//go:build windows

package selbar

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
	"golang.org/x/sys/windows"
)

// UIA COM vtable slots verified against Windows SDK 10.0.26100.0 UIAutomationClient.h.
const (
	uiaSlotRelease = 2

	// IUIAutomationVtbl
	uiaElemFromHandle       = 6
	uiaElemFromPoint        = 7
	uiaGetFocusedElem       = 8
	uiaGetControlViewWalker = 14
	uiaCreatePropCond       = 23

	// IUIAutomationElementVtbl
	elemFindFirst         = 5
	elemFindAll           = 6
	elemGetCurrPropVal    = 10
	elemGetCurrPatternAs  = 14
	elemGetCurrPattern    = 16
	elemGetCurrCtrlType   = 21
	elemGetCurrName       = 23
	elemGetCurrAutoID     = 29
	elemGetCurrClassName  = 30
	elemGetCurrFramework  = 40
	elemGetCurrBoundRect  = 43

	// IUIAutomationTreeWalkerVtbl
	walkerGetParent = 3

	// IUIAutomationElementArrayVtbl / IUIAutomationTextRangeArrayVtbl
	arrGetLength  = 3
	arrGetElement = 4

	// IUIAutomationTextPatternVtbl
	tpRangeFromPoint   = 3
	tpGetSelection     = 5
	tpGetDocumentRange = 7

	// IUIAutomationTextRangeVtbl
	trGetAttributeValue     = 9
	trGetBoundingRectangles = 10
	trGetText               = 12

	// IUIAutomationValuePatternVtbl
	vpGetCurrentValue      = 4
	vpGetCurrentIsReadOnly = 5

	// IUIAutomationLegacyIAccessiblePatternVtbl
	lpGetCurrentValue = 8
)

// UIA Pattern, Property, Attribute, TreeScope and ControlType constants (UIAutomationClient.h).
const (
	uiaTextPatternID              = 10014
	uiaTextPattern2ID             = 10024
	uiaValuePatternID             = 10002
	uiaLegacyIAccessiblePatternID = 10018

	uiaControlTypePropertyID            = 30003
	uiaNamePropertyID                   = 30005
	uiaAutomationIDPropertyID           = 30011
	uiaHelpTextPropertyID               = 30013
	uiaIsSelectionActivePropertyID      = 30034
	uiaValueValuePropertyID             = 30045
	uiaLegacyIAccessibleValuePropertyID = 30093

	uiaIsReadOnlyAttributeID = 40015

	treeScopeChildren    = 2
	treeScopeDescendants = 4

	ctButton      = 50000
	ctCheckBox    = 50002
	ctComboBox    = 50003
	ctEdit        = 50004
	ctHyperlink   = 50005
	ctImage       = 50006
	ctListItem    = 50007
	ctList        = 50008
	ctMenu        = 50009
	ctMenuBar     = 50010
	ctMenuItem    = 50011
	ctProgressBar = 50012
	ctRadioButton = 50013
	ctScrollBar   = 50014
	ctSlider      = 50015
	ctStatusBar   = 50017
	ctTab         = 50018
	ctTabItem     = 50019
	ctText        = 50020
	ctToolBar     = 50021
	ctTree        = 50023
	ctTreeItem    = 50024
	ctCustom      = 50025
	ctGroup       = 50026
	ctThumb       = 50027
	ctDataGrid    = 50028
	ctDataItem    = 50029
	ctDocument    = 50030
	ctSplitButton = 50031
	ctWindow      = 50032
	ctPane        = 50033
	ctHeader      = 50034
	ctHeaderItem  = 50035
	ctTable       = 50036
	ctTitleBar    = 50037
	ctSeparator   = 50038

	vtI4   = 3
	vtBSTR = 8
	vtBool = 11

	maxAncestorWalk         = 10
	maxWebAncestorWalk      = 24
	maxEditableAncestorWalk = 16

	minLineRectWidth  = 1.0
	maxLineRectHeight = 100.0
)

var (
	oleaut32DLL             = windows.NewLazySystemDLL("oleaut32.dll")
	procSysAllocString      = oleaut32DLL.NewProc("SysAllocString")
	procSysStringLen        = oleaut32DLL.NewProc("SysStringLen")
	procSysFreeString       = oleaut32DLL.NewProc("SysFreeString")
	procVariantClear        = oleaut32DLL.NewProc("VariantClear")
	procSafeArrayGetLBound  = oleaut32DLL.NewProc("SafeArrayGetLBound")
	procSafeArrayGetUBound  = oleaut32DLL.NewProc("SafeArrayGetUBound")
	procSafeArrayAccessData = oleaut32DLL.NewProc("SafeArrayAccessData")
	procSafeArrayUnaccess   = oleaut32DLL.NewProc("SafeArrayUnaccessData")
	procSafeArrayDestroy    = oleaut32DLL.NewProc("SafeArrayDestroy")

	clsidCUIAutomation                    = mustGUID("{ff48dba4-60ef-4201-aa87-54103eef594e}")
	iidIUIAutomation                      = mustGUID("{30cbe57d-d9d0-452a-ab13-7ac5ac4825ee}")
	iidIUIAutomationTextPattern           = mustGUID("{32eba289-3583-42c9-9c59-3b6d9a1e9b6a}")
	iidIUIAutomationValuePattern          = mustGUID("{a94cd8b1-0844-4cd6-9d2d-640537ab39e9}")
	iidIUIAutomationLegacyIAccessiblePat  = mustGUID("{828055ad-355b-4435-86d5-3b51c14a9b1b}")
)

// variant matches Windows VARIANT on amd64 (24 bytes).
type variant struct {
	VT       uint16
	Reserved [3]uint16
	Val      uint64
	Pad      uint64
}

func (v *variant) clear() {
	procVariantClear.Call(uintptr(unsafe.Pointer(v)))
}

func (v *variant) asBool() (bool, bool) {
	if v.VT != vtBool {
		return false, false
	}
	return int16(v.Val) != 0, true
}

func (v *variant) asString() (string, bool) {
	if v.VT != vtBSTR || v.Val == 0 {
		return "", false
	}
	b := *(**uint16)(unsafe.Pointer(&v.Val))
	n, _, _ := procSysStringLen.Call(uintptr(unsafe.Pointer(b)))
	return windows.UTF16ToString(unsafe.Slice(b, n)), true
}

func makeVariantI4(val int32) variant {
	return variant{VT: vtI4, Val: uint64(uint32(val))}
}

func makeVariantBSTR(s string) variant {
	u, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return variant{}
	}
	b, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(u)))
	return variant{VT: vtBSTR, Val: uint64(b)}
}

func releaseCOM(ptr unsafe.Pointer) {
	if ptr != nil {
		com.Call(ptr, uiaSlotRelease)
	}
}

func hrFailed(hr uintptr) bool {
	return int32(hr) < 0
}

func takeBSTR(b *uint16) string {
	if b == nil {
		return ""
	}
	n, _, _ := procSysStringLen.Call(uintptr(unsafe.Pointer(b)))
	s := windows.UTF16ToString(unsafe.Slice(b, n))
	procSysFreeString.Call(uintptr(unsafe.Pointer(b)))
	return s
}

// PointEditability is the tri-state verdict from UIA editability probing.
type PointEditability uint8

const (
	EditabilityOpaque PointEditability = iota
	EditabilityEditable
	EditabilityReadOnly
)

type uiaOutcome struct {
	text       string
	isEditable bool
	firstRect  Rect
	lastRect   Rect
}

type uiaAttempt struct {
	controlType     int32
	hasControlType  bool
	outcome         *uiaOutcome
	textOnly        string
	focusedEditable *bool
}

type rangeReadKind uint8

const (
	rangeNothing rangeReadKind = iota
	rangeNoPattern
	rangeTextOnly
	rangeLocated
)

type patternProbe struct {
	kind          rangeReadKind
	outcome       *uiaOutcome
	textOnly      string
	rangeEditable *bool
}

// uiaClient owns an IUIAutomation COM object bound to the capture MTA thread.
type uiaClient struct {
	obj unsafe.Pointer
}

func newUIAClient() (*uiaClient, error) {
	// Ensure COM MTA is initialized on this OS thread (ignore RPC_E_CHANGED_MODE if already initialized).
	_ = windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	var obj unsafe.Pointer
	hr, _, _ := winapi.CoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)),
		0,
		windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidIUIAutomation)),
		uintptr(unsafe.Pointer(&obj)),
	)
	if hrFailed(hr) || obj == nil {
		return nil, fmt.Errorf("CoCreateInstance(CUIAutomation): %#x", uint32(hr))
	}
	cli := &uiaClient{obj: obj}
	cli.warmUp()
	return cli, nil
}

func (u *uiaClient) close() {
	if u != nil && u.obj != nil {
		releaseCOM(u.obj)
		u.obj = nil
	}
}

func (u *uiaClient) warmUp() {
	if focused := u.getFocusedElement(); focused != nil {
		if pat := getTextPattern(focused); pat != nil {
			releaseCOM(pat)
		}
		releaseCOM(focused)
	}
}

func (u *uiaClient) elementFromPoint(pt Point) unsafe.Pointer {
	var elem unsafe.Pointer
	hr := com.Call(u.obj, uiaElemFromPoint, packPoint(pt), uintptr(unsafe.Pointer(&elem)))
	if hrFailed(hr) || elem == nil {
		return nil
	}
	return elem
}

func (u *uiaClient) elementFromHandle(hwnd uintptr) unsafe.Pointer {
	var elem unsafe.Pointer
	hr := com.Call(u.obj, uiaElemFromHandle, hwnd, uintptr(unsafe.Pointer(&elem)))
	if hrFailed(hr) || elem == nil {
		return nil
	}
	return elem
}

func (u *uiaClient) getFocusedElement() unsafe.Pointer {
	var elem unsafe.Pointer
	hr := com.Call(u.obj, uiaGetFocusedElem, uintptr(unsafe.Pointer(&elem)))
	if hrFailed(hr) || elem == nil {
		return nil
	}
	return elem
}

func (u *uiaClient) getControlViewWalker() unsafe.Pointer {
	var walker unsafe.Pointer
	hr := com.Call(u.obj, uiaGetControlViewWalker, uintptr(unsafe.Pointer(&walker)))
	if hrFailed(hr) || walker == nil {
		return nil
	}
	return walker
}

func (u *uiaClient) createPropertyCondition(propID int32, val *variant) unsafe.Pointer {
	var cond unsafe.Pointer
	// Win64 ABI passes >8-byte struct arguments (24-byte VARIANT) by pointer in register.
	hr := com.Call(u.obj, uiaCreatePropCond, uintptr(propID), uintptr(unsafe.Pointer(val)), uintptr(unsafe.Pointer(&cond)))
	if hrFailed(hr) || cond == nil {
		return nil
	}
	return cond
}

func walkerParent(walker, elem unsafe.Pointer) unsafe.Pointer {
	var parent unsafe.Pointer
	hr := com.Call(walker, walkerGetParent, uintptr(elem), uintptr(unsafe.Pointer(&parent)))
	if hrFailed(hr) || parent == nil {
		return nil
	}
	return parent
}

func elemControlType(elem unsafe.Pointer) (int32, bool) {
	var ct int32
	hr := com.Call(elem, elemGetCurrCtrlType, uintptr(unsafe.Pointer(&ct)))
	return ct, !hrFailed(hr)
}

func elemStringProp(elem unsafe.Pointer, slot int) string {
	var b *uint16
	hr := com.Call(elem, uintptr(slot), uintptr(unsafe.Pointer(&b)))
	if hrFailed(hr) || b == nil {
		return ""
	}
	return takeBSTR(b)
}

func elemPropertyString(elem unsafe.Pointer, propID int32) string {
	var v variant
	hr := com.Call(elem, elemGetCurrPropVal, uintptr(propID), uintptr(unsafe.Pointer(&v)))
	if hrFailed(hr) {
		return ""
	}
	defer v.clear()
	s, _ := v.asString()
	return s
}

func elemBoundingRect(elem unsafe.Pointer) (Rect, bool) {
	var r winRect
	hr := com.Call(elem, elemGetCurrBoundRect, uintptr(unsafe.Pointer(&r)))
	if hrFailed(hr) {
		return Rect{}, false
	}
	return Rect{Left: r.Left, Top: r.Top, Right: r.Right, Bottom: r.Bottom}, true
}

// getTextPattern queries TextPattern (10014) first, falling back to TextPattern2 (10024)
// which inherits IUIAutomationTextPattern for modern XAML/WPF/Fork controls.
func getTextPattern(elem unsafe.Pointer) unsafe.Pointer {
	var pat unsafe.Pointer
	hr := com.Call(elem, elemGetCurrPatternAs, uiaTextPatternID, uintptr(unsafe.Pointer(&iidIUIAutomationTextPattern)), uintptr(unsafe.Pointer(&pat)))
	if !hrFailed(hr) && pat != nil {
		return pat
	}
	var pat2 unsafe.Pointer
	hr = com.Call(elem, elemGetCurrPatternAs, uiaTextPattern2ID, uintptr(unsafe.Pointer(&iidIUIAutomationTextPattern)), uintptr(unsafe.Pointer(&pat2)))
	if !hrFailed(hr) && pat2 != nil {
		return pat2
	}
	return nil
}

func getValuePattern(elem unsafe.Pointer) (has bool, val string, isReadOnly bool) {
	var pat unsafe.Pointer
	hr := com.Call(elem, elemGetCurrPatternAs, uiaValuePatternID, uintptr(unsafe.Pointer(&iidIUIAutomationValuePattern)), uintptr(unsafe.Pointer(&pat)))
	if hrFailed(hr) || pat == nil {
		return false, "", true
	}
	defer releaseCOM(pat)
	var ro int32
	if !hrFailed(com.Call(pat, vpGetCurrentIsReadOnly, uintptr(unsafe.Pointer(&ro)))) {
		isReadOnly = ro != 0
	} else {
		isReadOnly = true
	}
	var b *uint16
	if !hrFailed(com.Call(pat, vpGetCurrentValue, uintptr(unsafe.Pointer(&b)))) && b != nil {
		val = takeBSTR(b)
	}
	return true, val, isReadOnly
}

func getLegacyValue(elem unsafe.Pointer) string {
	var pat unsafe.Pointer
	hr := com.Call(elem, elemGetCurrPatternAs, uiaLegacyIAccessiblePatternID, uintptr(unsafe.Pointer(&iidIUIAutomationLegacyIAccessiblePat)), uintptr(unsafe.Pointer(&pat)))
	if hrFailed(hr) || pat == nil {
		return ""
	}
	defer releaseCOM(pat)
	var b *uint16
	if !hrFailed(com.Call(pat, lpGetCurrentValue, uintptr(unsafe.Pointer(&b)))) && b != nil {
		return takeBSTR(b)
	}
	return ""
}

// ---------- Editability & Web Helpers ----------

func isURLLikeValue(val string) bool {
	v := strings.TrimSpace(val)
	if v == "" || strings.ContainsAny(v, "\r\n") {
		return false
	}
	if strings.Contains(v, "://") {
		return true
	}
	low := strings.ToLower(v)
	for _, p := range []string{"about:", "data:", "blob:", "chrome:", "edge:", "file:", "javascript:", "devtools:"} {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func isWebElement(elem unsafe.Pointer) bool {
	fw := strings.ToLower(elemStringProp(elem, elemGetCurrFramework))
	if fw == "chrome" || fw == "gecko" {
		return true
	}
	cls := strings.ToLower(elemStringProp(elem, elemGetCurrClassName))
	return strings.Contains(cls, "chrome_renderwidgethosthwnd") || strings.Contains(cls, "mozillawindowclass")
}

func isWebDocumentElement(elem unsafe.Pointer) bool {
	if isWebElement(elem) {
		return true
	}
	has, val, _ := getValuePattern(elem)
	return has && isURLLikeValue(val)
}

func isNonEditableChrome(ct int32) bool {
	switch ct {
	case ctImage, ctButton, ctScrollBar, ctSlider, ctProgressBar, ctThumb,
		ctToolBar, ctMenu, ctMenuBar, ctMenuItem, ctTab, ctTabItem,
		ctCheckBox, ctRadioButton, ctStatusBar, ctTitleBar, ctSeparator, ctHyperlink:
		return true
	}
	return false
}

func isElementEditable(elem unsafe.Pointer) bool {
	ct, ok := elemControlType(elem)
	if !ok || ct == ctText {
		return false
	}
	if ct == ctDocument && isWebDocumentElement(elem) {
		return false
	}
	switch ct {
	case ctEdit, ctComboBox:
		has, _, ro := getValuePattern(elem)
		return !(has && ro)
	case ctDocument, ctCustom:
		has, _, ro := getValuePattern(elem)
		return has && !ro
	case ctGroup:
		has, _, ro := getValuePattern(elem)
		if !has || ro {
			return false
		}
		if isWebElement(elem) {
			return true
		}
		if pat := getTextPattern(elem); pat != nil {
			releaseCOM(pat)
			return true
		}
		return false
	default:
		return false
	}
}

// ---------- TextRange Extraction & Geometry ----------

func rangeAttrBool(rng unsafe.Pointer, attrID int32) (bool, bool) {
	var v variant
	hr := com.Call(rng, trGetAttributeValue, uintptr(attrID), uintptr(unsafe.Pointer(&v)))
	if hrFailed(hr) {
		return false, false
	}
	defer v.clear()
	return v.asBool()
}

func rangeIsReadOnlyAtPoint(elem unsafe.Pointer, pt Point) (bool, bool) {
	pat := getTextPattern(elem)
	if pat == nil {
		return false, false
	}
	defer releaseCOM(pat)
	var rng unsafe.Pointer
	hr := com.Call(pat, tpRangeFromPoint, packPoint(pt), uintptr(unsafe.Pointer(&rng)))
	if hrFailed(hr) || rng == nil {
		return false, false
	}
	defer releaseCOM(rng)
	return rangeAttrBool(rng, uiaIsReadOnlyAttributeID)
}

func rangeBoundingRects(rng unsafe.Pointer) (first, last Rect, ok bool) {
	var psa uintptr
	hr := com.Call(rng, trGetBoundingRectangles, uintptr(unsafe.Pointer(&psa)))
	if hrFailed(hr) || psa == 0 {
		return Rect{}, Rect{}, false
	}
	defer procSafeArrayDestroy.Call(psa)

	var lbound, ubound int32
	if hr, _, _ := procSafeArrayGetLBound.Call(psa, 1, uintptr(unsafe.Pointer(&lbound))); hrFailed(hr) {
		return Rect{}, Rect{}, false
	}
	if hr, _, _ := procSafeArrayGetUBound.Call(psa, 1, uintptr(unsafe.Pointer(&ubound))); hrFailed(hr) {
		return Rect{}, Rect{}, false
	}
	count := int(ubound-lbound) + 1
	if count < 4 {
		return Rect{}, Rect{}, false
	}
	var data unsafe.Pointer
	if hr, _, _ := procSafeArrayAccessData.Call(psa, uintptr(unsafe.Pointer(&data))); hrFailed(hr) || data == nil {
		return Rect{}, Rect{}, false
	}
	defer procSafeArrayUnaccess.Call(psa)

	vals := unsafe.Slice((*float64)(data), count)
	found := false
	for i := 0; i+3 < len(vals); i += 4 {
		x, y, w, h := vals[i], vals[i+1], vals[i+2], vals[i+3]
		if w <= minLineRectWidth || h >= maxLineRectHeight {
			continue
		}
		r := Rect{
			Left:   int32(x),
			Top:    int32(y),
			Right:  int32(x + w),
			Bottom: int32(y + h),
		}
		if !found {
			first = r
			found = true
		}
		last = r
	}
	return first, last, found
}

func rangeToOutcome(rng unsafe.Pointer, isEditable bool) (rangeReadKind, *uiaOutcome, string) {
	var b *uint16
	hr := com.Call(rng, trGetText, ^uintptr(0), uintptr(unsafe.Pointer(&b)))
	if hrFailed(hr) || b == nil {
		return rangeNothing, nil, ""
	}
	text := CleanUIAText(takeBSTR(b))
	if !IsMeaningfulText(text) {
		return rangeNothing, nil, ""
	}
	if first, last, ok := rangeBoundingRects(rng); ok {
		return rangeLocated, &uiaOutcome{
			text:       text,
			isEditable: isEditable,
			firstRect:  first,
			lastRect:   last,
		}, ""
	}
	return rangeTextOnly, nil, text
}

func tryTextPattern(elem unsafe.Pointer, allowDocFallback bool, chainEditable bool) patternProbe {
	pat := getTextPattern(elem)
	if pat == nil {
		return patternProbe{kind: rangeNoPattern}
	}
	defer releaseCOM(pat)

	var (
		editableComputed bool
		editableVal      bool
		getEditable      = func() bool {
			if !editableComputed {
				editableVal = chainEditable || isElementEditable(elem)
				editableComputed = true
			}
			return editableVal
		}
		textOnly      string
		rangeEditable *bool
	)

	var ranges unsafe.Pointer
	hr := com.Call(pat, tpGetSelection, uintptr(unsafe.Pointer(&ranges)))
	if !hrFailed(hr) && ranges != nil {
		var n int32
		com.Call(ranges, arrGetLength, uintptr(unsafe.Pointer(&n)))
		if n > 0 {
			baseEd := getEditable()
			for i := range n {
				var rng unsafe.Pointer
				if hrFailed(com.Call(ranges, arrGetElement, uintptr(i), uintptr(unsafe.Pointer(&rng)))) || rng == nil {
					continue
				}
				ro, hasRO := rangeAttrBool(rng, uiaIsReadOnlyAttributeID)
				if hasRO {
					ed := !ro
					if ed || rangeEditable == nil {
						rangeEditable = &ed
					}
				}
				rangeEd := baseEd || (hasRO && !ro)
				kind, out, txt := rangeToOutcome(rng, rangeEd)
				releaseCOM(rng)
				if kind == rangeLocated {
					releaseCOM(ranges)
					ed := out.isEditable
					return patternProbe{kind: rangeLocated, outcome: out, rangeEditable: &ed}
				}
				if kind == rangeTextOnly && textOnly == "" {
					textOnly = txt
				}
			}
		}
		releaseCOM(ranges)
	}

	ct, _ := elemControlType(elem)
	if !allowDocFallback || ct == ctDocument {
		if textOnly != "" {
			return patternProbe{kind: rangeTextOnly, textOnly: textOnly, rangeEditable: rangeEditable}
		}
		return patternProbe{kind: rangeNothing, rangeEditable: rangeEditable}
	}

	var docRng unsafe.Pointer
	if hrFailed(com.Call(pat, tpGetDocumentRange, uintptr(unsafe.Pointer(&docRng)))) || docRng == nil {
		if textOnly != "" {
			return patternProbe{kind: rangeTextOnly, textOnly: textOnly, rangeEditable: rangeEditable}
		}
		return patternProbe{kind: rangeNothing, rangeEditable: rangeEditable}
	}
	defer releaseCOM(docRng)

	if active, ok := rangeAttrBool(docRng, uiaIsSelectionActivePropertyID); ok && active {
		kind, out, txt := rangeToOutcome(docRng, getEditable())
		if kind == rangeLocated {
			ed := out.isEditable
			return patternProbe{kind: rangeLocated, outcome: out, rangeEditable: &ed}
		}
		if kind == rangeTextOnly && textOnly == "" {
			textOnly = txt
		}
	}
	if textOnly != "" {
		return patternProbe{kind: rangeTextOnly, textOnly: textOnly, rangeEditable: rangeEditable}
	}
	return patternProbe{kind: rangeNothing, rangeEditable: rangeEditable}
}

func mergeRangeEditable(slot **bool, next *bool) {
	if next == nil {
		return
	}
	if *next || *slot == nil {
		v := *next
		*slot = &v
	}
}

func resolveFocusedEditable(isChrome, chainEditable bool, rangeEditable *bool) *bool {
	if isChrome {
		v := false
		return &v
	}
	if chainEditable || (rangeEditable != nil && *rangeEditable) {
		v := true
		return &v
	}
	if rangeEditable != nil && !*rangeEditable {
		v := false
		return &v
	}
	return nil
}

func ancestorWalkLimit(isWeb bool) int {
	if isWeb {
		return maxWebAncestorWalk
	}
	return maxAncestorWalk
}

func shouldProbeAncestor(isWeb bool, ct int32, hasCT bool) bool {
	if !isWeb {
		return true
	}
	return hasCT && (ct == ctEdit || ct == ctDocument)
}

func resolveFallbackControlType(cursorCT int32, hasCursor bool, focusCT int32, hasFocus bool) (int32, bool) {
	if hasCursor && (cursorCT == ctText || cursorCT == ctEdit || cursorCT == ctDocument || cursorCT == ctGroup) {
		return cursorCT, true
	}
	if hasCursor && (!hasFocus || focusCT == ctDocument || focusCT == ctWindow || focusCT == ctPane) {
		return cursorCT, true
	}
	return focusCT, hasFocus
}

// ---------- High-Level UIA Capture & Editability Methods ----------

func (u *uiaClient) controlTypeAt(pt Point) (int32, bool) {
	elem := u.elementFromPoint(pt)
	if elem == nil {
		return 0, false
	}
	defer releaseCOM(elem)
	return elemControlType(elem)
}

func (u *uiaClient) capture(mouse Point) uiaAttempt {
	cursorCT, hasCursorCT, cursorProbe := u.underCursor(mouse)
	switch cursorProbe.kind {
	case rangeLocated:
		return uiaAttempt{
			controlType:    cursorCT,
			hasControlType: hasCursorCT,
			outcome:        cursorProbe.outcome,
		}
	case rangeTextOnly:
		att := u.atFocus()
		if att.outcome != nil {
			return att
		}
		att.textOnly = cursorProbe.textOnly
		return att
	}

	att := u.atFocus()
	att.controlType, att.hasControlType = resolveFallbackControlType(cursorCT, hasCursorCT, att.controlType, att.hasControlType)
	return att
}

func (u *uiaClient) captureForHotkey(mouse Point, cursorInFG bool) uiaAttempt {
	focused := u.getFocusedElement()
	if focused != nil {
		defer releaseCOM(focused)
	}
	focusedCT, hasFocusedCT := int32(0), false
	if focused != nil {
		focusedCT, hasFocusedCT = elemControlType(focused)
	}
	allowFocusedEdit := !hasFocusedCT || !isNonEditableChrome(focusedCT)
	chainEditable := focused != nil && allowFocusedEdit && isElementEditable(focused)
	var (
		focusedTextOnly      string
		focusedRangeEditable *bool
	)

	if focused != nil {
		probe := tryTextPattern(focused, true, chainEditable)
		mergeRangeEditable(&focusedRangeEditable, probe.rangeEditable)
		switch probe.kind {
		case rangeLocated:
			ed := probe.outcome.isEditable
			return uiaAttempt{
				controlType:     focusedCT,
				hasControlType:  hasFocusedCT,
				outcome:         probe.outcome,
				focusedEditable: &ed,
			}
		case rangeTextOnly:
			focusedTextOnly = probe.textOnly
		}
	}

	var (
		cursorCT      int32
		hasCursorCT   bool
		cursorText    string
		cursorRangeEd *bool
	)
	if cursorInFG {
		cCT, hasC, cProbe := u.underCursor(mouse)
		cursorCT, hasCursorCT = cCT, hasC
		mergeRangeEditable(&cursorRangeEd, cProbe.rangeEditable)
		switch cProbe.kind {
		case rangeLocated:
			ed := cProbe.outcome.isEditable
			return uiaAttempt{
				controlType:     cCT,
				hasControlType:  hasC,
				outcome:         cProbe.outcome,
				focusedEditable: &ed,
			}
		case rangeTextOnly:
			cursorText = cProbe.textOnly
		}
	}

	if focused != nil {
		if walker := u.getControlViewWalker(); walker != nil {
			defer releaseCOM(walker)
			isWeb := isWebElement(focused)
			cur := focused
			curOwned := false
			for range ancestorWalkLimit(isWeb) {
				parent := walkerParent(walker, cur)
				if curOwned {
					releaseCOM(cur)
				}
				if parent == nil {
					curOwned = false
					break
				}
				cur = parent
				curOwned = true
				ct, hasCT := elemControlType(cur)
				isDocOrWin := hasCT && (ct == ctDocument || ct == ctWindow)
				if shouldProbeAncestor(isWeb, ct, hasCT) {
					if !isDocOrWin && allowFocusedEdit {
						chainEditable = chainEditable || isElementEditable(cur)
					}
					probe := tryTextPattern(cur, false, chainEditable)
					mergeRangeEditable(&focusedRangeEditable, probe.rangeEditable)
					if probe.kind == rangeLocated {
						releaseCOM(cur)
						ed := probe.outcome.isEditable
						return uiaAttempt{
							controlType:     focusedCT,
							hasControlType:  hasFocusedCT,
							outcome:         probe.outcome,
							focusedEditable: &ed,
						}
					}
					if probe.kind == rangeTextOnly && focusedTextOnly == "" {
						focusedTextOnly = probe.textOnly
					}
				}
				if isDocOrWin {
					break
				}
			}
			if curOwned {
				releaseCOM(cur)
			}
		}
	}

	if focusedRangeEditable == nil {
		focusedRangeEditable = cursorRangeEd
	}
	var focusedEd *bool
	if focused != nil {
		focusedEd = resolveFocusedEditable(!allowFocusedEdit, chainEditable, focusedRangeEditable)
	}
	resText := focusedTextOnly
	if resText == "" {
		resText = cursorText
	}
	ct, hasCT := resolveFallbackControlType(cursorCT, hasCursorCT, focusedCT, hasFocusedCT)
	return uiaAttempt{
		controlType:     ct,
		hasControlType:  hasCT,
		textOnly:        resText,
		focusedEditable: focusedEd,
	}
}

func (u *uiaClient) underCursor(mouse Point) (int32, bool, patternProbe) {
	elem := u.elementFromPoint(mouse)
	if elem == nil {
		return 0, false, patternProbe{kind: rangeNothing}
	}
	defer releaseCOM(elem)
	leafCT, hasLeafCT := elemControlType(elem)

	isWeb := isWebElement(elem)
	chainEditable := isElementEditable(elem)
	var (
		textOnly      string
		rangeEditable *bool
	)
	probe := tryTextPattern(elem, true, chainEditable)
	mergeRangeEditable(&rangeEditable, probe.rangeEditable)
	if probe.kind == rangeLocated {
		ed := probe.outcome.isEditable
		return leafCT, hasLeafCT, patternProbe{kind: rangeLocated, outcome: probe.outcome, rangeEditable: &ed}
	}
	if probe.kind == rangeTextOnly {
		textOnly = probe.textOnly
	}

	walker := u.getControlViewWalker()
	if walker == nil {
		if textOnly != "" {
			return leafCT, hasLeafCT, patternProbe{kind: rangeTextOnly, textOnly: textOnly, rangeEditable: rangeEditable}
		}
		return leafCT, hasLeafCT, patternProbe{kind: rangeNothing, rangeEditable: rangeEditable}
	}
	defer releaseCOM(walker)

	cur := elem
	curOwned := false
	for range ancestorWalkLimit(isWeb) {
		parent := walkerParent(walker, cur)
		if curOwned {
			releaseCOM(cur)
		}
		if parent == nil {
			curOwned = false
			break
		}
		cur = parent
		curOwned = true
		ct, hasCT := elemControlType(cur)
		isDocOrWin := hasCT && (ct == ctDocument || ct == ctWindow)
		if shouldProbeAncestor(isWeb, ct, hasCT) {
			if !isDocOrWin {
				chainEditable = chainEditable || isElementEditable(cur)
			}
			probe := tryTextPattern(cur, false, chainEditable)
			mergeRangeEditable(&rangeEditable, probe.rangeEditable)
			if probe.kind == rangeLocated {
				releaseCOM(cur)
				ed := probe.outcome.isEditable
				return leafCT, hasLeafCT, patternProbe{kind: rangeLocated, outcome: probe.outcome, rangeEditable: &ed}
			}
			if probe.kind == rangeTextOnly && textOnly == "" {
				textOnly = probe.textOnly
			}
		}
		if isDocOrWin {
			break
		}
	}
	if curOwned {
		releaseCOM(cur)
	}
	if textOnly != "" {
		return leafCT, hasLeafCT, patternProbe{kind: rangeTextOnly, textOnly: textOnly, rangeEditable: rangeEditable}
	}
	return leafCT, hasLeafCT, patternProbe{kind: rangeNothing, rangeEditable: rangeEditable}
}

func (u *uiaClient) atFocus() uiaAttempt {
	focused := u.getFocusedElement()
	if focused == nil {
		return uiaAttempt{}
	}
	defer releaseCOM(focused)

	ct, hasCT := elemControlType(focused)
	att := uiaAttempt{controlType: ct, hasControlType: hasCT}
	allowEdit := !hasCT || !isNonEditableChrome(ct)
	chainEditable := allowEdit && isElementEditable(focused)
	var rangeEditable *bool

	probe := tryTextPattern(focused, true, chainEditable)
	mergeRangeEditable(&rangeEditable, probe.rangeEditable)
	if probe.kind == rangeLocated {
		ed := probe.outcome.isEditable
		att.focusedEditable = &ed
		att.outcome = probe.outcome
		return att
	}
	if probe.kind == rangeTextOnly {
		att.textOnly = probe.textOnly
	}

	walker := u.getControlViewWalker()
	if walker == nil {
		att.focusedEditable = resolveFocusedEditable(!allowEdit, chainEditable, rangeEditable)
		return att
	}
	defer releaseCOM(walker)

	isWeb := isWebElement(focused)
	cur := focused
	curOwned := false
	for range ancestorWalkLimit(isWeb) {
		parent := walkerParent(walker, cur)
		if curOwned {
			releaseCOM(cur)
		}
		if parent == nil {
			curOwned = false
			break
		}
		cur = parent
		curOwned = true
		pct, hasPCT := elemControlType(cur)
		isDocOrWin := hasPCT && (pct == ctDocument || pct == ctWindow)
		if shouldProbeAncestor(isWeb, pct, hasPCT) {
			if !isDocOrWin && allowEdit {
				chainEditable = chainEditable || isElementEditable(cur)
			}
			probe := tryTextPattern(cur, false, chainEditable)
			mergeRangeEditable(&rangeEditable, probe.rangeEditable)
			if probe.kind == rangeLocated {
				releaseCOM(cur)
				ed := probe.outcome.isEditable
				att.focusedEditable = &ed
				att.outcome = probe.outcome
				return att
			}
			if probe.kind == rangeTextOnly && att.textOnly == "" {
				att.textOnly = probe.textOnly
			}
		}
		if isDocOrWin {
			break
		}
	}
	if curOwned {
		releaseCOM(cur)
	}
	att.focusedEditable = resolveFocusedEditable(!allowEdit, chainEditable, rangeEditable)
	return att
}

// pointEditability implements the tri-state editability check at pt.
func (u *uiaClient) pointEditability(pt Point, isIBeam bool) PointEditability {
	WakeChromiumUIA(WindowFromPoint(pt))

	elem := u.elementFromPoint(pt)
	if elem == nil {
		return EditabilityOpaque
	}
	defer releaseCOM(elem)
	leafCT, ok := elemControlType(elem)
	if !ok {
		return EditabilityOpaque
	}
	if isNonEditableChrome(leafCT) {
		return EditabilityReadOnly
	}
	if isElementEditable(elem) {
		return EditabilityEditable
	}

	sawWeb := isWebElement(elem) || (leafCT == ctDocument && isWebDocumentElement(elem))
	var docElem unsafe.Pointer
	docOwned := false
	if leafCT == ctDocument {
		docElem = elem
	}

	if leafCT != ctDocument && leafCT != ctWindow {
		if walker := u.getControlViewWalker(); walker != nil {
			cur := elem
			curOwned := false
			for range maxEditableAncestorWalk {
				parent := walkerParent(walker, cur)
				if curOwned {
					releaseCOM(cur)
				}
				if parent == nil {
					curOwned = false
					break
				}
				cur = parent
				curOwned = true
				pct, hasPCT := elemControlType(cur)
				if isWebElement(cur) {
					sawWeb = true
				}
				if hasPCT && (pct == ctDocument || pct == ctWindow) {
					if pct == ctDocument {
						if isWebDocumentElement(cur) {
							sawWeb = true
						}
						docElem = cur
						docOwned = true
						curOwned = false
					}
					break
				}
				if isElementEditable(cur) {
					releaseCOM(cur)
					releaseCOM(walker)
					if docOwned {
						releaseCOM(docElem)
					}
					return EditabilityEditable
				}
			}
			if curOwned {
				releaseCOM(cur)
			}
			releaseCOM(walker)
		}
	}
	if docOwned {
		defer releaseCOM(docElem)
	}

	ro, hasRO := rangeIsReadOnlyAtPoint(elem, pt)
	if !hasRO && docElem != nil && docElem != elem {
		ro, hasRO = rangeIsReadOnlyAtPoint(docElem, pt)
	}
	if hasRO && !ro {
		return EditabilityEditable
	}
	if isIBeam && u.isFocusedEditableForPoint(pt) {
		return EditabilityEditable
	}
	if hasRO && ro {
		return EditabilityReadOnly
	}
	if sawWeb && ((leafCT != ctWindow && leafCT != ctPane) || docElem != nil) {
		return EditabilityReadOnly
	}
	switch leafCT {
	case ctText, ctList, ctListItem, ctTree, ctTreeItem, ctDataGrid, ctDataItem, ctTable, ctHeader, ctHeaderItem:
		return EditabilityReadOnly
	}
	return EditabilityOpaque
}

func (u *uiaClient) isFocusedEditableForPoint(pt Point) bool {
	focused := u.getFocusedElement()
	if focused == nil {
		return false
	}
	defer releaseCOM(focused)
	ct, ok := elemControlType(focused)
	if !ok || ct == ctDocument || ct == ctWindow || ct == ctPane {
		return false
	}
	if !isElementEditable(focused) {
		return false
	}
	r, ok := elemBoundingRect(focused)
	if !ok {
		return false
	}
	w, h := r.Right-r.Left, r.Bottom-r.Top
	if w > 0 && h > 0 && pt.X >= r.Left && pt.X <= r.Right && pt.Y >= r.Top && pt.Y <= r.Bottom {
		return true
	}
	// Proxy hidden textarea pattern (Monaco, xterm.js, custom canvas editors).
	return ct == ctEdit && w >= 0 && w <= 20 && h >= 0 && h <= 20
}

// ---------- Active Browser URL Extraction (ToolBar-Scoped + 10s Title LRU Cache) ----------

const (
	browserURLCacheMax = 16
	browserURLCacheTTL = 10 * time.Second
)

type browserURLCacheEntry struct {
	url       string
	title     string
	timestamp time.Time
}

var (
	browserURLCacheMu sync.Mutex
	browserURLCache   = make(map[uintptr]browserURLCacheEntry)
)

func (u *uiaClient) activeBrowserURL(hwnd uintptr, process string, addressBarIDs []string, skipGate bool) string {
	root := RootWindow(hwnd)
	if root == 0 {
		return ""
	}
	if !skipGate && !IsBrowserWindowHeuristic(root, process) {
		return ""
	}

	now := time.Now()
	curTitle := WindowTitle(root)

	browserURLCacheMu.Lock()
	if ent, ok := browserURLCache[root]; ok && ent.title == curTitle && now.Sub(ent.timestamp) < browserURLCacheTTL {
		browserURLCacheMu.Unlock()
		return ent.url
	}
	browserURLCacheMu.Unlock()

	found := u.queryBrowserURLUncached(root, addressBarIDs)

	browserURLCacheMu.Lock()
	if existing, ok := browserURLCache[root]; !ok || !existing.timestamp.After(now) {
		browserURLCache[root] = browserURLCacheEntry{url: found, title: curTitle, timestamp: now}
	}
	if len(browserURLCache) > browserURLCacheMax {
		var oldestKey uintptr
		var oldestTime time.Time
		first := true
		for k, e := range browserURLCache {
			if first || e.timestamp.Before(oldestTime) {
				oldestKey, oldestTime, first = k, e.timestamp, false
			}
		}
		delete(browserURLCache, oldestKey)
	}
	browserURLCacheMu.Unlock()
	return found
}

func (u *uiaClient) queryBrowserURLUncached(rootHWND uintptr, addressBarIDs []string) string {
	WakeChromiumUIA(rootHWND)
	if u == nil || u.obj == nil {
		return ""
	}
	root := u.elementFromHandle(rootHWND)
	if root == nil {
		return ""
	}
	defer releaseCOM(root)

	// Fast path 0: restrict Edit lookup to top-level ToolBar controls (<1ms, skips web DOM).
	tbVar := makeVariantI4(ctToolBar)
	if tbCond := u.createPropertyCondition(uiaControlTypePropertyID, &tbVar); tbCond != nil {
		var tbs unsafe.Pointer
		hr := com.Call(root, elemFindAll, treeScopeChildren, uintptr(tbCond), uintptr(unsafe.Pointer(&tbs)))
		var tbLen int32
		if !hrFailed(hr) && tbs != nil {
			com.Call(tbs, arrGetLength, uintptr(unsafe.Pointer(&tbLen)))
		}
		if tbLen == 0 {
			if tbs != nil {
				releaseCOM(tbs)
				tbs = nil
			}
			hr = com.Call(root, elemFindAll, treeScopeDescendants, uintptr(tbCond), uintptr(unsafe.Pointer(&tbs)))
			if !hrFailed(hr) && tbs != nil {
				com.Call(tbs, arrGetLength, uintptr(unsafe.Pointer(&tbLen)))
			}
		}
		releaseCOM(tbCond)

		if tbs != nil {
			if tbLen > 0 {
				editVar := makeVariantI4(ctEdit)
				if editCond := u.createPropertyCondition(uiaControlTypePropertyID, &editVar); editCond != nil {
					candidate := ""
					for i := range tbLen {
						var tb unsafe.Pointer
						if hrFailed(com.Call(tbs, arrGetElement, uintptr(i), uintptr(unsafe.Pointer(&tb)))) || tb == nil {
							continue
						}
						var edits unsafe.Pointer
						if !hrFailed(com.Call(tb, elemFindAll, treeScopeDescendants, uintptr(editCond), uintptr(unsafe.Pointer(&edits)))) && edits != nil {
							var en int32
							com.Call(edits, arrGetLength, uintptr(unsafe.Pointer(&en)))
							for j := range en {
								var ed unsafe.Pointer
								if hrFailed(com.Call(edits, arrGetElement, uintptr(j), uintptr(unsafe.Pointer(&ed)))) || ed == nil {
									continue
								}
								if isAddressBarElement(ed) {
									if got := extractURLFromElement(ed); got != "" {
										releaseCOM(ed)
										releaseCOM(edits)
										releaseCOM(tb)
										releaseCOM(editCond)
										releaseCOM(tbs)
										return got
									}
								} else if candidate == "" {
									candidate = extractURLFromElement(ed)
								}
								releaseCOM(ed)
							}
							releaseCOM(edits)
						}
						releaseCOM(tb)
					}
					releaseCOM(editCond)
					if candidate != "" {
						releaseCOM(tbs)
						return candidate
					}
				}
			}
			releaseCOM(tbs)
		}
	}

	// Fast path 1: targeted AutomationIds.
	ids := addressBarIDs
	if len(ids) == 0 {
		ids = []string{"view_1020", "addressEditBox", "urlbar-input"}
	}
	for _, id := range ids {
		v := makeVariantBSTR(id)
		cond := u.createPropertyCondition(uiaAutomationIDPropertyID, &v)
		v.clear()
		if cond == nil {
			continue
		}
		var el unsafe.Pointer
		hr := com.Call(root, elemFindFirst, treeScopeDescendants, uintptr(cond), uintptr(unsafe.Pointer(&el)))
		releaseCOM(cond)
		if !hrFailed(hr) && el != nil {
			got := extractURLFromElement(el)
			releaseCOM(el)
			if got != "" {
				return got
			}
		}
	}

	// Fast path 2: known localized address bar names.
	for _, name := range []string{"Address and search bar", "地址和搜索栏", "地址栏和搜索栏", "Search or enter address", "输入网址或搜索"} {
		v := makeVariantBSTR(name)
		cond := u.createPropertyCondition(uiaNamePropertyID, &v)
		v.clear()
		if cond == nil {
			continue
		}
		var el unsafe.Pointer
		hr := com.Call(root, elemFindFirst, treeScopeDescendants, uintptr(cond), uintptr(unsafe.Pointer(&el)))
		releaseCOM(cond)
		if !hrFailed(hr) && el != nil {
			got := extractURLFromElement(el)
			releaseCOM(el)
			if got != "" {
				return got
			}
		}
	}

	// Path 3: focused element fallback (when focus is inside address bar).
	if focused := u.getFocusedElement(); focused != nil {
		defer releaseCOM(focused)
		if got := extractURLFromElement(focused); got != "" {
			return got
		}
	}
	slog.Debug("active browser URL not found via UIA", "hwnd", rootHWND)
	return ""
}

func isAddressBarElement(elem unsafe.Pointer) bool {
	id := strings.ToLower(elemStringProp(elem, elemGetCurrAutoID))
	switch id {
	case "addresseditbox", "urlbar-input", "view_1020":
		return true
	}
	if strings.Contains(id, "omnibox") || strings.Contains(id, "address") || strings.Contains(id, "urlbar") {
		return true
	}
	name := strings.ToLower(elemStringProp(elem, elemGetCurrName))
	for _, kw := range []string{"address and search", "地址和搜索", "地址与搜索", "地址栏", "search or enter address", "输入网址", "address bar"} {
		if strings.Contains(name, kw) {
			return true
		}
	}
	return false
}

func extractURLFromElement(elem unsafe.Pointer) string {
	tryText := func(s string) string {
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		if u := NormalizeURLCandidate(s); u != "" {
			return u
		}
		for _, tok := range strings.Fields(s) {
			if u := NormalizeURLCandidate(tok); u != "" {
				return u
			}
		}
		return ""
	}
	if u := tryText(elemPropertyString(elem, uiaValueValuePropertyID)); u != "" {
		return u
	}
	if has, val, _ := getValuePattern(elem); has {
		if u := tryText(val); u != "" {
			return u
		}
	}
	if u := tryText(getLegacyValue(elem)); u != "" {
		return u
	}
	if u := tryText(elemPropertyString(elem, uiaLegacyIAccessibleValuePropertyID)); u != "" {
		return u
	}
	if isAddressBarElement(elem) {
		if u := tryText(elemStringProp(elem, elemGetCurrName)); u != "" {
			return u
		}
		if u := tryText(elemPropertyString(elem, uiaHelpTextPropertyID)); u != "" {
			return u
		}
	}
	return ""
}
