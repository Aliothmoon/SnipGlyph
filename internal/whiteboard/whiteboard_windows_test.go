//go:build windows

package whiteboard

import (
	"os"
	"testing"
	"time"

	"SnipGlyph/internal/gfx/host"
)

// Each stroke is one undo step (it used to be two, so Ctrl+Z needed two presses per
// stroke), and Ctrl+C does not clear the board the way C does.
func TestStrokesUndoOneAtATimeAndCtrlCKeepsTheBoard(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run GPU UI window tests")
	}
	if err := host.Init(); err != nil {
		t.Fatalf("host.Init: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer host.Exit(0)
		var o *Overlay
		host.Do(func() {
			var err error
			if o, err = Start(Callbacks{}); err != nil {
				t.Errorf("Start: %v", err)
			}
		})
		if o == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
		host.Do(func() {
			defer o.Close()
			o.tool = ToolRect
			for i := range 3 {
				x := float32(100 + i*80)
				o.handleCanvasEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: x, Y: 100})
				o.handleCanvasEvent(host.Event{Kind: host.EventMouseMove, X: x + 50, Y: 150})
				o.handleCanvasEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: x + 50, Y: 150})
			}
			if n := len(o.doc.Items); n != 3 {
				t.Errorf("%d strokes on the board, want 3", n)
				return
			}
			o.handleCanvasEvent(host.Event{Kind: host.EventKeyDown, VK: 'C', Mods: host.Modifiers{Ctrl: true}})
			if n := len(o.doc.Items); n != 3 {
				t.Errorf("Ctrl+C left %d strokes, want the board untouched", n)
			}
			undo := host.Event{Kind: host.EventKeyDown, VK: 'Z', Mods: host.Modifiers{Ctrl: true}}
			o.handleCanvasEvent(undo)
			if n := len(o.doc.Items); n != 2 {
				t.Errorf("one Ctrl+Z left %d strokes, want 2", n)
			}
			o.handleCanvasEvent(undo)
			o.handleCanvasEvent(undo)
			if n := len(o.doc.Items); n != 0 {
				t.Errorf("three Ctrl+Z left %d strokes, want none", n)
			}
			o.handleCanvasEvent(host.Event{Kind: host.EventKeyDown, VK: 'Z', Mods: host.Modifiers{Ctrl: true, Shift: true}})
			o.handleCanvasEvent(host.Event{Kind: host.EventKeyDown, VK: 'C'})
			if n := len(o.doc.Items); n != 0 {
				t.Errorf("C left %d strokes, want a clear board", n)
			}
		})
	}()
	host.Run()
	<-done
}
