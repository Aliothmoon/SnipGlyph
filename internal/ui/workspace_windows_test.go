//go:build windows

package ui

import (
	"context"
	"image"
	"image/color"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/winclip"
)

func clipFixture(t *testing.T) (*cliphist.Store, map[string]int64) {
	t.Helper()
	st, err := cliphist.Open(filepath.Join(t.TempDir(), "c.db"), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	pic := image.NewNRGBA(image.Rect(0, 0, 300, 200))
	for y := range 200 {
		for x := range 300 {
			pic.SetNRGBA(x, y, color.NRGBA{uint8(x % 255), uint8(y % 255), 180, 255})
		}
	}
	ids := map[string]int64{}
	for name, snap := range map[string]cliphist.Snapshot{
		"files": {Files: []string{`C:\Users\me\报告.docx`, `C:\Users\me\图.png`}},
		"image": {DIB: winclip.EncodeDIB(pic), Source: "SnippingTool.exe"},
		"rich":  {Text: "Hello world\r\nsecond line\r\nthird line", HTML: []byte("<b>Hello</b>"), Source: "chrome.exe"},
		"plain": {Text: "plain text 纯文本置顶条目\n统一工作台实时预览与内联编辑体验"},
	} {
		it, err := snap.Item()
		if err != nil {
			t.Fatal(err)
		}
		if ids[name], err = st.Record(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetPinned(ctx, ids["plain"], true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddTab(ctx, "常用"); err != nil {
		t.Fatal(err)
	}
	return st, ids
}

func TestWorkspaceUnifiedAllPagesGPU(t *testing.T) {
	requireUITests(t)

	clipStore, clipIDs := clipFixture(t)

	histStore, err := history.Open(filepath.Join(t.TempDir(), "h.db"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer histStore.Close()
	_, _ = histStore.Add(context.Background(), history.Entry{
		Kind:        history.Screenshot,
		Source:      "DirectComposition keeps resize smooth and tear-free.",
		Translation: "DirectComposition 让窗口缩放顺滑无撕裂。",
		Engine:      "baidu",
	})
	_, _ = histStore.Add(context.Background(), history.Entry{
		Kind:   history.OCR,
		Source: "SnipGlyph 离线 OneOCR 识别示例文本",
	})

	cfg := config.Default()
	cfg.Translate.Baidu = config.Baidu{AppID: "test_id", Key: "secret_key", Proxy: "socks5://127.0.0.1:1080"}

	type paste struct {
		id    int64
		plain bool
	}
	var pasted []paste
	var savedCfg *config.Config
	var savedAuto bool
	var ws *Workspace
	var wsErr error

	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			ClipRecording: true,
			PasteClip:     func(id int64, plain bool) { pasted = append(pasted, paste{id, plain}) },
			CopyClip:      func(int64) {},

			HistRecording: true,
			SearchHistory: func(ctx context.Context, query string, limit int) ([]history.Entry, int, error) {
				es, err := histStore.Search(ctx, query, limit)
				if err != nil {
					return nil, 0, err
				}
				n, err := histStore.Count(ctx)
				return es, n, err
			},
			DeleteHistory:  histStore.Delete,
			RestoreHistory: histStore.Restore,
			ClearHistory:   histStore.Clear,
			OpenEntryPopup: func(history.Entry) {},

			Engines: func() ([]string, int) { return []string{"百度翻译", "DeepL"}, 0 },
			TranslateText: func(_ context.Context, text string, _ int) (string, string, error) {
				return "英语 → 简体中文", "译文：" + text, nil
			},
			TriggerScreenshotOCR:       func() {},
			TriggerScreenshotTranslate: func() {},

			CurrentConfig:   func() config.Config { return cfg },
			AutostartStatus: func() bool { return true },
			SaveSettings: func(c config.Config, auto bool) ([]string, error) {
				savedCfg, savedAuto = &c, auto
				cfg = c
				return nil, nil
			},
			TestBaidu: func(context.Context, config.Baidu) (string, error) { return "你好", nil },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenQuickClip()
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() {
		if ws != nil {
			ws.Dispose()
		}
	})

	// 1. PageClipboard (quick paste mode + live preview card)
	time.Sleep(350 * time.Millisecond)
	var clipCount, selAfterDown int
	var firstClipID, editID int64
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_clip.png")
		clipCount = len(ws.clipP.items)
		if clipCount > 0 {
			firstClipID = ws.clipP.items[0].ID
		}
		ws.clipP.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x28}, theme.Current())
		selAfterDown = ws.clipP.sel
		ws.clipP.setSel(0, false)
		// Trigger inline clipboard text translation via Ctrl+T
		ws.clipP.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x54, Mods: host.Modifiers{Ctrl: true}}, theme.Current())
	})
	time.Sleep(220 * time.Millisecond)
	var inlineTrOpen bool
	var inlineTrText string
	Do(func() {
		inlineTrOpen = ws.clipP.trOpen
		inlineTrText = ws.clipP.trResultEd.Text()
		snapWindowIfRequested(t, ws.win, "workspace_clip_translated.png")
		ws.clipP.startEdit(clipIDs["plain"])
		editID = ws.clipP.editing
		ws.clipP.endEdit(false)
		ws.clipP.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x0D}, theme.Current())
	})
	if !inlineTrOpen || inlineTrText == "" {
		t.Fatalf("inline clipboard translate failed: open=%v text=%q", inlineTrOpen, inlineTrText)
	}
	if clipCount != 4 {
		t.Fatalf("clip items = %d, want 4", clipCount)
	}
	if firstClipID != clipIDs["plain"] {
		t.Fatalf("first item = %d, want pinned %d", firstClipID, clipIDs["plain"])
	}
	if selAfterDown != 1 {
		t.Fatalf("sel after Down = %d, want 1", selAfterDown)
	}
	if editID != clipIDs["plain"] {
		t.Fatalf("editing = %d, want %d", editID, clipIDs["plain"])
	}
	if len(pasted) != 1 || pasted[0].id != clipIDs["plain"] || pasted[0].plain {
		t.Fatalf("pasted = %+v, want [{%d false}]", pasted, clipIDs["plain"])
	}

	// 2. PageHistory + modal confirm dialog
	Do(func() { ws.OpenPage(PageHistory) })
	time.Sleep(350 * time.Millisecond)
	var histCount int
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_history.png")
		histCount = len(ws.histP.entries)
		ws.histP.clearBt.OnClick()
	})
	if histCount != 2 {
		t.Fatalf("history entries = %d, want 2", histCount)
	}
	time.Sleep(280 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_history_dialog.png")
		ws.confirm.Close(theme.Current())
	})

	// 3. PageTranslate workbench (prefilled + live translate)
	Do(func() {
		ws.OpenInTranslate("Argus-grade unified Fluent 2 workspace on DirectComposition.", "")
		ws.transP.startTranslate()
	})
	time.Sleep(350 * time.Millisecond)
	var trResult string
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_translate.png")
		trResult = ws.transP.result.Text()
	})
	if trResult == "" {
		t.Fatal("expected non-empty translation workbench result")
	}

	// 4. PageSettings (horizontal sub-tabs: General, Appearance, Hotkeys, Translate + Light Mica!)
	Do(func() { ws.OpenPage(PageSettings) })
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_settings_general.png")
		ws.setP.subTabs.SetTabs(ws.setP.subTabs.Labels, 1, theme.Current())
		ws.setP.subTabs.OnSelect(1)
	})
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_settings_appearance.png")
		ws.setP.subTabs.SetTabs(ws.setP.subTabs.Labels, 2, theme.Current())
		ws.setP.subTabs.OnSelect(2)
	})
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_settings_hotkeys.png")
		ws.setP.subTabs.SetTabs(ws.setP.subTabs.Labels, 3, theme.Current())
		ws.setP.subTabs.OnSelect(3)
	})
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_settings_translate.png")
	})
	for tab, name := range map[int]string{4: "capture", 5: "ai", 6: "viewer"} {
		Do(func() {
			ws.setP.subTabs.SetTabs(ws.setP.subTabs.Labels, tab, theme.Current())
			ws.setP.subTabs.OnSelect(tab)
		})
		time.Sleep(350 * time.Millisecond)
		Do(func() { snapWindowIfRequested(t, ws.win, "workspace_settings_"+name+".png") })
	}
	// A narrow window stacks controls that no longer fit beside their text.
	Do(func() {
		ws.setP.subTabs.SetTabs(ws.setP.subTabs.Labels, 0, theme.Current())
		ws.setP.subTabs.OnSelect(0)
		ws.win.ResizeDIP(660, 720)
	})
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		ws.setP.scroller.SetImmediate(900)
		ws.invalidate()
	})
	time.Sleep(200 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_settings_narrow.png")
		ws.win.ResizeDIP(workspaceDefaultW, workspaceDefaultH)
		ws.setP.subTabs.SetTabs(ws.setP.subTabs.Labels, 3, theme.Current())
		ws.setP.subTabs.OnSelect(3)
	})
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		// Collapse NavRail + switch to Light Mica live preview!
		ws.toggleNavCollapse()
		ApplyAppearance(config.Appearance{Theme: "light", Backdrop: "mica", Accent: "system", Animations: "auto"})
	})
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_light_collapsed.png")
		ApplyAppearance(cfg.Appearance)
		ws.setP.save()
	})

	if savedCfg == nil || !savedAuto || savedCfg.Translate.Baidu.AppID != "test_id" {
		t.Fatalf("unexpected saved settings: cfg=%+v auto=%v", savedCfg, savedAuto)
	}
}

