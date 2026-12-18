package tools_test

import (
	"reflect"
	"strings"
	"testing"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/tools"
)

// Every tool and action is named, drawn and, but for the main window, described; ids are
// unique; a tool has at most one action; and every hotkey of the configuration belongs to
// exactly one action.
func TestCatalogIsComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, tl := range tools.All() {
		if seen[tl.ID] {
			t.Errorf("tool %q listed twice", tl.ID)
		}
		seen[tl.ID] = true
		if tools.Label(tl.ID) == "" || tl.Icon == icons.None {
			t.Errorf("tool %q has no name or icon", tl.ID)
		}
		if tl.Group != tools.GroupNone && tools.Desc(tl.ID) == "" {
			t.Errorf("tool %q in the toolbox has no description", tl.ID)
		}
	}

	var h config.Hotkeys
	fields := map[*string]string{}
	actionOf := map[string]string{}
	for _, a := range tools.Actions() {
		if a.Label() == a.ID || a.Label() == "" || a.Icon() == icons.None {
			t.Errorf("action %q has no name or icon", a.ID)
		}
		if a.Tool != "" {
			if _, ok := tools.Lookup(a.Tool); !ok {
				t.Errorf("action %q runs unknown tool %q", a.ID, a.Tool)
			}
			if prev, dup := actionOf[a.Tool]; dup {
				t.Errorf("tool %q is run by both %q and %q", a.Tool, prev, a.ID)
			}
			actionOf[a.Tool] = a.ID
		}
		f := h.Field(a.ID)
		if f == nil {
			t.Errorf("action %q has no hotkey field", a.ID)
			continue
		}
		if prev, dup := fields[f]; dup {
			t.Errorf("actions %q and %q share a hotkey field", prev, a.ID)
		}
		fields[f] = a.ID
	}
	ht := reflect.TypeOf(h)
	for i := range ht.NumField() {
		name, _, _ := strings.Cut(ht.Field(i).Tag.Get("json"), ",")
		if _, ok := tools.LookupAction(name); !ok {
			t.Errorf("hotkey %q has no action", name)
		}
	}

	if got, ok := tools.ActionOf(tools.Capture); !ok || got.ID != tools.ActInteractiveCapture || !got.Covers() {
		t.Errorf("ActionOf(Capture) = %+v, %v", got, ok)
	}
	if _, ok := tools.ActionOf(tools.Stitch); ok {
		t.Error("the stitch tool has no hotkey action")
	}
}
