//go:build windows

package pin

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPersistPinSurfacesClosedStoreErrorViaToast(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "pins.db"), 20)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	rec := &PinRecord{
		GroupID:  st.DefaultGroupID(),
		Kind:     KindText,
		State:    StateOpen,
		TextBody: "hello",
	}
	if err := st.SavePin(rec); err != nil {
		t.Fatalf("initial SavePin: %v", err)
	}
	// Close SQLite DB so subsequent SavePin fails loudly.
	_ = st.Close()

	var toasted string
	pw := &PinWindow{
		mgr: &Manager{
			store: st,
			opts: ManagerOptions{
				OnToast: func(msg string) { toasted = msg },
			},
		},
		rec: rec,
	}
	pw.persistPin("unit_test")
	if !strings.Contains(toasted, "保存贴图状态失败") {
		t.Fatalf("expected persistPin to notify failure via OnToast, got %q", toasted)
	}

	// Transient KindWindow pins must not attempt DB persistence or trigger error toast.
	toasted = ""
	pw.rec = &PinRecord{ID: -1, Kind: KindWindow}
	pw.persistPin("window_pin_noop")
	if toasted != "" {
		t.Fatalf("transient KindWindow pin should skip persistence, got toast %q", toasted)
	}
}