func TestWorkspaceEmptyStatesGPU(t *testing.T) {
	requireUITests(t)
	clipStore, err := cliphist.Open(filepath.Join(t.TempDir(), "c.db"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer clipStore.Close()
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			ClipRecording: true,
			HistRecording: true,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageClipboard)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	for _, pg := range []struct {
		page Page
		name string
	}{{PageClipboard, "clip"}, {PageHistory, "history"}, {PageTranslate, "translate"}, {PageTrayWindows, "tray"}} {
		Do(func() { ws.OpenPage(pg.page) })
		time.Sleep(350 * time.Millisecond)
		Do(func() { snapWindowIfRequested(t, ws.win, "workspace_empty_"+pg.name+".png") })
	}
}

func TestSettingsAutosaveGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	saves := 0
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			CurrentConfig: func() config.Config { return cfg },
			SaveSettings: func(c config.Config, _ bool) ([]string, error) {
				saves++
				cfg = c
				return nil, nil
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	flip := func(tg *widget.Toggle) {
		tg.SetChecked(!tg.Checked, theme.Current())
		tg.OnChange(tg.Checked)
	}

	// 1. Quick repeated clicks settle into one save shortly after the last one.
	var hist0 bool
	Do(func() {
		hist0 = cfg.History.Enabled
		flip(ws.setP.histTog)
		flip(ws.setP.histTog)
		flip(ws.setP.histTog)
	})
	time.Sleep(3 * settingsSaveSoon)
	var n int
	var histNow bool
	Do(func() { n, histNow = saves, cfg.History.Enabled })
	if n != 1 || histNow == hist0 {
		t.Fatalf("after three clicks: saves=%d history=%v, want 1 save with history=%v", n, histNow, !hist0)
	}

	// 2. A field that does not validate keeps its saved value and does not block the rest.
	var limit0 int
	var clip0 bool
	Do(func() {
		limit0, clip0 = cfg.Clipboard.Limit, cfg.Clipboard.Enabled
		ws.setP.clipLimitEd.SetText("5")
		flip(ws.setP.clipTog)
	})
	time.Sleep(3 * settingsSaveSoon)
	var limitNow int
	var clipNow, statusErr bool
	var status string
	Do(func() {
		limitNow, clipNow = cfg.Clipboard.Limit, cfg.Clipboard.Enabled
		status, statusErr = ws.setP.statusText, ws.setP.statusErr
	})
	if limitNow != limit0 || clipNow == clip0 {
		t.Fatalf("invalid limit: limit=%d clip=%v, want limit=%d clip=%v", limitNow, clipNow, limit0, !clip0)
	}
	if !statusErr || status != i18n.Current().SettingsClipboardLimitErr {
		t.Fatalf("status = %q (err=%v), want the clipboard limit error", status, statusErr)
	}

	// 3. Leaving the page saves an edit still waiting for the typing pause.
	Do(func() {
		ws.setP.clipLimitEd.SetText("500")
		ws.setP.scheduleSave(settingsSaveTyped)
		ws.SelectPage(PageClipboard)
		limitNow = cfg.Clipboard.Limit
	})
	if limitNow != 500 {
		t.Fatalf("limit after leaving = %d, want 500", limitNow)
	}

	// 4. Tab walks the controls in order; Space switches the focused toggle.
	tab := host.Event{Kind: host.EventKeyDown, VK: 0x09}
	shiftTab := tab
	shiftTab.Mods.Shift = true
	var autoBefore, autoAfter, ringShown bool
	var afterTab, afterBack widget.Focusable
	Do(func() {
		ws.SelectPage(PageSettings)
		ws.invalidate()
	})
	time.Sleep(200 * time.Millisecond)
	Do(func() {
		autoBefore = ws.setP.autoTog.Checked
		ws.handleEvent(tab) // language
		ws.handleEvent(tab) // autostart
		afterTab = ws.setP.focus.Current()
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x20})
		autoAfter = ws.setP.autoTog.Checked
		ringShown = ws.setP.focus.Visible()
		ws.invalidate()
	})
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_settings_focus.png")
		ws.handleEvent(shiftTab)
		afterBack = ws.setP.focus.Current()
	})
	if afterTab != widget.Focusable(ws.setP.autoTog) || autoAfter == autoBefore || !ringShown {
		t.Fatalf("Tab, Tab, Space: focus=%v toggled=%v ring=%v, want the autostart toggle switched with the ring", afterTab, autoAfter != autoBefore, ringShown)
	}
	if afterBack != widget.Focusable(ws.setP.langDD) {
		t.Fatalf("Shift+Tab: focus=%v, want the language dropdown", afterBack)
	}

	// 5. Ctrl+Tab cycles pages and wraps from the last to the first.
	ctrlTab := tab
	ctrlTab.Mods.Ctrl = true
	var page Page
	Do(func() {
		ws.handleEvent(ctrlTab)
		page = ws.page
	})
	if page != PageClipboard {
		t.Fatalf("Ctrl+Tab from Settings = page %d, want Clipboard", page)
	}

	// 6. The status bar chip pauses and resumes clipboard recording.
	Do(func() { ws.invalidate() })
	time.Sleep(200 * time.Millisecond)
	var recBefore, recAfter, cfgAfter bool
	var chip gfx.Rect
	Do(func() {
		recBefore, chip = ws.opts.ClipRecording, ws.recChipR
		ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: chip.X + chip.W/2, Y: chip.Y + chip.H/2})
		recAfter, cfgAfter = ws.opts.ClipRecording, cfg.Clipboard.Enabled
	})
	if chip.Empty() || recAfter == recBefore || cfgAfter != recAfter {
		t.Fatalf("chip %v: recording %v -> %v, saved %v; want it flipped and saved", chip, recBefore, recAfter, cfgAfter)
	}
}

