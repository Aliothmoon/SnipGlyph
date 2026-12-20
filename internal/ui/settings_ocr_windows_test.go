package ui

import (
	"strings"
	"testing"

	"SnipGlyph/internal/config"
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
