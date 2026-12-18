//go:build windows

package text

import (
	"image"
	"time"
	"weak"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/winapi"
)

// The clipboard and the menu, swapped out by tests.
var (
	clipWrite   = writeClipboardAsync
	clipRead    = readClipboardSync
	clipHasText = clipboardHasText
	showMenu    = widget.ShowPopupMenu
)

var procIsClipboardFormatAvailable = winapi.User32.NewProc("IsClipboardFormatAvailable")

func clipboardHasText() bool {
	const cfUnicodeText = 13
	r, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText)
	return r != 0
}

// focusedIn remembers each window's focused editor, so an editor that takes focus itself (on
// a right-click, which pages do not route focus for) can take it from the window's other one.
// UI thread only.
var focusedIn = map[uintptr]weak.Pointer[Editor]{}

// winKey identifies a window in focusedIn; editors outside any window share key 0.
func winKey(win *host.Window) uintptr {
	if win == nil {
		return 0
	}
	return win.HWND()
}

func (e *Editor) noteFocus(win *host.Window, on bool) {
	h := winKey(win)
	switch {
	case on:
		focusedIn[h] = weak.Make(e)
	case focusedIn[h].Value() == e:
		delete(focusedIn, h)
	}
}

// takeFocus focuses e, unfocusing the window's other editor first.
func (e *Editor) takeFocus(win *host.Window, th *theme.Theme) {
	if e.focused {
		return
	}
	if prev := focusedIn[winKey(win)].Value(); prev != nil && prev != e && prev.focused {
		prev.Focus(win, false, th.ReducedMotion)
	}
	e.Focus(win, true, th.ReducedMotion)
}

// keepCaretInView scrolls the caret into view after an edit.
func (e *Editor) keepCaretInView(win *host.Window, th *theme.Theme) {
	e.keepCaretVisible(host.Device(), th, time.Now())
	e.syncIMECaret(win)
}

func (e *Editor) undo(win *host.Window, th *theme.Theme) bool {
	if e.cfg.ReadOnly || len(e.undoStack) == 0 {
		return false
	}
	snap := e.undoStack[len(e.undoStack)-1]
	e.undoStack = e.undoStack[:len(e.undoStack)-1]
	e.redoStack = append(e.redoStack, undoSnap{text: string(e.runes), caret: e.caret, anch: e.anchor})
	e.restore(snap, win, th) // last: its OnChange may set the text, and the stacks, anew
	return true
}

func (e *Editor) redo(win *host.Window, th *theme.Theme) bool {
	if e.cfg.ReadOnly || len(e.redoStack) == 0 {
		return false
	}
	snap := e.redoStack[len(e.redoStack)-1]
	e.redoStack = e.redoStack[:len(e.redoStack)-1]
	e.undoStack = append(e.undoStack, undoSnap{text: string(e.runes), caret: e.caret, anch: e.anchor})
	e.restore(snap, win, th)
	return true
}

func (e *Editor) restore(snap undoSnap, win *host.Window, th *theme.Theme) {
	e.runes = []rune(snap.text)
	e.caret, e.anchor = snap.caret, snap.anch
	e.invalidateLayout()
	e.keepCaretInView(win, th)
	if e.cfg.OnChange != nil {
		e.cfg.OnChange(snap.text)
	}
}

// secret reports whether the text is a hidden password, which is never copied out.
func (e *Editor) secret() bool { return e.cfg.Password && !e.revealPwd }

func (e *Editor) cut(win *host.Window, th *theme.Theme) bool {
	if e.cfg.ReadOnly || e.secret() {
		return false
	}
	s := e.SelectedText()
	if s == "" {
		return false
	}
	clipWrite(s)
	e.replaceSelection("", true)
	e.keepCaretInView(win, th)
	return true
}

func (e *Editor) paste(win *host.Window, th *theme.Theme) bool {
	if e.cfg.ReadOnly {
		return false
	}
	s := clipRead()
	if s == "" {
		return false
	}
	e.replaceSelection(s, true)
	e.keepCaretInView(win, th)
	return true
}

// contextMenuItems lists the edit commands of the right-click menu, each enabled when it applies.
func (e *Editor) contextMenuItems(win *host.Window) []widget.MenuItem {
	run := func(f func(*host.Window, *theme.Theme) bool) func() {
		return func() {
			if f(win, theme.Current()) && win != nil {
				win.Invalidate()
			}
		}
	}
	hasSel := e.HasSelection()
	copyIt := widget.MenuItem{Text: i18n.Tr("复制"), Icon: icons.Copy, Shortcut: "Ctrl+C", Disabled: !hasSel || e.secret(),
		OnClick: run(func(*host.Window, *theme.Theme) bool { return e.CopySelection() != "" })}
	selectAll := widget.MenuItem{Text: i18n.Tr("全选"), Shortcut: "Ctrl+A", Disabled: len(e.runes) == 0,
		OnClick: run(func(*host.Window, *theme.Theme) bool { e.SelectAll(); return true })}
	if e.cfg.ReadOnly {
		return []widget.MenuItem{copyIt, {Separator: true}, selectAll}
	}
	return []widget.MenuItem{
		{Text: i18n.Tr("撤销"), Icon: icons.Undo, Shortcut: "Ctrl+Z", Disabled: len(e.undoStack) == 0, OnClick: run(e.undo)},
		{Separator: true},
		{Text: i18n.Tr("剪切"), Shortcut: "Ctrl+X", Disabled: !hasSel || e.secret(), OnClick: run(e.cut)},
		copyIt,
		{Text: i18n.Tr("粘贴"), Icon: icons.Clipboard, Shortcut: "Ctrl+V", Disabled: !clipHasText(), OnClick: run(e.paste)},
		{Separator: true},
		selectAll,
	}
}

// showContextMenu opens the right-click menu at a screen point.
func (e *Editor) showContextMenu(win *host.Window, at image.Point) {
	_ = showMenu(at, e.contextMenuItems(win), e.cfg.OnMenuClose)
}

// caretScreenPoint is where the menu opens from the keyboard: under the caret.
func (e *Editor) caretScreenPoint(win *host.Window, th *theme.Theme) image.Point {
	x, y, h := e.caretOriginDIP(host.Device(), th)
	if win == nil {
		return image.Pt(int(x), int(y+h))
	}
	return win.ClientDIPToScreen(x+e.imeOffX, y+h+e.imeOffY)
}