// Index-Translate is on by default; turning it off hides its address and model
// rows, and turning it back on shows them and saves all three.
func TestSettingsIndexTranslateGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	if !cfg.Translate.Index.Enabled {
		t.Fatal("Index-Translate is off by default")
	}
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			CurrentConfig: func() config.Config { return cfg },
			SaveSettings: func(c config.Config, _ bool) ([]string, error) {
				cfg = c
				return nil, nil
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
			ws.setP.subTabs.SetTabs(ws.setP.subTabs.Labels, 3, theme.Current())
			ws.setP.subTabs.OnSelect(3)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })

	hasRow := func(ed any) bool {
		for _, r := range ws.setP.buildRows(nil) {
			if r.ed == ed {
				return true
			}
		}
		return false
	}
	set := func(on bool) {
		tg := ws.setP.indexTog
		tg.SetChecked(on, theme.Current())
		tg.OnChange(on)
	}
	var hiddenOff bool
	Do(func() {
		set(false)
		hiddenOff = !hasRow(ws.setP.indexURL) && !hasRow(ws.setP.indexModel)
		set(true)
		ws.setP.indexModel.SetText("Index-Translate-9B")
	})
	if !hiddenOff {
		t.Fatal("address/model rows shown while Index-Translate is off")
	}
	time.Sleep(3 * settingsSaveTyped)
	var got config.IndexTranslate
	var shownOn bool
	Do(func() {
		got = cfg.Translate.Index
		shownOn = hasRow(ws.setP.indexURL) && hasRow(ws.setP.indexModel)
		ws.setP.scroller.SetImmediate(10000)
		ws.invalidate()
	})
	if !shownOn {
		t.Fatal("address/model rows missing while Index-Translate is on")
	}
	if want := (config.IndexTranslate{Enabled: true, Model: "Index-Translate-9B"}); got != want {
		t.Fatalf("saved %+v, want %+v", got, want)
	}
	time.Sleep(300 * time.Millisecond)
	Do(func() { snapWindowIfRequested(t, ws.win, "workspace_settings_index_translate.png") })
}

