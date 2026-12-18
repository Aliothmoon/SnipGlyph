package app

import (
	"testing"

	"SnipGlyph/internal/tools"
)

// The action constants follow the tools catalog's actions, which name, draw and bind them.
func TestActionsFollowTheCatalog(t *testing.T) {
	want := map[Action]string{
		ScreenshotOCR: tools.ActScreenshotOCR, SilentOCR: tools.ActSilentOCR, ScreenshotTranslate: tools.ActScreenshotTranslate,
		SelectionTranslate: tools.ActSelectionTranslate, InputTranslate: tools.ActInputTranslate, ClipboardHistory: tools.ActClipboardHistory,
		InteractiveCapture: tools.ActInteractiveCapture, CustomCapture: tools.ActCustomCapture, CaptureAndCopy: tools.ActCaptureAndCopy,
		PinClipboard: tools.ActPinClipboard, RestoreClosedPin: tools.ActRestoreClosedPin, SwitchPinGroup: tools.ActSwitchPinGroup,
		MinimizeToTray: tools.ActMinimizeToTray, RestoreAllTrayWindows: tools.ActRestoreAllTray, QuickLauncher: tools.ActQuickLauncher,
	}
	if len(allActions) != len(want) {
		t.Fatalf("%d actions, want %d", len(allActions), len(want))
	}
	for act, id := range want {
		if got := act.logName(); got != id {
			t.Errorf("action %d is %q in the catalog, want %q", int(act), got, id)
		}
		if back, ok := actionByID(id); !ok || back != act {
			t.Errorf("actionByID(%q) = %d, %v", id, int(back), ok)
		}
	}
	if act, ok := toolAction(tools.Pin); !ok || act != PinClipboard {
		t.Errorf("toolAction(pin) = %d, %v", int(act), ok)
	}
}
