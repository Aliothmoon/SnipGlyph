//go:build windows

package ui

import (
	"image"
	"testing"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/translate"
)

func TestCenterIn(t *testing.T) {
	work := image.Rect(1920, 0, 3840, 1040)
	if got, want := centerIn(work, 960, 510), (Rect{X: 2400, Y: 265, Width: 960, Height: 510}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	small := image.Rect(0, 0, 800, 560)
	if got, want := centerIn(small, 960, 870), (Rect{X: 0, Y: 0, Width: 800, Height: 560}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestResizeAround(t *testing.T) {
	work := image.Rect(0, 0, 1920, 1040)
	tests := []struct {
		name string
		b    Rect
		w, h int
		want Rect
	}{
		{"keeps the centre", Rect{X: 480, Y: 265, Width: 960, Height: 510}, 1000, 870, Rect{X: 460, Y: 85, Width: 1000, Height: 870}},
		{"shrinks around the centre", Rect{X: 480, Y: 265, Width: 960, Height: 510}, 600, 300, Rect{X: 660, Y: 370, Width: 600, Height: 300}},
		{"pushed down from the top", Rect{X: 0, Y: 10, Width: 960, Height: 200}, 960, 600, Rect{X: 0, Y: 0, Width: 960, Height: 600}},
		{"pushed up from the bottom", Rect{X: 0, Y: 900, Width: 960, Height: 100}, 960, 600, Rect{X: 0, Y: 440, Width: 960, Height: 600}},
		{"clamped to the work area", Rect{X: 0, Y: 0, Width: 960, Height: 100}, 3000, 2000, Rect{X: 0, Y: 0, Width: 1920, Height: 1040}},
	}
	for _, tt := range tests {
		if got := resizeAround(tt.b, tt.w, tt.h, work); got != tt.want {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestGrowDown(t *testing.T) {
	work := image.Rect(0, 0, 1920, 1040)
	b := Rect{X: 400, Y: 200, Width: 480, Height: 220}
	if got, want := growDown(b, 480, 500, work), (Rect{X: 400, Y: 200, Width: 480, Height: 500}); got != want {
		t.Errorf("growDown = %+v, want %+v", got, want)
	}
	low := Rect{X: 400, Y: 800, Width: 480, Height: 200}
	if got, want := growDown(low, 480, 500, work), (Rect{X: 400, Y: 540, Width: 480, Height: 500}); got != want {
		t.Errorf("growDown clamped = %+v, want %+v", got, want)
	}
}

func TestPopupInlineCustomTargetLanguage(t *testing.T) {
	p := &Popup{
		opts: PopupOptions{
			Title:   "SnipGlyph · 截图翻译",
			Engines: []string{"Google 翻译", "百度翻译"},
		},
		titleBar:     widget.NewTitleBar("SnipGlyph · 截图翻译", icons.Translate),
		source:       text.New(text.Config{Multiline: true, Borderless: true, FontSize: 14}),
		result:       text.New(text.Config{Multiline: true, ReadOnly: true, Borderless: true, FontSize: 14}),
		customLangEd: text.New(text.Config{FontSize: 12, Placeholder: "fa"}),
		targetLangs:  buildTargetLangs(""),
		engineDD:     widget.NewDropdown([]string{"Google 翻译", "百度翻译"}, 0),
		expanded:     true,
	}
	defer p.source.Close()
	defer p.result.Close()
	defer p.customLangEd.Close()

	labels := p.targetLangLabels()
	if got, want := labels[len(labels)-1], i18n.Tr("自定义…"); got != want {
		t.Fatalf("last popup target label = %q, want %q", got, want)
	}
	p.targetDD = widget.NewDropdown(labels, 0)

	// Default auto target hides the inline custom editor.
	p.layout(popupWidthDIP, 320)
	if p.isCustomTarget() {
		t.Fatal("expected Auto selection not to be custom")
	}
	if !p.customLangEd.Bounds().Empty() {
		t.Fatalf("expected customLangEd hidden for Auto, got %+v", p.customLangEd.Bounds())
	}
	if got := p.selectedTarget(); got != translate.Auto {
		t.Fatalf("selectedTarget() = %q, want %q", got, translate.Auto)
	}

	// Selecting 自定义… reveals customLangEd without overlapping targetDD or leaving trCardR.
	p.targetDD.Selected = len(p.targetLangs)
	if !p.isCustomTarget() {
		t.Fatal("expected custom target active")
	}
	p.layout(popupWidthDIP, 320)
	edB := p.customLangEd.Bounds()
	if edB.Empty() {
		t.Fatal("expected customLangEd visible when custom target is selected")
	}
	if edB.X < p.trCardR.X || edB.Right() >= p.targetDD.Bounds.X || p.targetDD.Bounds.Right() >= p.engineDD.Bounds.X {
		t.Fatalf("overlapping default layout: card=%+v custom=%+v target=%+v engine=%+v", p.trCardR, edB, p.targetDD.Bounds, p.engineDD.Bounds)
	}

	// Empty custom code falls back to Auto; trimmed code is returned verbatim.
	if got := p.selectedTarget(); got != translate.Auto {
		t.Fatalf("empty custom target = %q, want %q", got, translate.Auto)
	}
	p.customLangEd.SetText(" fa ")
	if got := p.selectedTarget(); got != translate.Lang("fa") {
		t.Fatalf("selectedTarget() = %q, want fa", got)
	}

	// Minimum popup width still keeps all translation header controls inside trCardR without overlap.
	p.layout(360, 320)
	edB = p.customLangEd.Bounds()
	if edB.Empty() || edB.X < p.trCardR.X || edB.Right() >= p.targetDD.Bounds.X || p.targetDD.Bounds.Right() >= p.engineDD.Bounds.X || p.engineDD.Bounds.Right() >= p.copyRes.Bounds.X {
		t.Fatalf("overlapping narrow layout: card=%+v custom=%+v target=%+v engine=%+v copy=%+v", p.trCardR, edB, p.targetDD.Bounds, p.engineDD.Bounds, p.copyRes.Bounds)
	}
}

func TestTranslateWorkbenchAndHistoryRTLState(t *testing.T) {
	ws := &Workspace{}
	tp := newTranslatePage(ws)
	defer tp.close()

	tp.LoadText("GGGGGG is a test", "GGGGGG یک آزمایش است")
	if tp.source.RTL() {
		t.Fatal("expected English source to stay LTR")
	}
	if !tp.result.RTL() {
		t.Fatal("expected Persian translation to enable RTL")
	}

	tp.LoadText("یک متن فارسی برای ترجمه", "A Persian text to translate")
	if !tp.source.RTL() {
		t.Fatal("expected Persian source to enable RTL")
	}
	if tp.result.RTL() {
		t.Fatal("expected English translation to stay LTR")
	}
}

func TestHistoryDetailRTLState(t *testing.T) {
	hp := newHistoryPage(&Workspace{})
	defer hp.close()

	hp.entries = []history.Entry{
		{Source: "GGGGGG is a test", Translation: "GGGGGG یک آزمایش است"},
		{Source: "سلام دنیا", Translation: "Hello world"},
	}
	hp.sel = 0
	hp.syncDetail()
	if hp.srcView.RTL() {
		t.Fatal("expected LTR source in history detail")
	}
	if !hp.resView.RTL() {
		t.Fatal("expected RTL translation in history detail")
	}

	hp.sel = 1
	hp.syncDetail()
	if !hp.srcView.RTL() {
		t.Fatal("expected RTL source in history detail")
	}
	if hp.resView.RTL() {
		t.Fatal("expected LTR translation in history detail")
	}

	hp.sel = -1
	hp.syncDetail()
	if hp.srcView.RTL() || hp.resView.RTL() {
		t.Fatal("expected cleared history detail to reset RTL to false")
	}
}