func TestTrayPopupMenuUnifiedGPU(t *testing.T) {
	requireUITests(t)
	tr := i18n.Current()
	menuItems := []MenuItem{
		{Text: tr.TrayOpenMain, Primary: true},
		{},
		{Text: tr.ActionScreenshotOCR, Shortcut: "Ctrl+Alt+A"},
		{Text: tr.ActionSilentOCR, Shortcut: "Ctrl+Alt+S"},
		{Text: tr.ActionScreenshotTranslate, Shortcut: "Ctrl+Alt+T"},
		{Text: tr.ActionInputTranslate, Shortcut: "Ctrl+Alt+I"},
		{Text: tr.ActionClipboardHistory, Shortcut: "Alt+V"},
		{},
		{Text: tr.TrayHistory},
		{Text: tr.TraySettings},
		{},
		{Text: tr.TrayReload},
		{Text: tr.TrayOpenConfigDir},
		{Text: tr.TrayOpenLogDir},
		{},
		{Text: tr.TrayExit},
	}

	built := BuildTrayWidgetItems(menuItems)
	for _, it := range built {
		if !it.Separator && it.Icon == 0 {
			t.Errorf("tray menu item %q is missing a unified vector icon", it.Text)
		}
	}

	var menuErr error
	Do(func() {
		ApplyAppearance(config.Appearance{Theme: "dark", Backdrop: "mica", Accent: "system", Animations: "auto"})
		menuErr = widget.ShowPopupMenu(image.Pt(600, 620), built, nil)
	})
	if menuErr != nil {
		t.Fatal(menuErr)
	}
	time.Sleep(250 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, widget.ActiveMenuWindow(), "tray_menu_dark.png")
		widget.DismissActiveMenu()
	})

	Do(func() {
		ApplyAppearance(config.Appearance{Theme: "light", Backdrop: "mica", Accent: "system", Animations: "auto"})
		menuErr = widget.ShowPopupMenu(image.Pt(600, 620), built, nil)
	})
	if menuErr != nil {
		t.Fatal(menuErr)
	}
	time.Sleep(250 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, widget.ActiveMenuWindow(), "tray_menu_light.png")
		// Test smooth animated dismiss + rapid mid-fade reversal on reused menu window
		widget.DismissActiveMenuAnimated()
	})
	time.Sleep(45 * time.Millisecond)
	Do(func() {
		if err := widget.ShowPopupMenu(image.Pt(600, 620), built, nil); err != nil {
			menuErr = err
		}
	})
	if menuErr != nil {
		t.Fatal(menuErr)
	}
	time.Sleep(200 * time.Millisecond)
	var reopened bool
	Do(func() {
		reopened = widget.IsMenuOpen()
		widget.DisposeMenuCache()
		ApplyAppearance(config.Default().Appearance)
	})
	if !reopened {
		t.Fatal("expected reused tray menu to smoothly reverse back open mid-fade")
	}
}

func TestDeleteUndoGPU(t *testing.T) {
	requireUITests(t)
	clipStore, ids := clipFixture(t)
	histStore, err := history.Open(filepath.Join(t.TempDir(), "h.db"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer histStore.Close()
	for _, s := range []string{"first entry", "second entry"} {
		if _, err := histStore.Add(context.Background(), history.Entry{Kind: history.Input, Source: s}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			ClipRecording: true,
			HistRecording: true,
			SearchHistory: func(ctx context.Context, query string, limit int) ([]history.Entry, int, error) {
				es, err := histStore.Search(ctx, query, limit)
				if err != nil {
					return nil, 0, err
				}
				n, err := histStore.Count(ctx)
				return es, n, err
			},
			DeleteHistory:  histStore.Delete,
			RestoreHistory: histStore.Restore,
			Engines:        func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig:  func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageClipboard)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)

	clipHas := func(id int64) (n int, found bool) {
		for _, it := range ws.clipP.items {
			found = found || it.ID == id
		}
		return len(ws.clipP.items), found
	}
	ctrlZ := host.Event{Kind: host.EventKeyDown, VK: 'Z', Mods: host.Modifiers{Ctrl: true}}

	// 1. A deleted clipboard item is gone at once and comes back with Ctrl+Z.
	var n0, n int
	var found, active bool
	Do(func() {
		n0, _ = clipHas(ids["rich"])
		ws.clipP.deleteItem(ids["rich"])
	})
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		n, found = clipHas(ids["rich"])
		active = ws.undoActive()
		snapWindowIfRequested(t, ws.win, "workspace_undo_clip.png")
	})
	if found || n != n0-1 || !active {
		t.Fatalf("after delete: %d items (was %d), still listed=%v, undo offered=%v", n, n0, found, active)
	}
	Do(func() { ws.handleEvent(ctrlZ) })
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		n, found = clipHas(ids["rich"])
		active = ws.undoActive()
	})
	if !found || n != n0 || active {
		t.Fatalf("after Ctrl+Z: %d items (want %d), listed=%v, bar still up=%v", n, n0, found, active)
	}

	// 2. The offer expires by itself, but not while the pointer rests on the bar.
	undoTimeout = 300 * time.Millisecond
	defer func() { undoTimeout = 5 * time.Second }()
	Do(func() { ws.clipP.deleteItem(ids["image"]) })
	time.Sleep(250 * time.Millisecond)
	Do(func() {
		r := ws.undo.rect
		ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: r.X + 10, Y: r.Y + r.H*0.5})
	})
	time.Sleep(400 * time.Millisecond)
	Do(func() { active = ws.undoActive() })
	if !active {
		t.Fatal("the offer expired while the pointer rested on the bar")
	}
	Do(func() { ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: 5, Y: 5}) })
	time.Sleep(1800 * time.Millisecond)
	Do(func() { active = ws.undoActive() })
	if active {
		t.Fatal("the offer did not expire once the pointer left the bar")
	}
	undoTimeout = 5 * time.Second

	// 3. History: delete and undo restore the entry in place; switching pages withdraws the offer.
	Do(func() { ws.OpenPage(PageHistory) })
	time.Sleep(350 * time.Millisecond)
	entryIDs := func() (out []int64) {
		for _, e := range ws.histP.entries {
			out = append(out, e.ID)
		}
		return out
	}
	var before, after []int64
	Do(func() {
		before = entryIDs()
		ws.histP.deleteCurrent()
	})
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		after = entryIDs()
		active = ws.undoActive()
		snapWindowIfRequested(t, ws.win, "workspace_undo_history.png")
	})
	if len(after) != len(before)-1 || !active {
		t.Fatalf("history after delete: %v (was %v), undo offered=%v", after, before, active)
	}
	Do(func() { ws.handleEvent(ctrlZ) })
	time.Sleep(300 * time.Millisecond)
	Do(func() { after = entryIDs() })
	if len(after) != len(before) || after[0] != before[0] || after[1] != before[1] {
		t.Fatalf("history after Ctrl+Z: %v, want %v", after, before)
	}
	Do(func() { ws.histP.deleteCurrent() })
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		ws.SelectPage(PageClipboard)
		active = ws.undoActive()
	})
	if active {
		t.Fatal("switching pages must withdraw the undo offer")
	}
}

func TestTooltipsFollowPointerGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			ClipRecording: true,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageHistory)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)
	move := func(x, y float32) host.Event { return host.Event{Kind: host.EventMouseMove, X: x, Y: y} }

	// A titlebar button shows its tooltip, and the tooltip goes once the pointer leaves it.
	var tip, want string
	Do(func() {
		r := ws.pinBt.Bounds
		want = ws.pinBt.Tooltip
		ws.handleEvent(move(r.X+r.W*0.5, r.Y+r.H*0.5))
		tip = ws.tooltip.Text()
	})
	if want == "" || tip != want {
		t.Fatalf("hovering the pin button: tooltip %q, want %q", tip, want)
	}
	Do(func() {
		ws.handleEvent(move(ws.pageR.X+ws.pageR.W*0.5, ws.pageR.Y+ws.pageR.H*0.5))
		tip = ws.tooltip.Text()
	})
	if tip != "" {
		t.Fatalf("tooltip %q stayed after the pointer left its button", tip)
	}

	// A page button (clipboard export) shows its tooltip too.
	Do(func() { ws.OpenPage(PageClipboard) })
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		r := ws.clipP.exportBt.Bounds
		want = ws.clipP.exportBt.Tooltip
		ws.handleEvent(move(r.X+r.W*0.5, r.Y+r.H*0.5))
		tip = ws.tooltip.Text()
	})
	if tip != want {
		t.Fatalf("hovering the export button: tooltip %q, want %q", tip, want)
	}

	// Icon-only controls name themselves: the close button, a row's delete action, the
	// new-tab button and the search box's clear button.
	type iconCase struct {
		name string
		at   func() gfx.Rect
		want string
	}
	for _, c := range []iconCase{
		{"close", func() gfx.Rect { return ws.closeBt.Bounds }, "关闭"},
		{"row delete", func() gfx.Rect {
			_, _, _, delR := ws.clipP.rowActionRects(ws.clipP.items[0], ws.clipP.rowRectInView(0))
			return delR
		}, "删除"},
		{"new tab", func() gfx.Rect { return ws.clipP.tabs.AddBounds() }, "新建标签"},
		{"search clear", func() gfx.Rect {
			ws.search.SetText("x")
			r := ws.search.Bounds()
			return gfx.Rect{X: r.Right() - 29, Y: r.Y + (r.H-24)*0.5, W: 24, H: 24}
		}, "清除"},
	} {
		Do(func() {
			r := c.at()
			ws.handleEvent(move(r.X+r.W*0.5, r.Y+r.H*0.5))
			tip = ws.tooltip.Text()
			ws.handleEvent(move(ws.pageR.X+ws.pageR.W*0.5, ws.pageR.Bottom()-4))
		})
		if tip != c.want {
			t.Fatalf("hovering %s: tooltip %q, want %q", c.name, tip, c.want)
		}
	}
	Do(func() { ws.search.SetText("") })

	// Collapsed to icons, the rail names the hovered page beside it, with its shortcut.
	Do(func() { ws.toggleNavCollapse() })
	time.Sleep(350 * time.Millisecond)
	Do(func() {
		ws.handleEvent(move(ws.navR.X+28, ws.navR.Y+4+40+18)) // the second item: file search
		tip = ws.tooltip.Text()
	})
	if want := ws.nav.Items[PageFileSearch].Label; tip != want {
		t.Fatalf("collapsed rail tooltip %q, want %q", tip, want)
	}
	time.Sleep(650 * time.Millisecond)
	Do(func() {
		ws.invalidate()
	})
	time.Sleep(100 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, ws.win, "workspace_nav_tooltip.png")
		ws.toggleNavCollapse()
	})
}

func TestPageKeyboardFocusGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	histStore, err := history.Open(filepath.Join(t.TempDir(), "h.db"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer histStore.Close()
	if _, err := histStore.Add(context.Background(), history.Entry{Kind: history.Input, Source: "entry"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	translated := 0
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore: clipStore,
			SearchHistory: func(ctx context.Context, query string, limit int) ([]history.Entry, int, error) {
				es, err := histStore.Search(ctx, query, limit)
				return es, len(es), err
			},
			Engines: func() ([]string, int) { return []string{"百度翻译"}, 0 },
			TranslateText: func(_ context.Context, text string, _ int) (string, string, error) {
				translated++
				return "", "译文：" + text, nil
			},
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenInTranslate("hello", "")
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)
	tab := func(shift bool) host.Event {
		return host.Event{Kind: host.EventKeyDown, VK: 0x09, Mods: host.Modifiers{Shift: shift}}
	}
	key := func(vk uint32) host.Event { return host.Event{Kind: host.EventKeyDown, VK: vk} }

	// Translate: Tab leaves the source text for the card's buttons, Shift+Tab walks back into
	// the text and on to the toolbar, and Enter presses the focused Translate button.
	var cur widget.Focusable
	var srcFocused bool
	Do(func() {
		ws.transP.source.Focus(ws.win, true, true)
		ws.handleEvent(tab(false))
		cur, srcFocused = ws.transP.focus.Current(), ws.transP.source.Focused()
	})
	if cur != widget.Focusable(&ws.transP.clearSrc) || srcFocused {
		t.Fatalf("Tab from the source text: focus %T, source still focused=%v; want the clear button", cur, srcFocused)
	}
	Do(func() {
		ws.handleEvent(tab(true))
		srcFocused = ws.transP.source.Focused()
		ws.handleEvent(tab(true))
		cur = ws.transP.focus.Current()
	})
	if !srcFocused || cur != widget.Focusable(&ws.transP.translBt) {
		t.Fatalf("Shift+Tab twice: source focused on the way=%v, then focus %T; want the Translate button", srcFocused, cur)
	}
	Do(func() { snapWindowIfRequested(t, ws.win, "workspace_translate_focus.png") })
	Do(func() { ws.handleEvent(key(0x0D)) })
	time.Sleep(300 * time.Millisecond)
	if translated != 1 {
		t.Fatalf("Enter on the focused Translate button ran %d translations, want 1", translated)
	}

	// History: Tab walks the header buttons, then the list, then the detail; switching
	// pages drops the ring.
	Do(func() { ws.OpenPage(PageHistory) })
	time.Sleep(350 * time.Millisecond)
	var order []widget.Focusable
	Do(func() {
		for range 4 {
			ws.handleEvent(tab(false))
			order = append(order, ws.histP.focus.Current())
		}
		snapWindowIfRequested(t, ws.win, "workspace_history_focus.png")
	})
	want := []widget.Focusable{&ws.histP.exportBt, &ws.histP.clearBt, &ws.histP.listFocus, &ws.histP.copySrcBt}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("history Tab %d: focus %T, want %T", i+1, order[i], want[i])
		}
	}
	Do(func() {
		ws.SelectPage(PageTranslate)
		ws.SelectPage(PageHistory)
		cur = ws.histP.focus.Current()
	})
	if cur != nil {
		t.Fatal("leaving the page must drop its keyboard focus")
	}
}

func TestClippedTextTooltipGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)

	long := "常用目录模式 · 正在扫描桌面、文档、下载与图片文件夹中的全部文件"
	var n int
	var tip string
	Do(func() {
		th := theme.Current()
		st := gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true}
		ws.clipTips.reset()
		r := gfx.Rect{X: 300, Y: 300, W: 120, H: 18}
		ws.clipTips.note("短文本", r, gfx.Rect{}, st)
		ws.clipTips.note(long, r, gfx.Rect{}, st)
		ws.clipTips.note(long, gfx.Rect{X: 300, Y: 900, W: 120, H: 18}, gfx.Rect{X: 0, Y: 0, W: 800, H: 600}, st) // scrolled away
		n = len(ws.clipTips.items)
		ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: 320, Y: 309})
		tip = ws.tooltip.Text()
	})
	if n != 1 {
		t.Fatalf("noted %d clipped texts, want 1 (text that fits and text off screen are skipped)", n)
	}
	if tip != long {
		t.Fatalf("hovering clipped text: tooltip %q, want the whole text", tip)
	}
}

func TestClipNotesGPU(t *testing.T) {
	requireUITests(t)
	clipStore, ids := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			ClipRecording: true,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageClipboard)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)

	noteOf := func(id int64) (string, bool) {
		for _, it := range ws.clipP.items {
			if it.ID == id {
				return it.Note, true
			}
		}
		return "", false
	}

	// Shift+F2 opens the note prompt for the selected item; confirming saves the note.
	var prompting bool
	Do(func() {
		for i, it := range ws.clipP.items {
			if it.ID == ids["rich"] {
				ws.clipP.setSel(i, false)
			}
		}
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x71, Mods: host.Modifiers{Shift: true}})
		prompting = ws.clipP.onPrompt != nil
		ws.clipP.promptEd.SetText("周报模板 第二版")
		ws.clipP.endPrompt(true)
	})
	if !prompting {
		t.Fatal("Shift+F2 did not open the note prompt")
	}
	time.Sleep(300 * time.Millisecond)
	var note, noteBtText, noteBtTip string
	var noteBtShown bool
	Do(func() {
		note, _ = noteOf(ids["rich"])
		noteBtText, noteBtTip = ws.clipP.noteBt.Text, ws.clipP.noteBt.Tooltip
		noteBtShown = !ws.clipP.noteBt.Bounds.Empty()
		snapWindowIfRequested(t, ws.win, "workspace_clip_note.png")
	})
	if note != "周报模板 第二版" {
		t.Fatalf("note after the prompt = %q", note)
	}
	if !noteBtShown {
		t.Error("the footer has no note button")
	}
	if noteBtText != note && noteBtTip != note {
		t.Errorf("footer note button shows neither the note as text (%q) nor as tooltip (%q)", noteBtText, noteBtTip)
	}

	// The note is a search term.
	Do(func() {
		ws.search.SetText("周报")
		ws.clipP.onSearchChanged("周报")
	})
	time.Sleep(400 * time.Millisecond)
	var n int
	var found bool
	Do(func() {
		n = len(ws.clipP.items)
		_, found = noteOf(ids["rich"])
	})
	if n != 1 || !found {
		t.Fatalf("searching the note found %d items (item present=%v), want just the noted one", n, found)
	}

	// An empty answer removes the note.
	Do(func() {
		ws.search.SetText("")
		ws.clipP.onSearchChanged("")
	})
	time.Sleep(400 * time.Millisecond)
	Do(func() {
		for i, it := range ws.clipP.items {
			if it.ID == ids["rich"] {
				ws.clipP.setSel(i, false)
				ws.clipP.editNote(it)
			}
		}
		ws.clipP.promptEd.SetText("")
		ws.clipP.endPrompt(true)
	})
	time.Sleep(300 * time.Millisecond)
	Do(func() { note, _ = noteOf(ids["rich"]) })
	if note != "" {
		t.Fatalf("note after clearing = %q, want none", note)
	}
}

// Auto-translate keeps up with typing: text added while a slow translation runs is
// translated too, instead of the result staying on the old text.
func TestAutoTranslateFollowsTextTypedDuringARequest(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	firstGate := make(chan struct{})
	var mu sync.Mutex
	var calls []string
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"百度翻译"}, 0 },
			TranslateText: func(ctx context.Context, text string, _ int) (string, string, error) {
				mu.Lock()
				calls = append(calls, text)
				first := len(calls) == 1
				mu.Unlock()
				if first {
					select { // the first request is slow
					case <-firstGate:
					case <-ctx.Done():
						return "", "", ctx.Err()
					}
				}
				return "", "译文：" + text, nil
			},
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenInTranslate("", "")
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	defer close(firstGate)
	time.Sleep(300 * time.Millisecond)

	Do(func() {
		ws.transP.autoTransOn = true
		ws.transP.source.SetText("Hello")
		ws.transP.scheduleAutoTranslate() // what typing does through OnChange
	})
	time.Sleep(800 * time.Millisecond) // debounce, then the first request hangs
	Do(func() {
		ws.transP.source.SetText("Hello world")
		ws.transP.scheduleAutoTranslate()
	})
	time.Sleep(900 * time.Millisecond)

	var result string
	Do(func() { result = ws.transP.result.Text() })
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if len(got) != 2 || got[1] != "Hello world" {
		t.Fatalf("requests = %q, want Hello then Hello world", got)
	}
	if result != "译文：Hello world" {
		t.Fatalf("result = %q, want the translation of the new text", result)
	}

	// Nothing changed: the debounce does not send the same text again.
	Do(func() { ws.transP.scheduleAutoTranslate() })
	time.Sleep(800 * time.Millisecond)
	mu.Lock()
	n := len(calls)
	mu.Unlock()
	if n != 2 {
		t.Fatalf("%d requests after an unchanged debounce, want 2", n)
	}
}

