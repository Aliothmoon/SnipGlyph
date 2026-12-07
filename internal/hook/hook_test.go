package hook

import "testing"

func TestGlobalMouseDefaultBindingsAndModifierRule(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	if len(cfg.Bindings) != 10 {
		t.Fatalf("expected 10 global mouse gestures, got %d", len(cfg.Bindings))
	}
	// Bare click without modifier must NEVER match.
	if _, ok := cfg.MatchBinding(0, MouseLeft); ok {
		t.Fatalf("unmodified mouse button must not match")
	}
	b, ok := cfg.MatchBinding(ModWin, MouseLeft)
	if !ok || b.Action != ActionCapturePin {
		t.Fatalf("expected Win+Left -> ActionCapturePin, got %+v ok=%v", b, ok)
	}
	b2, ok := cfg.MatchBinding(ModWin, MouseMiddle)
	if !ok || b2.Action != ActionCaptureCopy {
		t.Fatalf("expected Win+Middle -> ActionCaptureCopy, got %+v ok=%v", b2, ok)
	}
	b3, ok := cfg.MatchBinding(ModWin, MouseRight)
	if !ok || b3.Action != ActionCaptureOCR {
		t.Fatalf("expected Win+Right -> ActionCaptureOCR, got %+v ok=%v", b3, ok)
	}

	if !MatchProcessWildcard(`D:\Steam\cs2.exe`, []string{"cs*.exe", "dota2"}) {
		t.Fatalf("expected wildcard process match")
	}
}
