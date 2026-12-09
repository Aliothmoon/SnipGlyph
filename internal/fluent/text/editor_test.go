//go:build windows

package text

import (
	"testing"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx/host"
)

func TestEditorEditingIMEAndUndo(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	ed := New(Config{Multiline: true})
	defer ed.Close()

	ed.Focus(nil, true, true)
	ed.HandleEvent(nil, host.Event{Kind: host.EventChar, Rune: 'H'}, th)
	ed.HandleEvent(nil, host.Event{Kind: host.EventChar, Rune: 'i'}, th)
	ed.HandleEvent(nil, host.Event{Kind: host.EventIMEUpdate, Text: "zhongwen", CursorPos: 8}, th)
	if ed.Text() != "Hi" {
		t.Fatalf("composition leaked into committed text: %q", ed.Text())
	}
	ed.HandleEvent(nil, host.Event{Kind: host.EventIMECommit, Text: "中文🎉"}, th)
	if ed.Text() != "Hi中文🎉" {
		t.Fatalf("after IME commit = %q, want %q", ed.Text(), "Hi中文🎉")
	}

	// Surrogate-pair UTF-16 index conversion check
	rs := []rune(ed.Text())
	if got := runeIndexToUTF16(rs, len(rs)); got != 6 {
		t.Fatalf("UTF-16 length of Hi中文🎉 = %d, want 6", got)
	}
	if got := utf16IndexToRune(rs, 6); got != 5 {
		t.Fatalf("rune index for UTF-16 6 = %d, want 5", got)
	}

	// Undo restores before IME commit
	ed.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: vkZ, Mods: host.Modifiers{Ctrl: true}}, th)
	if ed.Text() != "Hi" {
		t.Fatalf("after Ctrl+Z = %q, want %q", ed.Text(), "Hi")
	}
	// Redo brings it back
	ed.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: vkY, Mods: host.Modifiers{Ctrl: true}}, th)
	if ed.Text() != "Hi中文🎉" {
		t.Fatalf("after Ctrl+Y = %q, want %q", ed.Text(), "Hi中文🎉")
	}
}

func TestReadOnlyMultilineSelectionAndCopy(t *testing.T) {
	var copied string
	ed := New(Config{
		Multiline: true,
		ReadOnly:  true,
		OnCopy: func(s string) {
			copied = s
		},
	})
	ed.SetText("alpha beta\ngamma delta\n")
	if ed.HasSelection() {
		t.Fatalf("expected no selection after SetText")
	}
	// ReadOnly multiline starts caret at top (0)
	if ed.caret != 0 || ed.anchor != 0 {
		t.Fatalf("expected caret/anchor at 0 for ReadOnly multiline, got %d/%d", ed.caret, ed.anchor)
	}

	// Double-click word bounds
	ed.selectWordAt(7)
	if got := ed.SelectedText(); got != "beta" {
		t.Fatalf("selectWordAt(7) = %q, want %q", got, "beta")
	}

	// Triple-click line select
	ed.selectLineAt(7)
	if got := ed.SelectedText(); got != "alpha beta" {
		t.Fatalf("selectLineAt(7) = %q, want %q", got, "alpha beta")
	}

	// SelectAll + CopySelection
	ed.SelectAll()
	if got := ed.CopySelection(); got != "alpha beta\ngamma delta\n" {
		t.Fatalf("CopySelection() = %q", got)
	}
	if copied != "alpha beta\ngamma delta\n" {
		t.Fatalf("OnCopy received %q", copied)
	}

	ed.ClearSelection()
	if ed.HasSelection() {
		t.Fatalf("expected ClearSelection to clear selection")
	}
}