// Switching image-host profiles shows the chosen profile in the dropdown as well as in the
// editors, and keeps the edits made to the profile left behind.
func TestS3ProfileSwitchShowsTheChosenProfile(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	cfg.Suite.Cloud.Profiles = []config.CloudProfile{{ID: "a", Name: "Alpha", Bucket: "ba"}, {ID: "b", Name: "Beta", Bucket: "bb"}}
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		p := ws.setP
		if len(p.s3Profiles) != 2 {
			t.Errorf("settings loaded %d profiles, want 2", len(p.s3Profiles))
			return
		}
		p.s3BucketEd.SetText("edited-a")
		p.s3ProfDD.Selected = 1
		p.s3ProfDD.OnChange(1)
		if p.s3ProfDD.Selected != 1 || p.s3NameEd.Text() != "Beta" {
			t.Errorf("after choosing Beta the dropdown shows %d and the editor %q, want 1 and Beta", p.s3ProfDD.Selected, p.s3NameEd.Text())
		}
		if p.s3Profiles[0].Bucket != "edited-a" {
			t.Errorf("the edit to Alpha was lost: %+v", p.s3Profiles[0])
		}
		p.s3ProfDD.Selected = 0
		p.s3ProfDD.OnChange(0)
		if p.s3ProfDD.Selected != 0 || p.s3NameEd.Text() != "Alpha" || p.s3BucketEd.Text() != "edited-a" {
			t.Errorf("switching back shows %d / %q / %q", p.s3ProfDD.Selected, p.s3NameEd.Text(), p.s3BucketEd.Text())
		}
	})
}

func TestSettingsAIDeepSeekDefaultEndpoint(t *testing.T) {
	cfg := config.Default()
	ws := &Workspace{opts: WorkspaceOptions{
		CurrentConfig: func() config.Config { return cfg },
	}}
	p := newSettingsPage(ws)
	t.Cleanup(func() {
		p.cancelPending()
		ws.disposed = true
	})
	p.reloadFromConfig()

	if len(p.aiProvModes) != 3 || pickMode(p.aiProvModes, p.aiProvDD.Selected) != string(ai.ProviderOpenAI) {
		t.Fatalf("initial AI provider = %q (modes=%v), want %q", pickMode(p.aiProvModes, p.aiProvDD.Selected), p.aiProvModes, ai.ProviderOpenAI)
	}
	if p.aiBaseURL.Text() != ai.DefaultBaseURL || p.aiModel.Text() != ai.DefaultModel {
		t.Fatalf("initial AI fields = (%q, %q), want (%q, %q)", p.aiBaseURL.Text(), p.aiModel.Text(), ai.DefaultBaseURL, ai.DefaultModel)
	}
}

func TestSettingsTranslationEngineSwitchingCustomLangAndStartMinimized(t *testing.T) {
	cfg := config.Default()
	ws := &Workspace{opts: WorkspaceOptions{
		CurrentConfig: func() config.Config { return cfg },
	}}
	p := newSettingsPage(ws)
	t.Cleanup(func() {
		p.cancelPending()
		ws.disposed = true
	})
	p.reloadFromConfig()

	hasEd := func(ed *text.Editor) bool {
		for _, r := range p.buildRows(nil) {
			if r.ed == ed {
				return true
			}
		}
		return false
	}
	hasTog := func(tg *widget.Toggle) bool {
		for _, r := range p.buildRows(nil) {
			if r.tog == tg {
				return true
			}
		}
		return false
	}

	// General tab includes Start minimized toggle and persists it.
	p.subTabs.Active = 0
	if !hasTog(p.startMinTog) {
		t.Fatal("General tab missing Start minimized toggle")
	}
	p.startMinTog.SetChecked(true, theme.Current())

	// Translation tab: default is Index-Translate; Baidu & Google rows are hidden.
	p.subTabs.Active = 3
	if !hasTog(p.indexTog) || hasTog(p.googleTog) || hasEd(p.baiduID) {
		t.Fatal("Translation tab should show only Index-Translate rows when engine=index")
	}
	hasIndexTest := false
	for _, r := range p.buildRows(nil) {
		for _, bt := range r.btns {
			if bt == &p.indexTestBt {
				hasIndexTest = true
			}
		}
	}
	if !hasIndexTest {
		t.Fatal("Index-Translate panel missing connection test button")
	}

	// Switching default engine dropdown to Google enables Google and shows only Google rows.
	p.engineDD.Selected = 1 // google
	p.engineDD.OnChange(1)
	if !p.googleTog.Checked {
		t.Fatal("selecting Google as default engine should enable Google Translate")
	}
	if !hasTog(p.googleTog) || !hasEd(p.googleURL) || hasTog(p.indexTog) || hasEd(p.baiduID) {
		t.Fatal("Translation tab should show only Google rows when engine=google")
	}

	// Switching to Baidu shows only Baidu rows.
	p.engineDD.Selected = 2 // baidu
	p.engineDD.OnChange(2)
	if !hasEd(p.baiduID) || !hasEd(p.baiduKey) || hasTog(p.googleTog) || hasTog(p.indexTog) {
		t.Fatal("Translation tab should show only Baidu rows when engine=baidu")
	}

	// Switch back to Google and configure custom language code "fa".
	p.engineDD.Selected = 1
	p.engineDD.OnChange(1)
	p.targetDD.Selected = len(p.langs) // custom
	if !hasEd(p.customTargetEd) {
		t.Fatal("custom language editor should appear when Custom language code is selected")
	}
	p.customTargetEd.SetText("fa")

	collected, problems := p.collect()
	if len(problems) > 0 {
		t.Fatalf("unexpected collect problems: %v", problems)
	}
	if !collected.StartMinimized {
		t.Fatal("StartMinimized not collected")
	}
	if collected.Translate.Engine != "google" || !collected.Translate.Google.Enabled {
		t.Fatalf("Google settings = engine:%q enabled:%v", collected.Translate.Engine, collected.Translate.Google.Enabled)
	}
	if collected.Translate.TargetLang != "fa" {
		t.Fatalf("TargetLang = %q, want fa", collected.Translate.TargetLang)
	}

	// Reloading saved custom language restores custom selection and code, and buildTargetLangs appends it.
	cfg = collected
	p.reloadFromConfig()
	if p.targetDD.Selected != len(p.langs) || p.customTargetEd.Text() != "fa" {
		t.Fatalf("reload custom target = (%d, %q), want (%d, fa)", p.targetDD.Selected, p.customTargetEd.Text(), len(p.langs))
	}
	if p.engineDD.Selected != 1 {
		t.Fatalf("reload engineDD.Selected = %d, want 1 (google)", p.engineDD.Selected)
	}
	if !p.startMinTog.Checked {
		t.Fatal("reload startMinTog = false, want true")
	}
	langs := buildTargetLangs(translate.Lang(cfg.Translate.TargetLang))
	if langs[len(langs)-1] != translate.Lang("fa") {
		t.Fatalf("buildTargetLangs did not append custom code fa: %v", langs)
	}
}

