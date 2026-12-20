package ui

import (
	"strings"
	"testing"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/theme"
)

func TestSettingsOCREngine(t *testing.T) {
	cfg := config.Default()
	cfg.OCR.Dir = `C:\ocr`
	cfg.OCR.Engine = "builtin"
	var running struct {
		builtin bool
		version string
	}
	ws := &Workspace{opts: WorkspaceOptions{
		CurrentConfig: func() config.Config { return cfg },
		OCREngine:     func() (bool, string) { return running.builtin, running.version },
	}}
	p := newSettingsPage(ws)
	t.Cleanup(func() {
		p.cancelPending()
		ws.disposed = true
	})
	p.reloadFromConfig()

	if got := pickMode(p.ocrModes, p.ocrDD.Selected); got != "builtin" {
		t.Fatalf("engine %q, want builtin", got)
	}
	if d := p.ocrEngineDesc(); !strings.Contains(d, "PP-OCRv6") {
		t.Errorf("builtin choice described as %q", d)
	}
	running.version = "11.2610.26.0"
	if d := p.ocrEngineDesc(); !strings.Contains(d, "OneOCR 11.2610.26.0") {
		t.Errorf("running OneOCR described as %q", d)
	}

	p.ocrDD.Selected = 0
	out, _ := p.collect()
	if out.OCR.Engine != "" || out.OCR.Dir != `C:\ocr` {
		t.Errorf("collected ocr %+v, want auto stored as \"\" and the folder kept", out.OCR)
	}

	for in, want := range map[string]string{"AUTO": "", " OneOCR ": "oneocr", "bogus": ""} {
		cfg.OCR.Engine = in
		p.reloadFromConfig()
		if got := pickMode(p.ocrModes, p.ocrDD.Selected); got != want {
			t.Errorf("engine %q loads as %q, want %q", in, got, want)
		}
	}
}

func TestSettingsOCRAvailabilityAndSwitch(t *testing.T) {
	cfg := config.Default()
	ws := &Workspace{opts: WorkspaceOptions{
		CurrentConfig: func() config.Config { return cfg },
	}}
	p := newSettingsPage(ws)
	t.Cleanup(func() {
		p.cancelPending()
		ws.disposed = true
	})
	pal := theme.Current().Palette

	// Case 1: Both OneOCR and built-in available.
	p.ocrStatus = OCRStatusSummary{
		OneOCRAvailable:  true,
		OneOCRSource:     "snipping_tool",
		OneOCRVersion:    "11.2610.26.0",
		BuiltinAvailable: true,
		BuiltinVersion:   "PP-OCRv6",
	}
	p.ocrStatusLoaded = true
	p.syncOCRDropdownItems()
	if !strings.Contains(p.ocrDD.Items[0], "OneOCR") || !strings.Contains(p.ocrDD.Items[1], "可用") || !strings.Contains(p.ocrDD.Items[2], "可用") {
		t.Fatalf("unexpected dropdown labels when both available: %v", p.ocrDD.Items)
	}
	p.ocrDD.Selected = 0
	desc, dot, warn := p.ocrEngineStatus(pal)
	if warn || dot != pal.Success || !strings.Contains(desc, "11.2610.26.0") || !strings.Contains(desc, "PP-OCRv6") {
		t.Errorf("auto both available: desc=%q dot=%v warn=%v", desc, dot, warn)
	}

	// Case 2: Only built-in available -> auto resolves to built-in; selecting oneocr warns.
	p.ocrStatus = OCRStatusSummary{
		OneOCRAvailable:  false,
		OneOCRErr:        "未安装 OneOCR",
		BuiltinAvailable: true,
		BuiltinVersion:   "PP-OCRv6",
	}
	p.syncOCRDropdownItems()
	if !strings.Contains(p.ocrDD.Items[0], "内置") || !strings.Contains(p.ocrDD.Items[1], "未检测到") {
		t.Fatalf("unexpected dropdown labels when OneOCR missing: %v", p.ocrDD.Items)
	}
	p.ocrDD.Selected = 0
	desc, dot, warn = p.ocrEngineStatus(pal)
	if warn || dot != pal.Success || !strings.Contains(desc, "PP-OCRv6") {
		t.Errorf("auto builtin fallback: desc=%q dot=%v warn=%v", desc, dot, warn)
	}
	p.ocrDD.Selected = 1 // oneocr
	desc, dot, warn = p.ocrEngineStatus(pal)
	if !warn || dot != pal.Danger || !strings.Contains(desc, "未安装 OneOCR") {
		t.Errorf("oneocr unavailable: desc=%q dot=%v warn=%v", desc, dot, warn)
	}

	// Case 3: Bad custom OneOCR dir highlights folder row & warns in auto fallback.
	p.ocrDirEd.SetText(`D:\bad-oneocr`)
	p.ocrDD.Selected = 0
	dirRow := p.ocrDirRow(pal)
	if !dirRow.warn || dirRow.dot != pal.Danger || !strings.Contains(dirRow.desc, "未安装 OneOCR") {
		t.Errorf("bad custom dir row: desc=%q dot=%v warn=%v", dirRow.desc, dirRow.dot, dirRow.warn)
	}
	out, _ := p.collect()
	if out.OCR.Dir != `D:\bad-oneocr` {
		t.Errorf("collected OCR.Dir = %q, want %q", out.OCR.Dir, `D:\bad-oneocr`)
	}

	// Case 4: OneOCR folder row is hidden when built-in engine is explicitly selected.
	rowsAuto := p.catRows(nil, catCapture)
	hasDirAuto := false
	for _, r := range rowsAuto {
		if r.ed == p.ocrDirEd {
			hasDirAuto = true
		}
	}
	if !hasDirAuto {
		t.Errorf("expected OneOCR dir row in auto mode")
	}
	p.ocrDD.Selected = 2 // builtin
	rowsBuiltin := p.catRows(nil, catCapture)
	for _, r := range rowsBuiltin {
		if r.ed == p.ocrDirEd {
			t.Errorf("OneOCR dir row should be hidden in builtin mode")
		}
	}
}
