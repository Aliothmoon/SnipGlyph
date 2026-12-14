//go:build windows

package ui

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/translate"
)

func TestMain(m *testing.M) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		os.Exit(m.Run())
	}
	// The windows live on a hidden desktop: they never cover the screen or take the
	// foreground, and the user's mouse and keyboard cannot disturb them. Set
	// SNIPGLYPH_UI_TESTS_VISIBLE=1 to watch them on the real desktop instead.
	if os.Getenv("SNIPGLYPH_UI_TESTS_VISIBLE") == "" {
		if err := host.UsePrivateDesktop(); err != nil {
			panic(err)
		}
	}
	if err := Init(); err != nil {
		panic(err)
	}
	code := 0
	go func() {
		code = m.Run()
		Exit(code)
	}()
	Run()
	Shutdown()
	os.Exit(code)
}

func requireUITests(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run GPU UI window tests")
	}
}

func snapWindowIfRequested(t *testing.T, w *host.Window, filename string) {
	dir := os.Getenv("SNAP_DIR")
	if dir == "" || w == nil {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	img, err := w.CaptureGPU()
	if err != nil {
		t.Logf("capture %s: %v", filename, err)
		return
	}
	f, err := os.Create(filepath.Join(dir, filename))
	if err != nil {
		t.Logf("snap create %s: %v", filename, err)
		return
	}
	defer f.Close()
	_ = png.Encode(f, img)
}

func TestPopupGPULayoutAndTranslation(t *testing.T) {
	requireUITests(t)
	var p *Popup
	var openErr error
	closed := make(chan struct{})
	Do(func() {
		p, openErr = NewPopup(PopupOptions{
			Title:       "SnipGlyph · 截图翻译",
			Anchor:      image.Rect(200, 200, 600, 300),
			Engines:     []string{"百度翻译", "DeepL"},
			OnTranslate: func(string, int) {},
			OnOpenMain:  func(string, string) {},
			OnClose:     func() { close(closed) },
		})
		if openErr == nil {
			p.setPinned(true)
			p.SetSourceBusy("正在识别…")
		}
	})
	if openErr != nil {
		t.Fatal(openErr)
	}
	time.Sleep(150 * time.Millisecond)

	Do(func() {
		p.SetSource("Argus-grade GPU Mica surface with smooth DirectComposition rendering.")
		p.ShowTranslating("英语 → 简体中文")
	})
	time.Sleep(180 * time.Millisecond)

	Do(func() {
		p.SetTranslation("英语 → 简体中文", "基于 DirectComposition 渲染的 Argus 级 GPU 云母材质与丝滑流畅动效。")
	})
	time.Sleep(300 * time.Millisecond)

	var gotSrc string
	Do(func() {
		gotSrc = p.Source()
		snapWindowIfRequested(t, p.win, "popup.png")
		p.finishClose()
	})
	if gotSrc == "" {
		t.Fatal("expected non-empty Source()")
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("popup OnClose did not fire")
	}
}

func TestTrayLifecycleGPU(t *testing.T) {
	requireUITests(t)
	var tr *Tray
	var createErr, menuErr error
	Do(func() {
		tr, createErr = NewTray("SnipGlyph Test", []MenuItem{
			{Text: "截图 OCR", Shortcut: "Win+Alt+Shift+C"},
			{},
			{Text: "退出"},
		})
		if createErr == nil {
			menuErr = tr.SetMenu([]MenuItem{{Text: "设置"}})
		}
	})
	if createErr != nil {
		t.Skipf("Shell_NotifyIconW unavailable in this test environment: %v", createErr)
	}
	if menuErr != nil {
		Do(func() { tr.Dispose() })
		t.Fatal(menuErr)
	}
	time.Sleep(100 * time.Millisecond)
	Do(func() { tr.Dispose() })
}

func TestPopupRTLTranslationGPU(t *testing.T) {
	requireUITests(t)
	var p *Popup
	var openErr error
	closed := make(chan struct{})
	Do(func() {
		p, openErr = NewPopup(PopupOptions{
			Title:       "SnipGlyph · Screenshot Translate",
			Anchor:      image.Rect(200, 200, 600, 300),
			Engines:     []string{"Google Translate"},
			TargetLang:  translate.Lang("fa"),
			OnTranslate: func(string, int) {},
			OnOpenMain:  func(string, string) {},
			OnClose:     func() { close(closed) },
		})
		if openErr == nil {
			p.setPinned(true)
		}
	})
	if openErr != nil {
		t.Fatal(openErr)
	}

	var loadingRTL, translatedRTL, errRTL, srcRTL bool
	var gotResultText string
	Do(func() {
		p.SetSource("GGGGGG is a test")
		srcRTL = p.source.RTL()
		p.SetResultLang(translate.Lang("fa"))
		p.ShowTranslating("English → Persian")
		loadingRTL = p.result.RTL()
	})
	time.Sleep(150 * time.Millisecond)

	Do(func() {
		p.SetTranslation("English → Persian", "GGGGGG یک آزمایش است")
		translatedRTL = p.result.RTL()
		gotResultText = p.result.Text()
	})
	time.Sleep(300 * time.Millisecond)

	Do(func() {
		p.win.RenderNow()
		snapWindowIfRequested(t, p.win, "popup_rtl.png")
		p.SetTranslationError("network error")
		errRTL = p.result.RTL()
		p.finishClose()
	})

	if srcRTL {
		t.Fatal("expected English source editor to stay LTR")
	}
	if loadingRTL {
		t.Fatal("expected loading placeholder in popup result to stay LTR")
	}
	if !translatedRTL {
		t.Fatal("expected Persian translation in popup result to use RTL")
	}
	if gotResultText != "GGGGGG یک آزمایش است" {
		t.Fatalf("result text = %q, want unmodified Persian translation", gotResultText)
	}
	if errRTL {
		t.Fatal("expected error message in popup result to reset to LTR")
	}

	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("popup OnClose did not fire")
	}
}