func TestTranslatePageInlineCustomLanguageCode(t *testing.T) {
	cfg := config.Default()
	ws := &Workspace{opts: WorkspaceOptions{
		CurrentConfig: func() config.Config { return cfg },
		Engines:       func() ([]string, int) { return []string{"Google"}, 0 },
	}}
	p := newTranslatePage(ws)
	t.Cleanup(p.close)

	p.layout(gfx.Rect{X: 0, Y: 0, W: 820, H: 520})
	if !p.customLangEd.Bounds().Empty() {
		t.Fatal("customLangEd should be hidden until Custom is selected")
	}

	// Select "自定义…" directly in Translate Workbench without touching Settings.
	customIdx := len(p.targetLangs)
	p.targetDD.Selected = customIdx
	p.targetDD.OnChange(customIdx)
	if !p.isCustomTarget() || p.customLangEd.Bounds().Empty() {
		t.Fatal("selecting Custom should reveal customLangEd in toolbar")
	}
	if got := p.selectedTarget(); got != translate.Auto {
		t.Fatalf("empty custom target = %q, want auto", got)
	}

	p.customLangEd.SetText("fa")
	if got := p.selectedTarget(); got != translate.Lang("fa") {
		t.Fatalf("selectedTarget() = %q, want fa", got)
	}
	// Syncing targets preserves the inline custom selection.
	p.syncTargets()
	if !p.isCustomTarget() || p.selectedTarget() != translate.Lang("fa") {
		t.Fatalf("syncTargets reset custom target: isCustom=%v target=%q", p.isCustomTarget(), p.selectedTarget())
	}
}

func TestTranslatePageEmptyCustomCodeDoesNotTranslate(t *testing.T) {
	cfg := config.Default()
	calls := 0
	ws := &Workspace{opts: WorkspaceOptions{
		CurrentConfig: func() config.Config { return cfg },
		Engines:       func() ([]string, int) { return []string{"Google"}, 0 },
		TranslateText: func(context.Context, string, int) (string, string, error) {
			calls++
			return "", "", nil
		},
		TranslateTextStream: func(context.Context, string, int, translate.Lang, func(string)) (string, string, error) {
			calls++
			return "", "", nil
		},
	}}
	p := newTranslatePage(ws)
	t.Cleanup(p.close)
	p.source.SetText("hello")
	customIdx := len(p.targetLangs)
	p.targetDD.Selected = customIdx
	p.targetDD.OnChange(customIdx)

	p.startTranslate()
	p.autoTransOn = true
	p.scheduleAutoTranslate()
	if p.translating || p.debounceTm != nil || calls != 0 {
		t.Fatalf("Custom with no code must not translate: translating=%v debounce=%v calls=%d",
			p.translating, p.debounceTm != nil, calls)
	}
}

func TestTranslatePageKeepsPickedEngineAcrossSettingsSaves(t *testing.T) {
	cfg := config.Default()
	def := 0
	ws := &Workspace{opts: WorkspaceOptions{
		CurrentConfig: func() config.Config { return cfg },
		Engines:       func() ([]string, int) { return []string{"Index", "Google", "Baidu"}, def },
	}}
	p := newTranslatePage(ws)
	t.Cleanup(p.close)
	p.engineDD.Selected = 2 // picked Baidu in the workbench

	p.syncEnginesReset(true) // an unrelated setting was saved
	if p.engineDD.Selected != 2 {
		t.Fatalf("unrelated settings save moved the engine to %d, want 2", p.engineDD.Selected)
	}
	def = 1 // the default engine was changed in Settings
	p.syncEnginesReset(true)
	if p.engineDD.Selected != 1 {
		t.Fatalf("new default engine = %d, want 1", p.engineDD.Selected)
	}
}

// The clipboard page's inline translation lays an RTL target right to left, even
// when an untranslated Latin name outweighs the Persian words around it.
func TestClipInlineTranslateRTLGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	cfg.Translate.TargetLang = "fa"
	const persian = "Christopher Nolan Smith گفت"
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"Google"}, 0 },
			TranslateText: func(context.Context, string, int) (string, string, error) {
				return "", persian, nil
			},
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenQuickClip()
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)

	Do(func() {
		ws.clipP.setSel(0, false)
		ws.clipP.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x54, Mods: host.Modifiers{Ctrl: true}}, theme.Current())
	})
	time.Sleep(220 * time.Millisecond)

	var text string
	var rtl, clearedRTL bool
	Do(func() {
		text, rtl = ws.clipP.trResultEd.Text(), ws.clipP.trResultEd.RTL()
		snapWindowIfRequested(t, ws.win, "workspace_clip_translated_rtl.png")
		ws.clipP.clearInlineTranslate()
		clearedRTL = ws.clipP.trResultEd.RTL()
	})
	if text != persian {
		t.Fatalf("inline translation = %q, want %q", text, persian)
	}
	if !rtl {
		t.Fatal("inline translation into fa should be RTL")
	}
	if clearedRTL {
		t.Fatal("closing the inline translation should reset RTL")
	}
}
