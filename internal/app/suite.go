package app

import (
	"context"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/hook"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imglist"
	"SnipGlyph/internal/longshot"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/pin"
	"SnipGlyph/internal/recog"
	"SnipGlyph/internal/recorder"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/script"
	"github.com/tailscale/win"

	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/traymin"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/viewer"
	"SnipGlyph/internal/winclip"
)

type suiteState struct {
	pinMgr         *pin.Manager
	viewerMgr      *viewer.Manager
	trayMin        *traymin.Manager
	floatBall      *floatball.Controller
	globalHook     *hook.GlobalManager
	scriptEng      *script.Engine
	stopIPC        func()
	autoSaver      *save.AutoSaver
	gestureOverlay *gestureDragOverlay

	recMu         sync.Mutex
	activeRec     *recorder.LiveSession
	recSetup      *recorder.Setup // UI thread
	shotMode      capture.CaptureMode
	lastAnnotTool annotate.ToolKind
}

func (a *App) dataDir() string {
	if a.opts.DataDir != "" {
		return a.opts.DataDir
	}
	if a.opts.HistoryPath != "" {
		return filepath.Dir(a.opts.HistoryPath)
	}
	return a.opts.ConfigDir
}

// initSuite initializes the Pin Manager, Floating Ball, Global Mouse hook, AutoSaver,
// embedded goja JS Engine, and single-instance Named Pipe CLI IPC server.
func (a *App) initSuite() {
	dd := a.dataDir()

	// 1. Pin Manager (SQLite pins.db + 7 pin types + groups)
	pm, err := pin.NewManager(pin.ManagerOptions{
		StorePath:              filepath.Join(dd, "pins.db"),
		MaxHistory:             max(0, a.cfg.Suite.Pin.MaxClosedPerGroup),
		RestoreByCreated:       a.cfg.Suite.Pin.RestoreOrder == "created",
		RestoreOnStartup:       a.cfg.Suite.Pin.RestoreOnStartup,
		HideSourceOnWin:        a.cfg.Suite.Pin.HideSourceOnWinPin,
		UnpinnedShowsTaskbar:   a.cfg.Suite.Pin.UnpinnedShowsTaskbar,
		AutoShrinkOversized:    a.cfg.Suite.Pin.AutoShrinkOversized,
		AutoOCRSelect:          a.cfg.Suite.Pin.OCRSelectMode != "off",
		ZoomAnchor:             a.cfg.Suite.Pin.ZoomAnchor,
		DisableWheelToolResize: a.cfg.Suite.Capture.DisableWheelToolResize,
		Shortcuts:              a.cfg.Suite.BuildKeyTable(),
		Gestures:               a.cfg.Suite.BuildPinGestureTable(),
		OnOCR:                  func(img *image.NRGBA) { go a.openOCRForImage(img) },
		OnOCRResult: func(img *image.NRGBA) (ocr.Result, error) {
			if a.ocr == nil || img == nil {
				return ocr.Result{}, fmt.Errorf("ocr unavailable")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return a.ocr.Recognize(ctx, ocr.FromImage(img))
		},
		OnTranslate: func(img *image.NRGBA, txt string) { go a.openTranslateForImage(img, txt) },
		OnTableOCR: func(img *image.NRGBA) {
			ui.Do(func() { _, _ = recog.OpenTableWindow(img, a.buildAIClient(), a.recogCallbacks()) })
		},
		OnFormulaOCR: func(img *image.NRGBA) {
			ui.Do(func() { _, _ = recog.OpenFormulaWindow(img, a.buildAIClient(), a.recogCallbacks()) })
		},
		OnDocOCR: func(img *image.NRGBA) {
			ui.Do(func() { _, _ = recog.OpenDocumentWindow(img, a.buildAIClient(), a.recogCallbacks()) })
		},
		OnOpenStitch:  func(imgs []*image.NRGBA) { ui.Do(func() { a.openStitchImages(imgs...) }) },
		OnOpenSave:    func(img *image.NRGBA) { ui.Do(func() { a.openModernSave(img) }) },
		OnCloudUpload: func(img *image.NRGBA) { a.uploadImageToCloud(img) },
		OnToast:       func(msg string) { toast.Show(msg, image.Rectangle{}) },
	})
	if err != nil {
		slog.Warn("init pin manager failed", "err", err)
	} else {
		a.pinMgr = pm
	}

	// 2. AutoSaver
	a.autoSaver = save.NewAutoSaver()

	// 3. Desktop Floating Ball / Toolbar
	a.floatBall = floatball.NewController(a.cfg.Suite.FloatBall, floatball.Callbacks{
		OnAction: a.runFloatBallTool,
		OnDropFiles: func(paths []string, act string) {
			if len(paths) == 0 {
				return
			}
			a.routeFloatBallDrop(paths, act)
		},
		Shortcut:    a.floatBallToolShortcut,
		OnCustomize: func() { ui.Do(a.openFloatBallToolSettings) },
		OnConfigChange: func(fc floatball.Config) {
			a.mutateConfig(func(c *config.Config) { c.Suite.FloatBall = fc })
			if a.opts.ConfigPath != "" {
				_ = config.Save(a.opts.ConfigPath, a.cfg)
			}
		},
		OnToast: func(msg string) { toast.Show(msg, image.Rectangle{}) },
	})

	// 4. Global Mouse Gestures (10 actions)
	gmCfg := a.cfg.Suite.GlobalMouse
	if len(gmCfg.IgnoreProcesses) == 0 && len(a.cfg.Suite.ProcessIgnoreList) > 0 {
		gmCfg.IgnoreProcesses = a.cfg.Suite.ProcessIgnoreList
	}
	a.gestureOverlay = newGestureDragOverlay()
	a.globalHook = hook.StartGlobalManager(gmCfg, a.runGlobalMouseAction)
	a.globalHook.SetDragPreview(func(r capture.Rect, active bool) {
		if a.gestureOverlay != nil {
			a.gestureOverlay.Update(r, active)
		}
	})

	// 4.5 Unified GPU Fluent 2 Image Viewer Manager (single-instance reuse by default)
	a.viewerMgr = viewer.NewManager(
		viewerSettingsFromConfig(a.cfg.Suite.Viewer),
		a.cfg.Suite.BuildKeyTable(),
		viewer.Callbacks{
			OnPin: func(img *image.NRGBA) { a.pinImageSimple(img) },
			OnPinGIF: func(gifBytes []byte, title string) {
				if a.pinMgr != nil && len(gifBytes) > 0 {
					go func() { _ = a.pinMgr.PinDynamicBytes(".gif", title, gifBytes) }()
				}
			},
			OnOCR:        func(img *image.NRGBA) { go a.openOCRForImage(img) },
			OnTranslate:  func(img *image.NRGBA) { go a.openTranslateForImage(img, "") },
			OnEdit:       func(img *image.NRGBA) { a.openImageEditor(img, nil) },
			OnSave:       func(img *image.NRGBA) { a.openModernSave(img) },
			OnSaveSource: func(src save.ExportSource) { a.openModernSaveSource(src) },
			OnOpenBatch:  func(paths []string) { a.openWorkspaceCompress(paths) },
			OnOpenBench:  func(img *image.NRGBA, _ string) { a.openStitchImages(img) },
			OnOpenBBox:   a.openWorkspaceCoords,
			OnScanBarcode: func(img *image.NRGBA) {
				go a.openBarcodeForImage(img)
			},
			OnOpenSettings: func() { a.openSettings() },
			OnToast:        func(msg string) { toast.Show(msg, image.Rectangle{}) },
			OnWindowSizeSave: func(wDIP, hDIP int) {
				if wDIP >= 640 && hDIP >= 440 && (a.cfg.Suite.Viewer.WindowWidth != wDIP || a.cfg.Suite.Viewer.WindowHeight != hDIP) {
					a.mutateConfig(func(c *config.Config) {
						c.Suite.Viewer.WindowWidth = wDIP
						c.Suite.Viewer.WindowHeight = hDIP
					})
					_ = config.Save(a.opts.ConfigPath, a.cfg)
				}
			},
		},
	)

	// 5. Embedded goja JS Script Engine + Named Pipe IPC for `--view` / `--pin-file` / `-r` / `-f` CLI!
	a.scriptEng = script.NewEngine(&appScriptHost{app: a})
	a.stopIPC = script.StartIPCServer(func(req script.IPCRequest) script.IPCResponse {
		if req.MCPTool != "" {
			return a.handleMCPRequest(req)
		}
		type cliResult struct {
			out string
			err error
		}
		res, err := onUIWithin(time.Minute, func() (r cliResult) {
			if req.ViewOpen || len(req.ViewFiles) > 0 {
				if a.viewerMgr == nil {
					r.err = fmt.Errorf("image viewer unavailable")
				} else {
					_, r.err = a.viewerMgr.OpenFiles(req.ViewFiles, viewer.OpenOptions{
						Fullscreen:     req.ViewFullscreen,
						ForceNewWindow: req.ViewNewWindow,
						Slideshow:      req.ViewSlideshow,
					})
				}
			} else if len(req.PinFiles) > 0 {
				if a.pinMgr == nil {
					r.err = fmt.Errorf("pin manager unavailable")
				} else {
					r.err = a.pinMgr.PinPathsAuto(req.PinFiles)
				}
			} else if req.FilePath != "" {
				r.out, r.err = a.scriptEng.ExecFile(req.FilePath)
			} else if req.InlineCode != "" {
				r.out, r.err = a.scriptEng.ExecInline(req.InlineCode)
			}
			return r
		})
		if err == nil {
			err = res.err
		}
		out := res.out
		if err != nil {
			return script.IPCResponse{OK: false, Error: err.Error()}
		}
		return script.IPCResponse{OK: true, Output: out}
	})

	// Tray-minimized background windows manager (Traymond-style + live DWM preview)
	a.trayMin = traymin.NewManager(traymin.Options{
		StatePath:   filepath.Join(dd, "tray_windows.json"),
		LivePreview: a.cfg.Suite.TrayMin.LivePreview,
		OnChange: func() {
			if a.workspace != nil {
				a.workspace.RefreshTrayWindows()
			}
			if a.tray != nil {
				_ = a.tray.SetMenu(a.menu())
			}
		},
		OnOpenPage: func(id uint32) {
			a.openTrayWindowPage(id)
		},
		OnPinLive: func(hwnd uintptr, title string) {
			a.pinLiveTrayWindow(hwnd, title)
		},
		OnToast: func(msg string) {
			toast.Show(msg, image.Rectangle{})
		},
	})
}

func (a *App) onStartupReady() {
	if a.trayMin != nil {
		if n := a.trayMin.RecoverFromCrash(); n > 0 {
			toast.Show(i18n.Trf("已自动恢复上次异常退出前收纳的 %d 个窗口", n), image.Rectangle{})
		}
	}
	if a.pinMgr != nil && a.cfg.Suite.Pin.RestoreOnStartup {
		a.pinMgr.RestoreStartup()
	}
	if a.floatBall != nil {
		a.floatBall.ApplyConfig(a.cfg.Suite.FloatBall)
	}
	// Check for recoverable crashed recording sessions.
	recDir := filepath.Join(a.dataDir(), "recording_recovery")
	if recs := recorder.ListRecoverableSessions(recDir); len(recs) > 0 {
		if arch, err := recorder.OpenArchive(recs[0]); err == nil {
			_, _ = recorder.OpenPlaybackEditor(arch, a.recorderConfig(), recorder.Callbacks{
				OnPinDynamic: func(p string) {
					if a.pinMgr != nil {
						ui.Do(func() { _ = a.pinMgr.PinDynamicFile(p) })
					}
				},
				OnToast: func(msg string) { toast.Show(msg, image.Rectangle{}) },
			})
		}
	}
	// Silently migrate any legacy Explorer context menu command to the safe --pin-file form.
	if a.opts.Exe != "" {
		if err := hook.UpgradeExplorerContextMenuIfPresent(a.opts.Exe); err != nil {
			slog.Warn("upgrade explorer context menu command", "err", err)
		}
	}
	// Open Image Viewer requested on cold-start via --view or file association double-click.
	if (a.opts.StartupViewOpen || len(a.opts.StartupViewFiles) > 0) && a.viewerMgr != nil {
		a.openViewerFiles(a.opts.StartupViewFiles, viewer.OpenOptions{
			Fullscreen: a.opts.StartupViewFullscreen,
			Slideshow:  a.opts.StartupViewSlideshow,
		})
	}
	// Pin files requested on cold-start via --pin-file (never routed through JS eval).
	if len(a.opts.StartupPinFiles) > 0 && a.pinMgr != nil {
		if err := a.pinMgr.PinPathsAuto(a.opts.StartupPinFiles); err != nil {
			slog.Warn("startup pin files failed", "err", err)
			toast.Show(i18n.Tr("贴图失败：")+err.Error(), image.Rectangle{})
		}
	}
	// Run cold-start CLI `-r` / `-f` script if supplied.
	if a.scriptEng != nil {
		if a.opts.StartupScriptFile != "" {
			if _, err := a.scriptEng.ExecFile(a.opts.StartupScriptFile); err != nil {
				slog.Warn("startup script file failed", "err", err)
			}
		} else if a.opts.StartupScriptInline != "" {
			if _, err := a.scriptEng.ExecInline(a.opts.StartupScriptInline); err != nil {
				slog.Warn("startup script inline failed", "err", err)
			}
		}
	}
}

func (a *App) applySuiteConfig() {
	if a.pinMgr != nil {
		a.pinMgr.UpdateRuntimeConfig(
			a.cfg.Suite.BuildKeyTable(),
			a.cfg.Suite.BuildPinGestureTable(),
			a.cfg.Suite.Pin.AutoShrinkOversized,
			a.cfg.Suite.Capture.DisableWheelToolResize,
			a.cfg.Suite.Pin.RestoreOrder == "created",
			a.cfg.Suite.Pin.UnpinnedShowsTaskbar,
		)
		a.pinMgr.SetZoomAnchor(a.cfg.Suite.Pin.ZoomAnchor)
	}
	_ = ApplyEcoQoS(a.cfg.Suite.EcoQoS)
	if a.cfg.Suite.EcoQoS {
		TrimWorkingSet()
	}
	if a.viewerMgr != nil {
		a.viewerMgr.UpdateConfig(viewerSettingsFromConfig(a.cfg.Suite.Viewer), a.cfg.Suite.BuildKeyTable())
	}
	if a.trayMin != nil {
		a.trayMin.SetLivePreviewAndConvert(a.cfg.Suite.TrayMin.LivePreview)
	}
	if a.floatBall != nil {
		a.floatBall.ApplyConfig(a.cfg.Suite.FloatBall)
	}
	if a.globalHook != nil {
		gmCfg := a.cfg.Suite.GlobalMouse
		if len(gmCfg.IgnoreProcesses) == 0 && len(a.cfg.Suite.ProcessIgnoreList) > 0 {
			gmCfg.IgnoreProcesses = a.cfg.Suite.ProcessIgnoreList
		}
		a.globalHook.UpdateConfig(gmCfg)
	}
}

func (a *App) closeSuite() {
	if a.viewerMgr != nil {
		a.viewerMgr.CloseAll()
	}
	if a.trayMin != nil {
		a.trayMin.Dispose()
	}
	if a.stopIPC != nil {
		a.stopIPC()
	}
	if a.globalHook != nil {
		a.globalHook.Stop()
	}
	if a.gestureOverlay != nil {
		a.gestureOverlay.Close()
	}
	if a.floatBall != nil {
		a.floatBall.Close()
	}
	if a.pinMgr != nil {
		a.pinMgr.Close()
	}
}

// ---------- Capture, Pin, LongShot, Recorder & Recognition Actions ----------

func (a *App) defaultCaptureOptions() capture.SessionOptions {
	det := capture.DetectElements
	if !a.cfg.Suite.Capture.AutoDetectElements {
		det = capture.DetectNone
	}
	eff := capture.EffectNone
	effInt := 0
	switch strings.ToLower(strings.TrimSpace(a.cfg.Suite.Capture.DefaultEffect)) {
	case "shadow":
		eff = capture.EffectShadow
		effInt = 18
	case "border":
		eff = capture.EffectBorder
		effInt = 4
	}
	var initTool annotate.ToolKind
	if a.cfg.Suite.Capture.RememberAnnotTool {
		initTool = a.lastAnnotTool
	}
	return capture.SessionOptions{
		Mode:                   a.shotMode,
		DetectMode:             det,
		ElementMargin:          a.cfg.Suite.Capture.ElementMarginPx,
		ShowCursor:             a.cfg.Suite.Capture.IncludeCursor,
		AutoExpandOutside:      !a.cfg.Suite.Capture.ClampAnnotToSelection,
		DisableWheelToolResize: a.cfg.Suite.Capture.DisableWheelToolResize,
		ColorFormatIndex:       a.cfg.Suite.Capture.ColorFormatIndex,
		InitialTool:            initTool,
		Toolbar:                a.cfg.Suite.Capture.Toolbar,
		OnCustomizeToolbar:     func() { ui.Do(a.openCaptureToolbarSettings) },
		OnToolChange: func(t annotate.ToolKind) {
			a.lastAnnotTool = t
		},
		QuickAnnotPaddingPx: a.cfg.Suite.Capture.QuickAnnotPaddingPx,
		Shortcuts:           a.cfg.Suite.BuildKeyTable(),
		WatermarkText:       a.cfg.Suite.Capture.WatermarkText,
		OnWatermarkTextChange: func(txt string) {
			ui.Post(func() {
				if a.cfg.Suite.Capture.WatermarkText != txt {
					a.mutateConfig(func(c *config.Config) { c.Suite.Capture.WatermarkText = txt })
					if a.opts.ConfigPath != "" {
						_ = config.Save(a.opts.ConfigPath, a.cfg)
					}
				}
			})
		},
		ShowShortcutHints: true,
		QRAutoDetect:      true,
		LoupeMode:         "alt",
		MagZoom:           11,
		Effects: capture.EffectOptions{
			CornerRadius:    a.cfg.Suite.Capture.DefaultRoundRadius,
			Effect:          eff,
			EffectIntensity: effInt,
		},
		AutoMosaicOCR: func(bounds capture.Rect, bgra []byte) []annotate.TextBox {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			res, err := a.ocr.Recognize(ctx, ocr.Image{Width: bounds.Dx(), Height: bounds.Dy(), Pix: bgra})
			if err != nil {
				return nil
			}
			var boxes []annotate.TextBox
			for _, l := range res.Lines {
				b := recog.QuadBounds(l.Box)
				boxes = append(boxes, annotate.TextBox{
					Text: l.Text,
					Rect: annotate.RectF{X: float32(b.Min.X), Y: float32(b.Min.Y), W: float32(b.Dx()), H: float32(b.Dy())},
				})
			}
			return boxes
		},
	}
}

// acquireCaptureBusy atomically acquires the interactive capture lock, hides any
// in-flight global gesture frame, and suspends global mouse gestures + floating ball
// so interactive capture overlays and mouse gestures can never overlap or capture each other.
func (a *App) acquireCaptureBusy() (func(), bool) {
	if !a.busy.CompareAndSwap(false, true) {
		return nil, false
	}
	if a.globalHook != nil {
		a.globalHook.SetCaptureBusy(true)
	}
	if a.gestureOverlay != nil {
		a.gestureOverlay.HideImmediate()
	}
	if a.floatBall != nil {
		a.floatBall.SetCaptureActive(true)
	}
	return func() {
		if a.floatBall != nil {
			a.floatBall.SetCaptureActive(false)
		}
		if a.globalHook != nil {
			a.globalHook.SetCaptureBusy(false)
		}
		a.busy.Store(false)
	}, true
}

func (a *App) runInteractiveCapture(opts capture.SessionOptions) {
	releaseBusy, ok := a.acquireCaptureBusy()
	if !ok {
		return
	}
	defer releaseBusy()
	ui.Do(func() {
		if a.workspace != nil {
			a.workspace.SetCaptureActive(true)
		}
	})
	defer ui.Post(func() {
		if a.workspace != nil {
			a.workspace.SetCaptureActive(false)
		}
	})
	a.prepareDesktopForCapture(false)
	a.ocr.Warm()

	res, err := capture.RunInteractive(ui.Context(), opts)
	if err != nil {
		if err != capture.ErrCanceled && err != capture.ErrBusy {
			slog.Error("interactive capture failed", "err", err)
			toast.Show(i18n.Tr("截图失败: ")+err.Error(), image.Rectangle{})
		}
		return
	}
	slog.Info("interactive capture finished", "action", res.Action, "size", fmt.Sprintf("%dx%d", res.Bounds.Dx(), res.Bounds.Dy()))
	a.dispatchCaptureResult(res)
}

func (a *App) dispatchCaptureResult(res capture.SessionResult) {
	if res.Image != nil && a.cfg.Suite.Save.AutoSaveEnabled && a.autoSaver != nil {
		tmplPath := ""
		if a.cfg.Suite.Save.AutoSaveDir != "" {
			tmplPath = filepath.Join(a.cfg.Suite.Save.AutoSaveDir, a.cfg.Suite.Save.NameTemplate+"."+a.cfg.Suite.Save.DefaultFormat)
		}
		_, _ = a.autoSaver.MaybeSave(fmt.Sprintf("cap-%d", time.Now().UnixNano()), save.TriggerCopy, res.Image,
			save.Meta{Now: time.Now(), Width: res.Bounds.Dx(), Height: res.Bounds.Dy()},
			save.AutoSaveConfig{
				Enabled:      true,
				PathTemplate: tmplPath,
				Conflict:     save.ConflictSuffix,
				CleanupDays:  a.cfg.Suite.Save.AutoSaveDays,
				Quality:      a.cfg.Suite.Save.Quality,
				WriteEXIF:    a.cfg.Suite.Save.WriteEXIF,
			})
	}

	switch res.Action {
	case capture.ActionCopy:
		if res.Image != nil {
			anchor := image.Rect(res.Bounds.Left, res.Bounds.Top, res.Bounds.Right, res.Bounds.Bottom)
			winclip.SetImageAsync(res.Image, true, func(err error) {
				if err == nil {
					toast.Show(i18n.Tr("已复制截图到剪贴板"), anchor)
				}
			})
		}
	case capture.ActionPin:
		if res.Image != nil && a.pinMgr != nil {
			pinImg, pinDoc := resolveBaseAndDoc(res.Image, res.BaseImage, res.Doc)
			ui.Do(func() { _ = a.pinMgr.PinImage(pinImg, res.Bounds, pinDoc) })
		}
	case capture.ActionWindowPin:
		if a.pinMgr != nil && res.WindowHWND != 0 {
			ui.Do(func() { _ = a.pinMgr.PinWindowRegion(res.WindowHWND, res.Bounds) })
		} else if res.Image != nil && a.pinMgr != nil {
			pinImg, pinDoc := resolveBaseAndDoc(res.Image, res.BaseImage, res.Doc)
			ui.Do(func() { _ = a.pinMgr.PinImage(pinImg, res.Bounds, pinDoc) })
		}
	case capture.ActionSave:
		if res.Image != nil {
			ui.Do(func() { a.openModernSave(res.Image) })
		}
	case capture.ActionQuickSave:
		if res.Image != nil {
			a.quickSaveImage(res.Image)
		}
	case capture.ActionPrint:
		if res.Image != nil {
			go func() { _ = save.PrintImage(res.Image) }()
		}
	case capture.ActionOCR:
		if res.Image != nil {
			go a.openOCRForImage(res.Image)
		}
	case capture.ActionTranslate:
		if res.Image != nil {
			go a.openTranslateForImage(res.Image, "")
		}
	case capture.ActionTableOCR:
		if res.Image != nil {
			ui.Do(func() { _, _ = recog.OpenTableWindow(res.Image, a.buildAIClient(), a.recogCallbacks()) })
		}
	case capture.ActionFormulaOCR:
		if res.Image != nil {
			ui.Do(func() { _, _ = recog.OpenFormulaWindow(res.Image, a.buildAIClient(), a.recogCallbacks()) })
		}
	case capture.ActionDocOCR:
		if res.Image != nil {
			ui.Do(func() { _, _ = recog.OpenDocumentWindow(res.Image, a.buildAIClient(), a.recogCallbacks()) })
		}
	case capture.ActionLongShot:
		go a.startLongShot(res.Bounds)
	case capture.ActionRecord:
		go a.startRecorder(res.Bounds)
	case capture.ActionStitch:
		if res.Image != nil {
			ui.Do(func() { a.openStitchImages(res.Image) })
		}
	case capture.ActionEdit:
		if res.Image != nil {
			editImg, editDoc := resolveBaseAndDoc(res.Image, res.BaseImage, res.Doc)
			ui.Do(func() { a.openImageEditor(editImg, editDoc) })
		}
	case capture.ActionCloudUpload:
		if res.Image != nil {
			go a.uploadImageToCloud(res.Image)
		}
	case capture.ActionColorCopy:
		if res.ColorText != "" {
			txt := res.ColorText
			winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
				if err == nil {
					toast.Show(i18n.Tr("已复制颜色: ")+txt, image.Rectangle{})
				}
			})
		}
	case capture.ActionColorPin:
		if res.ColorText != "" && a.pinMgr != nil {
			col := res.ColorText
			ui.Do(func() {
				if err := a.pinMgr.PinColor(col); err != nil {
					toast.Show(i18n.Tr("贴色卡失败: ")+err.Error(), image.Rectangle{})
				}
			})
		}
	case capture.ActionCoordsCopy:
		if res.CoordsText != "" {
			winclip.SetTextAsync(res.CoordsText, winclip.WriteOptions{}, nil)
		}
	case capture.ActionQRCopy:
		if res.QRText != "" {
			txt := res.QRText
			winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
				if err == nil {
					toast.Show(i18n.Tr("已复制二维码: ")+txt, image.Rectangle{})
				}
			})
		} else if res.Image != nil && native.Available() {
			if hits, err := native.DecodeBarcodesBGRA(capture.NRGBAToBGRA(res.Image), res.Image.Bounds().Dx(), res.Image.Bounds().Dy(), false); err == nil && len(hits) > 0 {
				ui.Do(func() { _, _ = recog.OpenBarcodeWindow(hits, a.recogCallbacks()) })
			}
		}
	}
}

func (a *App) runCustomCapture() {
	lastRect, _ := capture.GlobalHistory.LastRect()
	_, _ = capture.OpenCustomDialog(capture.CustomDialogOptions{
		LastRect: lastRect,
		OnStart: func(rect capture.Rect, delaySec float64) {
			opts := a.defaultCaptureOptions()
			opts.InitialRect = rect
			opts.DelaySec = delaySec
			go a.runInteractiveCapture(opts)
		},
	})
}

func (a *App) runCaptureAndCopy() {
	opts := a.defaultCaptureOptions()
	opts.DoubleClickAction = capture.ActionCopy
	a.runInteractiveCapture(opts)
}

func (a *App) runPinClipboard() {
	if a.pinMgr == nil {
		slog.Warn("pin manager not initialized")
		return
	}
	if err := a.pinMgr.PinFromClipboard(context.Background()); err != nil {
		slog.Warn("pin clipboard failed", "err", err)
		toast.Show(i18n.Tr("贴图失败: ")+err.Error(), image.Rectangle{})
	}
}

func (a *App) runRestoreClosedPin() {
	if a.pinMgr != nil {
		if !a.pinMgr.RestoreLastClosed() {
			toast.Show(i18n.Tr("没有可恢复的已关闭贴图"), image.Rectangle{})
		}
	}
}

func (a *App) runSwitchPinGroup() {
	if a.pinMgr != nil {
		a.pinMgr.ShowGroupSwitcherHUD()
	}
}

func (a *App) runMinimizeToTray() {
	if a.trayMin == nil {
		return
	}
	if a.workspace != nil && a.workspace.ActuallyVisible() && host.ForegroundWindow() == a.workspace.HWND() {
		a.workspace.Hide()
		return
	}
	if err := a.trayMin.MinimizeForeground(); err != nil {
		toast.Show(err.Error(), image.Rectangle{})
	}
}

func (a *App) runRestoreAllTrayWindows() {
	if a.trayMin == nil {
		return
	}
	n := a.trayMin.RestoreAll()
	if n > 0 {
		toast.Show(i18n.Trf("已还原全部 %d 个托盘窗口", n), image.Rectangle{})
	}
}

func (a *App) openTrayWindowPage(id uint32) {
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open tray window page", "err", err)
		return
	}
	a.workspace.OpenTrayWindow(id)
}

func (a *App) pinLiveTrayWindow(hwnd uintptr, title string) {
	if a.pinMgr == nil || hwnd == 0 {
		return
	}
	if err := a.pinMgr.PinLiveWindow(win.HWND(hwnd), title); err != nil {
		toast.Show(i18n.Tr("无法打开画中画监控：")+err.Error(), image.Rectangle{})
	}
}

func (a *App) runGlobalMouseAction(action hook.GlobalMouseActionID, r capture.Rect) {
	if a.gestureOverlay != nil {
		a.gestureOverlay.HideImmediate()
	}
	if a.busy.Load() {
		return
	}
	img, bgra, err := capture.DirectGrab(r, a.cfg.Suite.Capture.IncludeCursor)
	if err != nil || img == nil {
		return
	}
	res := capture.SessionResult{Bounds: r, Image: img, Pix: bgra}
	switch action {
	case hook.ActionCapturePin:
		res.Action = capture.ActionPin
	case hook.ActionCaptureCopy:
		res.Action = capture.ActionCopy
	case hook.ActionCaptureOCR:
		res.Action = capture.ActionOCR
	case hook.ActionCaptureQuickSave:
		res.Action = capture.ActionQuickSave
	case hook.ActionCaptureTranslate:
		res.Action = capture.ActionTranslate
	case hook.ActionCaptureEdit:
		res.Action = capture.ActionEdit
	case hook.ActionCaptureSave:
		res.Action = capture.ActionSave
	case hook.ActionCaptureLongShot:
		res.Action = capture.ActionLongShot
	case hook.ActionCaptureGIF:
		res.Action = capture.ActionRecord
	case hook.ActionCaptureFormula:
		res.Action = capture.ActionFormulaOCR
	}
	a.dispatchCaptureResult(res)
}

// selectRegionForTool opens the dimmed-surround interactive box selector (auto-highlighting
// windows under the cursor or drag-framing any custom box; right-click / Esc cancels).
func (a *App) selectRegionForTool() (capture.Rect, bool) {
	releaseBusy, ok := a.acquireCaptureBusy()
	if !ok {
		return capture.Rect{}, false
	}
	defer releaseBusy()
	ui.Do(func() {
		if a.workspace != nil {
			a.workspace.SetCaptureActive(true)
		}
	})
	defer ui.Post(func() {
		if a.workspace != nil {
			a.workspace.SetCaptureActive(false)
		}
	})
	a.prepareDesktopForCapture(false)
	shot, err := capture.Select(ui.Context())
	if err != nil || shot.Bounds.Empty() {
		return capture.Rect{}, false
	}
	return shot.Bounds, true
}

func (a *App) selectAndStartLongShot() {
	if r, ok := a.selectRegionForTool(); ok {
		a.startLongShot(r)
	}
}

func (a *App) selectAndStartRecorder() {
	if r, ok := a.selectRegionForTool(); ok {
		a.startRecorder(r)
	}
}

func (a *App) startLongShot(r capture.Rect) {
	cfg := longshot.DefaultConfig()
	cfg.AutoTrim = a.cfg.Suite.LongShot.AutoTrim
	cfg.SingleKeyShortcuts = a.cfg.Suite.LongShot.SingleKeyShortcuts
	cfg.Shortcuts = a.cfg.Suite.BuildKeyTable()
	cfg.OnToast = func(msg string) { toast.Show(msg, image.Rectangle{}) }
	cfg.ExcludeToolbarWDA = a.cfg.Suite.LongShot.ExcludeToolbarWDA
	switch a.cfg.Suite.LongShot.EntryBehavior {
	case "horizontal":
		cfg.EntryBehavior = longshot.EntryHorizontal
		cfg.Direction = longshot.DirHorizontal
	case "manual":
		cfg.EntryBehavior = longshot.EntryManual
	case "buttons":
		cfg.EntryBehavior = longshot.EntryStartStopButtons
	}
	ui.Do(func() {
		_, _ = longshot.StartSession(r, cfg, longshot.Callbacks{
			OnCopy: func(img *image.NRGBA) { winclip.SetImageAsync(img, true, nil) },
			OnPin: func(img *image.NRGBA, rect capture.Rect) {
				if a.pinMgr != nil {
					ui.Do(func() { _ = a.pinMgr.PinImage(img, rect, nil) })
				}
			},
			OnEdit:      func(img *image.NRGBA) { ui.Do(func() { a.openImageEditor(img, nil) }) },
			OnOCR:       func(img *image.NRGBA) { go a.openOCRForImage(img) },
			OnQuickSave: func(img *image.NRGBA, st *longshot.Stitcher) string { return a.quickSaveStitcher(img, st) },
			OnToast:     func(msg string) { toast.Show(msg, image.Rectangle{}) },
		})
	})
}

func (a *App) recorderConfig() recorder.Config {
	rc := recorder.DefaultConfig()
	rc.FPS = max(5, a.cfg.Suite.Recorder.FPS)
	rc.DelaySec = max(0, a.cfg.Suite.Recorder.DelaySec)
	rc.RecordSystemAudio = a.cfg.Suite.Recorder.RecordSystemAudio
	rc.RecordMic = a.cfg.Suite.Recorder.RecordMic
	rc.RecordInputEvents = a.cfg.Suite.Recorder.RecordInputEvents
	rc.UseHardwareAccel = a.cfg.Suite.Recorder.UseHardwareAccel
	rc.RecoveryRootDir = filepath.Join(a.dataDir(), "recording_recovery")
	if a.cfg.Suite.Recorder.Mode == "quick_mp4" {
		rc.Mode = recorder.ModeQuickMP4
	}
	switch a.cfg.Suite.Recorder.Quality {
	case "light":
		rc.Quality = recorder.QualityLight
	case "original":
		rc.Quality = recorder.QualityOriginal
	}
	return rc
}

// startRecorder opens the recording setup panel for r; recording starts from there
// with the chosen settings, which become the next defaults.
func (a *App) startRecorder(r capture.Rect) {
	rc := a.recorderConfig()
	ui.Do(func() {
		if a.recSetup != nil {
			a.recSetup.Close()
		}
		a.recSetup, _ = recorder.OpenSetup(r, rc, recorder.SetupCallbacks{
			OnStart: func(rect capture.Rect, chosen recorder.Config) {
				a.recSetup = nil
				a.rememberRecorderConfig(chosen)
				a.beginRecording(rect, chosen)
			},
		})
	})
}

// recordNow starts recording r with the saved settings, skipping the setup panel.
func (a *App) recordNow(r capture.Rect) {
	rc := a.recorderConfig()
	ui.Do(func() { a.beginRecording(r, rc) })
}

// beginRecording starts recording r with rc. UI thread.
func (a *App) beginRecording(r capture.Rect, rc recorder.Config) {
	sess, err := recorder.StartRecording(r, rc, recorder.Callbacks{
		OnPinDynamic: func(gifPath string) {
			if a.pinMgr != nil {
				ui.Do(func() { _ = a.pinMgr.PinDynamicFile(gifPath) })
			}
		},
		OnToast: func(msg string) { toast.Show(msg, image.Rectangle{}) },
	})
	if err != nil {
		slog.Error("start recording", "err", err)
		toast.Show(i18n.Tr("录屏启动失败: ")+err.Error(), image.Rectangle{})
		return
	}
	a.recMu.Lock()
	a.activeRec = sess
	a.recMu.Unlock()
}

// rememberRecorderConfig saves the settings chosen in the setup panel as the defaults.
func (a *App) rememberRecorderConfig(rc recorder.Config) {
	a.mutateConfig(func(c *config.Config) {
		rs := &c.Suite.Recorder
		rs.FPS = rc.FPS
		rs.DelaySec = rc.DelaySec
		rs.RecordSystemAudio = rc.RecordSystemAudio
		rs.RecordMic = rc.RecordMic
		rs.RecordInputEvents = rc.RecordInputEvents
		rs.Mode = "normal"
		if rc.Mode == recorder.ModeQuickMP4 {
			rs.Mode = "quick_mp4"
		}
		switch rc.Quality {
		case recorder.QualityLight:
			rs.Quality = "light"
		case recorder.QualityOriginal:
			rs.Quality = "original"
		default:
			rs.Quality = "standard"
		}
	})
	if a.opts.ConfigPath == "" {
		return
	}
	if err := config.Save(a.opts.ConfigPath, a.cfg); err != nil {
		slog.Warn("save recorder settings", "err", err)
	}
}

func (a *App) openOCRForImage(img *image.NRGBA) {
	if img == nil {
		return
	}
	bgra := capture.NRGBAToBGRA(img)
	ctx, cancel := context.WithTimeout(context.Background(), ocrTimeout)
	res, err := a.ocr.Recognize(ctx, ocr.Image{Width: img.Bounds().Dx(), Height: img.Bounds().Dy(), Pix: bgra})
	cancel()
	if err != nil {
		toast.Show(i18n.Tr("OCR 识别失败: ")+err.Error(), image.Rectangle{})
		return
	}
	if a.cfg.Suite.Capture.DirectCopyOCR || a.cfg.Suite.Capture.DirectCopySelectedOCR {
		txt, _ := recog.FormatOCR(res, recog.FormatOptions{ParaMode: recog.ParaSmart, FilterWatermarks: true})
		winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
			if err == nil {
				toast.Show(i18n.Tr("已直接复制识别文字"), image.Rectangle{})
			}
		})
		return
	}
	ui.Do(func() { _, _ = recog.OpenOCRWindow(img, res, a.recogCallbacks()) })
}

func (a *App) openTranslateForImage(img *image.NRGBA, rawText string) {
	var ocrRes ocr.Result
	if img != nil {
		bgra := capture.NRGBAToBGRA(img)
		ctx, cancel := context.WithTimeout(context.Background(), ocrTimeout)
		ocrRes, _ = a.ocr.Recognize(ctx, ocr.Image{Width: img.Bounds().Dx(), Height: img.Bounds().Dy(), Pix: bgra})
		cancel()
	}
	ui.Do(func() {
		client, primary := a.buildImageTranslateClient()
		_, _ = recog.OpenTranslateWindow(img, ocrRes, rawText, client,
			primary, a.cfg.Suite.AI.FallbackLang, a.recogCallbacks())
	})
}

func (a *App) openModernSave(img *image.NRGBA) {
	if img == nil {
		return
	}
	a.openModernSaveSource(save.ExportSource{
		Image:      img,
		InitialDir: a.cfg.Suite.Save.DefaultDir,
		Meta:       save.Meta{Now: time.Now(), Width: img.Bounds().Dx(), Height: img.Bounds().Dy()},
	})
}

func (a *App) openModernSaveSource(src save.ExportSource) {
	if src.Image == nil {
		return
	}
	initDir := src.InitialDir
	if initDir == "" {
		initDir = a.cfg.Suite.Save.DefaultDir
	}
	_, _ = save.OpenExportStudio(src, save.ModernSaveOptions{
		Image:            src.Image,
		Meta:             src.Meta,
		InitialDir:       initDir,
		FilenameTemplate: a.cfg.Suite.Save.NameTemplate,
		Quality:          a.cfg.Suite.Save.Quality,
		WriteEXIF:        a.cfg.Suite.Save.WriteEXIF,
		OnSaved:          func(p string) { toast.Show(i18n.Tr("已保存: ")+filepath.Base(p), image.Rectangle{}) },
		OnOpenBatch:      func(paths []string) { ui.Post(func() { a.openWorkspaceCompress(paths) }) },
	})
}

func (a *App) openBarcodeForImage(img *image.NRGBA) {
	if img == nil {
		return
	}
	if !native.Available() {
		toast.Show(i18n.Tr("条码识别引擎不可用"), image.Rectangle{})
		return
	}
	hits, err := native.DecodeBarcodesBGRA(capture.NRGBAToBGRA(img), img.Bounds().Dx(), img.Bounds().Dy(), false)
	if err != nil || len(hits) == 0 {
		toast.Show(i18n.Tr("未在图像中识别到二维码或条码"), image.Rectangle{})
		return
	}
	ui.Do(func() {
		_, _ = recog.OpenBarcodeWindow(hits, a.recogCallbacks())
	})
}

func (a *App) openWorkspaceCompress(paths []string) {
	if a.ensureWorkspace() == nil && a.workspace != nil {
		a.workspace.OpenInCompress(paths)
	}
}

func (a *App) recognizeImageText(ctx context.Context, img *image.NRGBA) (string, error) {
	if img == nil {
		return "", fmt.Errorf("empty image")
	}
	if a.ocr == nil {
		return "", fmt.Errorf("OCR unavailable")
	}
	bgra := capture.NRGBAToBGRA(img)
	res, err := a.ocr.Recognize(ctx, ocr.Image{Width: img.Bounds().Dx(), Height: img.Bounds().Dy(), Pix: bgra})
	if err != nil {
		return "", err
	}
	txt, _ := recog.FormatOCR(res, recog.FormatOptions{ParaMode: recog.ParaSmart, FilterWatermarks: true})
	return strings.TrimSpace(txt), nil
}

func (a *App) quickSaveImage(img *image.NRGBA) {
	if img == nil {
		return
	}
	dir := a.cfg.Suite.Save.QuickSaveDir
	if dir == "" {
		dir = a.cfg.Suite.Save.DefaultDir
	}
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, "Pictures", "SnipGlyph")
		}
	}
	name := save.ExpandTemplate(a.cfg.Suite.Save.NameTemplate, save.Meta{Now: time.Now(), Width: img.Bounds().Dx(), Height: img.Bounds().Dy()}, false)
	fmtKind := save.Format(a.cfg.Suite.Save.DefaultFormat)
	if fmtKind == "" {
		fmtKind = save.FormatPNG
	}
	target := filepath.Join(dir, name+"."+string(fmtKind))
	out, err := save.WriteImage(target, img, fmtKind, save.EncodeOptions{
		Quality:   a.cfg.Suite.Save.Quality,
		WriteEXIF: a.cfg.Suite.Save.WriteEXIF,
		Now:       time.Now(),
	}, save.ConflictSuffix)
	if err == nil {
		toast.Show(i18n.Tr("已快速保存: ")+filepath.Base(out), image.Rectangle{})
		return
	}
	slog.Warn("quick save image failed, falling back to save dialog", "target", target, "err", err)
	toast.Show(i18n.Trf("快存失败（%v），已保留截图供另存为", err), image.Rectangle{})
	ui.Post(func() { a.openModernSave(img) })
}

func (a *App) quickSaveStitcher(img *image.NRGBA, st *longshot.Stitcher) string {
	dir := a.cfg.Suite.Save.QuickSaveDir
	if dir == "" {
		dir = a.cfg.Suite.Save.DefaultDir
	}
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, "Pictures", "SnipGlyph")
		}
	}
	w, h := st.Dimensions()
	name := save.ExpandTemplate(a.cfg.Suite.Save.NameTemplate, save.Meta{Now: time.Now(), Width: w, Height: h}, false)
	if ext := strings.ToLower(filepath.Ext(name)); ext != ".png" && ext != ".jpg" && ext != ".jpeg" {
		name += ".png"
	}
	p := filepath.Join(dir, name)
	saved, err := st.SaveToFileUnique(p, a.cfg.Suite.Save.Quality)
	if err == nil {
		toast.Show(i18n.Tr("已快存长截图: ")+filepath.Base(saved), image.Rectangle{})
		return saved
	}
	// Preserve the stitched result while st is still open and let the user choose another directory.
	slog.Warn("quick save longshot failed, offering save-as retry", "target", p, "err", err)
	toast.Show(i18n.Trf("长截图快存失败（%v），请另选目录保存", err), image.Rectangle{})
	for {
		var picked string
		var ok bool
		ui.Do(func() {
			picked, ok, _ = save.ShowClassicSaveDialog("", name)
		})
		if !ok || strings.TrimSpace(picked) == "" {
			return ""
		}
		if err2 := st.SaveToFile(picked, a.cfg.Suite.Save.Quality); err2 == nil {
			toast.Show(i18n.Tr("已保存长截图: ")+filepath.Base(picked), image.Rectangle{})
			return picked
		} else {
			slog.Warn("longshot fallback save-as failed", "target", picked, "err", err2)
			toast.Show(i18n.Trf("另存为失败（%v），请换目录重试", err2), image.Rectangle{})
		}
	}
}

func resolveBaseAndDoc(finalImg, baseImg *image.NRGBA, doc *annotate.Document) (*image.NRGBA, *annotate.Document) {
	if baseImg != nil {
		return baseImg, doc
	}
	return finalImg, nil
}

func (a *App) openImageEditor(img *image.NRGBA, doc *annotate.Document) {
	if img == nil {
		return
	}
	_, _ = annotate.OpenImageEditor(annotate.EditorOptions{
		Title:  i18n.Tr("SnipGlyph 图像标注编辑"),
		Base:   img,
		Doc:    doc,
		OnCopy: func(out *image.NRGBA) { winclip.SetImageAsync(out, true, nil) },
		OnSave: func(out *image.NRGBA) {
			ui.Post(func() { a.openModernSave(out) })
		},
		OnPin: func(base *image.NRGBA, d *annotate.Document) {
			ui.Post(func() { a.pinImageWithDoc(base, d) })
		},
		OnDocOCR: func(out *image.NRGBA) {
			aiCli := a.buildAIClient()
			cbs := a.recogCallbacks()
			ui.Post(func() { _, _ = recog.OpenDocumentWindow(out, aiCli, cbs) })
		},
	})
}

func (a *App) pinImageSimple(img *image.NRGBA) {
	a.pinImageWithDoc(img, nil)
}

func (a *App) pinImageWithDoc(img *image.NRGBA, doc *annotate.Document) {
	if img == nil || a.pinMgr == nil {
		return
	}
	mon := capture.MonitorUnderCursorRect()
	r := capture.Rect{
		Left:   mon.Left + 80,
		Top:    mon.Top + 80,
		Right:  mon.Left + 80 + img.Bounds().Dx(),
		Bottom: mon.Top + 80 + img.Bounds().Dy(),
	}
	_ = a.pinMgr.PinImage(img, r, doc)
}

func (a *App) openStitchImages(imgs ...*image.NRGBA) {
	if err := a.ensureWorkspace(); err != nil {
		return
	}
	a.workspace.OpenStitchImages(imgs...)
}

func (a *App) buildAIClient() *ai.Client {
	ac := a.cfg.Suite.AI
	prov := ai.ProviderKind(ac.Provider)
	if prov == "" {
		prov = ai.ProviderOpenAI
	}
	// Seamless fallback to configured Baidu translate credentials if AI key is empty.
	if prov == ai.ProviderOpenAI && ac.APIKey == "" && !isLocalURL(ac.BaseURL) && a.cfg.Translate.Baidu.Configured() {
		return ai.NewClient(ai.Config{
			Provider:  ai.ProviderBaidu,
			AppID:     a.cfg.Translate.Baidu.AppID,
			AppSecret: string(a.cfg.Translate.Baidu.Key),
			Proxy:     a.cfg.Translate.Baidu.Proxy,
		})
	}
	baseURL := ""
	if prov == ai.ProviderOpenAI {
		baseURL = ac.BaseURL
	}
	return ai.NewClient(ai.Config{
		Provider:        prov,
		BaseURL:         baseURL,
		APIKey:          string(ac.APIKey),
		Model:           ac.Model,
		AppID:           ac.AppID,
		AppSecret:       string(ac.AppSecret),
		Proxy:           a.cfg.Translate.Baidu.Proxy,
		Vision:          ac.Vision,
		DisableVision:   !ac.Vision,
		ReasoningEffort: ac.ReasoningEffort,
		MaxConcurrency:  ac.MaxConcurrency,
	})
}

// buildImageTranslateClient builds the translator client used by the interactive
// capture / pin / viewer in-place translation window, and the language it translates
// into first. A configured AI provider keeps translating images, into the AI settings'
// primary language: Settings -> Translation defaults to the public Index-Translate,
// and following it would quietly send OCR text meant for, say, a local model to a
// public endpoint. Without AI it follows the default engine and target language in
// Settings -> Translation, then falls back across any enabled free engine, so Ctrl+Q
// works without an AI API key.
func (a *App) buildImageTranslateClient() (*ai.Client, string) {
	t := a.cfg.Translate
	ac := a.cfg.Suite.AI
	prov := ai.ProviderKind(ac.Provider)
	if prov == "" {
		prov = ai.ProviderOpenAI
	}
	hasAI := (prov == ai.ProviderOpenAI && (strings.TrimSpace(string(ac.APIKey)) != "" || isLocalURL(ac.BaseURL))) ||
		(prov == ai.ProviderYoudao && strings.TrimSpace(ac.AppID) != "" && strings.TrimSpace(string(ac.AppSecret)) != "") ||
		(prov == ai.ProviderBaidu && strings.TrimSpace(ac.AppID) != "" && strings.TrimSpace(string(ac.AppSecret)) != "")

	buildDedicated := func(engine string) *ai.Client {
		switch engine {
		case "google":
			if t.Google.Enabled {
				return ai.NewClient(ai.Config{
					Provider: ai.ProviderGoogle,
					BaseURL:  t.Google.BaseURL,
					Proxy:    t.Baidu.Proxy,
				})
			}
		case "index":
			if t.Index.Enabled {
				return ai.NewClient(ai.Config{
					Provider: ai.ProviderIndex,
					BaseURL:  t.Index.BaseURL,
					Model:    t.Index.Model,
					Proxy:    t.Baidu.Proxy,
				})
			}
		case "baidu":
			if t.Baidu.Configured() {
				return ai.NewClient(ai.Config{
					Provider:  ai.ProviderBaidu,
					AppID:     t.Baidu.AppID,
					AppSecret: string(t.Baidu.Key),
					Proxy:     t.Baidu.Proxy,
				})
			}
		}
		return nil
	}

	firstOf := func(langs ...string) string {
		for _, l := range langs {
			if l = strings.TrimSpace(l); l != "" {
				return l
			}
		}
		return ""
	}
	aiLang := firstOf(ac.PrimaryLang, t.TargetLang)
	if hasAI {
		return a.buildAIClient(), aiLang
	}
	lang := firstOf(t.TargetLang, ac.PrimaryLang)
	if c := buildDedicated(t.Engine); c != nil {
		return c, lang
	}
	for _, id := range []string{"index", "google", "baidu"} {
		if c := buildDedicated(id); c != nil {
			return c, lang
		}
	}
	return a.buildAIClient(), aiLang
}

func isLocalURL(u string) bool {
	return ai.IsLocalEndpoint(u)
}

func (a *App) recogCallbacks() recog.CommonCallbacks {
	return recog.CommonCallbacks{
		OnHandoffToWorkspace: func(kind, payload string, img *image.NRGBA) {
			ui.Do(func() {
				if kind == "translate" || kind == "ocr" {
					a.openWorkspaceTranslate(payload, "")
				} else if kind == "formula" {
					a.openWorkspaceFormula(payload)
				} else if img != nil {
					a.openStitchImages(img)
				}
			})
		},
		OnPinFormula: func(latex string) {
			if a.pinMgr != nil && latex != "" {
				ui.Do(func() { _ = a.pinMgr.PinFormula(latex) })
			}
		},
		OnToast: func(msg string) { toast.Show(msg, image.Rectangle{}) },
	}
}

func (a *App) openWorkspaceFormula(latex string) {
	if err := a.ensureWorkspace(); err != nil || a.workspace == nil {
		return
	}
	a.workspace.OpenInFormula(latex)
}

func (a *App) recognizeFormulaStrings(ctx context.Context, img *image.NRGBA) ([]string, error) {
	client := a.buildAIClient()
	if client == nil {
		return nil, i18n.Errorf("请先在 设置 → AI 服务 中配置多模态模型")
	}
	items, err := client.RecognizeFormulas(ctx, img)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s := strings.TrimSpace(it.LaTeX); s != "" {
			out = append(out, s)
		}
	}
	return out, nil
}

func (a *App) screenshotFormulaToWorkspace() {
	releaseBusy, ok := a.acquireCaptureBusy()
	if !ok {
		return
	}
	defer releaseBusy()
	a.prepareDesktopForCapture(true)

	shot, err := capture.Select(ui.Context())
	if err != nil {
		ui.Do(func() {
			if a.workspace != nil {
				a.workspace.OpenPage(ui.PageFormula)
			}
		})
		return
	}
	b := shot.Bounds
	im := capture.BGRAToNRGBA(shot.Pix, b.Dx(), b.Dy(), false)
	ui.Do(func() {
		if a.ensureWorkspace() == nil && a.workspace != nil {
			a.workspace.OpenFormulaImage(im, i18n.Trf("截图 %d×%d", b.Dx(), b.Dy()))
		}
	})
}

func (a *App) screenshotToBBox() {
	releaseBusy, ok := a.acquireCaptureBusy()
	if !ok {
		return
	}
	defer releaseBusy()
	a.prepareDesktopForCapture(true)

	shot, err := capture.Select(ui.Context())
	if err != nil {
		ui.Do(func() {
			if a.workspace != nil {
				a.workspace.OpenInBBox(nil, "")
			}
		})
		return
	}
	b := shot.Bounds
	im := capture.BGRAToNRGBA(shot.Pix, b.Dx(), b.Dy(), false)
	ui.Do(func() {
		if a.ensureWorkspace() == nil && a.workspace != nil {
			a.workspace.OpenInBBox(im, i18n.Trf("截图_%dx%d.png", b.Dx(), b.Dy()))
		}
	})
}

// ---------- script.Host Implementation (All ~36 snipglyph.* JS APIs) ----------

type appScriptHost struct {
	app *App
}

func (h *appScriptHost) CursorPos() (int, int) {
	pt := host.CursorPos()
	return pt.X, pt.Y
}

func (h *appScriptHost) GetSpecialRect(kind int) script.Rect {
	var r capture.Rect
	switch kind {
	case script.SpRectScreenUnderMouse:
		r = capture.MonitorUnderCursorRect()
	case script.SpRectAllScreen:
		r = capture.VirtualScreen()
	case script.SpRectWindowUnderMouse:
		r = capture.WindowUnderCursorRect()
	case script.SpRectActiveWindow:
		r = capture.ActiveWindowRect()
	case script.SpRectLastShotRect:
		r, _ = capture.GlobalHistory.LastRect()
	}
	return script.Rect{X: r.Left, Y: r.Top, W: r.Dx(), H: r.Dy()}
}

func jsRectToCap(r script.Rect) capture.Rect {
	return capture.Rect{Left: r.X, Top: r.Y, Right: r.X + r.W, Bottom: r.Y + r.H}
}

func mapShotAction(action string) capture.PostAction {
	switch action {
	case script.ActionCopy:
		return capture.ActionCopy
	case script.ActionPin:
		return capture.ActionPin
	case script.ActionSave:
		return capture.ActionSave
	case script.ActionQuickSave:
		return capture.ActionQuickSave
	case script.ActionCopyOcrText:
		return capture.ActionOCR
	case script.ActionTranslate:
		return capture.ActionTranslate
	case script.ActionOcrTable:
		return capture.ActionTableOCR
	case script.ActionOcrDocument:
		return capture.ActionDocOCR
	case script.ActionLatexRecognition:
		return capture.ActionFormulaOCR
	case script.ActionLongShot:
		return capture.ActionLongShot
	case script.ActionGifShot:
		return capture.ActionRecord
	case script.ActionWinRoi:
		return capture.ActionWindowPin
	case script.ActionPrint:
		return capture.ActionPrint
	case script.ActionCopyQRCodeText:
		return capture.ActionQRCopy
	case script.ActionImageEdit:
		return capture.ActionEdit
	default:
		return capture.ActionNone
	}
}

func (h *appScriptHost) ScreenShot(action string) {
	opts := h.app.defaultCaptureOptions()
	if act := mapShotAction(action); act != capture.ActionNone {
		opts.DoubleClickAction = act
	}
	go h.app.runInteractiveCapture(opts)
}

func (h *appScriptHost) ScreenShotWithRect(r script.Rect, action string) {
	opts := h.app.defaultCaptureOptions()
	opts.InitialRect = jsRectToCap(r)
	if act := mapShotAction(action); act != capture.ActionNone {
		opts.DoubleClickAction = act
	}
	go h.app.runInteractiveCapture(opts)
}

func (h *appScriptHost) DirectScreenShot(r script.Rect, action string) {
	cr := jsRectToCap(r)
	if cr.Dx() <= 0 || cr.Dy() <= 0 {
		cr = capture.MonitorUnderCursorRect()
	}
	go func() {
		img, bgra, err := capture.DirectGrab(cr, h.app.cfg.Suite.Capture.IncludeCursor)
		if err != nil || img == nil {
			return
		}
		act := mapShotAction(action)
		if act == capture.ActionNone {
			act = capture.ActionCopy
		}
		h.app.dispatchCaptureResult(capture.SessionResult{Action: act, Bounds: cr, Image: img, Pix: bgra})
	}()
}

func (h *appScriptHost) SetScreenShotRect(r script.Rect) {
	capture.GlobalHistory.PushRect(jsRectToCap(r))
}

func (h *appScriptHost) SwitchScreenshotMode(mode string) {
	switch mode {
	case "freehand":
		h.app.shotMode = capture.ModeFreehand
	case "polygon":
		h.app.shotMode = capture.ModePolygon
	case "multiwindow":
		h.app.shotMode = capture.ModeMultiWindow
	default:
		h.app.shotMode = capture.ModeRect
	}
}

func (h *appScriptHost) DelayScreenShot(delayMs int, action string) {
	opts := h.app.defaultCaptureOptions()
	opts.DelaySec = float64(max(0, delayMs)) / 1000.0
	if act := mapShotAction(action); act != capture.ActionNone {
		opts.DoubleClickAction = act
	}
	go h.app.runInteractiveCapture(opts)
}

func (h *appScriptHost) LongScreenShot(r script.Rect) {
	cr := jsRectToCap(r)
	if cr.Dx() <= 0 || cr.Dy() <= 0 {
		cr = capture.MonitorUnderCursorRect()
	}
	go h.app.startLongShot(cr)
}

func (h *appScriptHost) GifScreenShot(r script.Rect) {
	cr := jsRectToCap(r)
	if cr.Dx() <= 0 || cr.Dy() <= 0 {
		cr = capture.MonitorUnderCursorRect()
	}
	go h.app.recordNow(cr)
}

func (h *appScriptHost) GifShotPause() {
	h.app.recMu.Lock()
	rec := h.app.activeRec
	h.app.recMu.Unlock()
	if rec != nil {
		rec.TogglePause()
	}
}

func (h *appScriptHost) PinFromClipboard() { h.app.runPinClipboard() }
func (h *appScriptHost) PinFromFiles(paths []string) {
	if h.app.pinMgr != nil {
		_ = h.app.pinMgr.PinFiles(paths)
	}
}
func (h *appScriptHost) PinSelectedFile() {
	if h.app.pinMgr != nil {
		_ = h.app.pinMgr.PinSelectedExplorerFiles()
	}
}
func (h *appScriptHost) OpenImageViewer(paths []string) {
	ui.Do(func() { h.app.openViewerFiles(paths, viewer.OpenOptions{}) })
}

func viewerSettingsFromConfig(s config.ViewerSettings) viewer.Settings {
	def := viewer.DefaultSettings()
	out := viewer.Settings{
		MultiWindow:          s.MultiWindow,
		DefaultZoomMode:      s.DefaultZoomMode,
		FreePan:              s.FreePan,
		NearestThreshold:     s.NearestThreshold,
		CheckerMode:          s.CheckerMode,
		CheckerSize:          s.CheckerSize,
		CacheMemoryMB:        s.CacheMemoryMB,
		ShowToolbar:          s.ShowToolbar,
		ShowFilmstrip:        s.ShowFilmstrip,
		ShowStatusBar:        s.ShowStatusBar,
		WatchDirectory:       s.WatchDirectory,
		ColorManagement:      s.ColorManagement,
		WheelAction:          s.WheelAction,
		SortField:            s.SortField,
		SortDesc:             s.SortDesc,
		SlideshowIntervalSec: s.SlideshowIntervalSec,
		WindowWidth:          s.WindowWidth,
		WindowHeight:         s.WindowHeight,
		ExternalEditors:      append([]string(nil), s.ExternalEditors...),
		FavoriteFolders:      append([]string(nil), s.FavoriteFolders...),
	}
	if out.DefaultZoomMode == "" {
		out.DefaultZoomMode = def.DefaultZoomMode
	}
	if out.NearestThreshold <= 0 {
		out.NearestThreshold = def.NearestThreshold
	}
	if out.CheckerSize <= 0 {
		out.CheckerSize = def.CheckerSize
	}
	if out.CacheMemoryMB <= 0 {
		out.CacheMemoryMB = def.CacheMemoryMB
	}
	if out.WheelAction == "" {
		out.WheelAction = def.WheelAction
	}
	if out.SortField == "" {
		out.SortField = def.SortField
	}
	if out.SlideshowIntervalSec <= 0 {
		out.SlideshowIntervalSec = def.SlideshowIntervalSec
	}
	if out.WindowWidth < 640 {
		out.WindowWidth = def.WindowWidth
	}
	if out.WindowHeight < 440 {
		out.WindowHeight = def.WindowHeight
	}
	return out
}

func (a *App) openViewerFiles(paths []string, opts viewer.OpenOptions) {
	if a.viewerMgr == nil {
		return
	}
	if _, err := a.viewerMgr.OpenFiles(paths, opts); err != nil {
		slog.Warn("open image viewer failed", "err", err)
		toast.Show(i18n.Tr("打开看图器失败：")+err.Error(), image.Rectangle{})
	}
}

func (a *App) openViewerMemory(initial *image.NRGBA, title string, gallery []ui.ImageViewerEntry, initialIdx int) {
	if a.viewerMgr == nil {
		return
	}
	var entries []imglist.Entry
	if len(gallery) > 0 {
		entries = make([]imglist.Entry, len(gallery))
		for i, g := range gallery {
			gCopy := g
			entries[i] = imglist.Entry{
				Key:   fmt.Sprintf("ui-mem-%d-%s", i, gCopy.Title),
				Title: gCopy.Title,
				Load: func() (*imgcodec.DecodedImage, error) {
					if gCopy.Load == nil {
						return nil, fmt.Errorf("empty image loader")
					}
					im, err := gCopy.Load()
					if err != nil || im == nil {
						return nil, err
					}
					return imgcodec.FromNRGBA(im), nil
				},
				LoadRaw: gCopy.LoadRaw,
			}
		}
	}
	if _, err := a.viewerMgr.OpenMemory(initial, title, entries, initialIdx, viewer.OpenOptions{}); err != nil {
		slog.Warn("open memory viewer failed", "err", err)
		toast.Show(i18n.Tr("打开看图器失败：")+err.Error(), image.Rectangle{})
	}
}
func (h *appScriptHost) RestoreLastClosedPin() { h.app.runRestoreClosedPin() }
func (h *appScriptHost) CloseAllPin() {
	if h.app.pinMgr != nil {
		h.app.pinMgr.CloseAll()
	}
}
func (h *appScriptHost) DestroyAllPin() {
	if h.app.pinMgr != nil {
		h.app.pinMgr.DestroyAll()
	}
}
func (h *appScriptHost) HideOrShowAllPin() {
	if h.app.pinMgr != nil {
		h.app.pinMgr.HideOrShowAll()
	}
}
func (h *appScriptHost) HideOrShowPinsExceptSelected() {
	if h.app.pinMgr != nil {
		h.app.pinMgr.HideOrShowExcept(0)
	}
}
func (h *appScriptHost) SwitchPinGroup(nameOrIdx string) {
	if h.app.pinMgr == nil {
		return
	}
	if nameOrIdx == "" {
		h.app.pinMgr.CycleNextGroup()
		return
	}
	if groups, err := h.app.pinMgr.Store().Groups(""); err == nil {
		for _, g := range groups {
			if g.Name == nameOrIdx || fmt.Sprintf("%d", g.ID) == nameOrIdx {
				_ = h.app.pinMgr.SwitchGroup(g.ID)
				return
			}
		}
	}
}
func (h *appScriptHost) TrigMousePenetration() {
	if h.app.pinMgr != nil {
		h.app.pinMgr.ToggleClickThroughUnderCursor()
	}
}
func (h *appScriptHost) SetAllPinToRoiMode(on bool) {
	if h.app.pinMgr != nil {
		h.app.pinMgr.SetAllThumbnailMode(on)
	}
}
func (h *appScriptHost) SaveAllPinImageTo(dir string) int {
	if h.app.pinMgr == nil {
		return 0
	}
	n, _ := h.app.pinMgr.SaveAllImagesTo(dir)
	return n
}
func (h *appScriptHost) TranslateClipboard() {
	if txt, err := winclip.Text(context.Background()); err == nil && txt != "" {
		go h.app.openTranslateForImage(nil, txt)
	}
}
func (h *appScriptHost) DisableShortcuts(off bool) {
	h.app.pauseHotkeys(off)
	if h.app.globalHook != nil {
		h.app.globalHook.SetDisabled(off)
	}
}
func (h *appScriptHost) MoveCursorBy(dx, dy int) { hook.MoveCursorBy(dx, dy) }
func (h *appScriptHost) ToggleWindowTopmostUnderMouse() bool {
	return hook.ToggleWindowTopmostUnderMouse()
}
func (h *appScriptHost) Quit() { ui.Exit(0) }

// floatBallToolActions maps the floating ball tools that share a hotkey action to it.
var floatBallToolActions = map[string]Action{
	floatball.ToolCapture:        InteractiveCapture,
	floatball.ToolPin:            PinClipboard,
	floatball.ToolOCR:            ScreenshotOCR,
	floatball.ToolTranslate:      ScreenshotTranslate,
	floatball.ToolCustomCapture:  CustomCapture,
	floatball.ToolCaptureCopy:    CaptureAndCopy,
	floatball.ToolSilentOCR:      SilentOCR,
	floatball.ToolRestorePin:     RestoreClosedPin,
	floatball.ToolInputTranslate: InputTranslate,
	floatball.ToolClipboard:      ClipboardHistory,
	floatball.ToolLauncher:       QuickLauncher,
}

// runFloatBallTool runs a tool picked on the floating ball's wheel or More menu.
func (a *App) runFloatBallTool(id string) {
	if act, ok := floatBallToolActions[id]; ok {
		a.trigger(act)
		return
	}
	switch id {
	case floatball.ToolLongShot:
		go a.selectAndStartLongShot()
	case floatball.ToolRecord:
		go a.selectAndStartRecorder()
	case floatball.ToolStitch:
		ui.Do(func() { a.openWorkspacePage(ui.PageStitch) })
	case floatball.ToolCompress:
		ui.Do(func() { a.openWorkspacePage(ui.PageCompress) })
	case floatball.ToolWorkspace:
		ui.Do(func() { a.openWorkspacePage(ui.PageClipboard) })
	case floatball.ToolWhiteboard:
		ui.Do(a.toggleWhiteboard)
	case floatball.ToolFileSearch:
		ui.Do(func() { a.openFileSearchWindow("", false, "") })
	case floatball.ToolViewer:
		ui.Do(func() { a.openViewerFiles(nil, viewer.OpenOptions{}) })
	}
}

// floatBallToolShortcut returns the hotkey bound to a floating ball tool, "" for none. UI thread.
func (a *App) floatBallToolShortcut(id string) string {
	if act, ok := floatBallToolActions[id]; ok {
		if hk, ok := a.bound[act]; ok {
			return hk.String()
		}
	}
	return ""
}

// openFloatBallToolSettings opens the settings section that places the floating ball's tools. UI thread.
func (a *App) openFloatBallToolSettings() {
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open unified workspace", "err", err)
		return
	}
	a.workspace.OpenFloatBallToolSettings()
}

// openCaptureToolbarSettings opens the settings section that places the screenshot toolbar's
// buttons. UI thread.
func (a *App) openCaptureToolbarSettings() {
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open unified workspace", "err", err)
		return
	}
	a.workspace.OpenCaptureToolbarSettings()
}

func (a *App) routeFloatBallDrop(paths []string, act string) {
	switch act {
	case floatball.DropActionEditor:
		for _, p := range paths {
			if dec, err := imgcodec.DecodeFile(context.Background(), p, imgcodec.DecodeOptions{}); err == nil && dec != nil {
				if img := dec.ToNRGBA(); img != nil {
					ui.Do(func() { a.openImageEditor(img, nil) })
					return
				}
			}
		}
		// Non-image files fall back gracefully to pinning.
		if a.pinMgr != nil {
			ui.Do(func() { _ = a.pinMgr.PinFiles(paths) })
		}
	case floatball.DropActionStitch:
		ui.Do(func() {
			if a.ensureWorkspace() == nil && a.workspace != nil {
				a.workspace.OpenStitchFiles(paths)
			}
		})
	case floatball.DropActionCompress:
		ui.Do(func() {
			if a.ensureWorkspace() == nil && a.workspace != nil {
				a.workspace.OpenInCompress(paths)
			}
		})
	default:
		if a.pinMgr != nil {
			ui.Do(func() { _ = a.pinMgr.PinFiles(paths) })
		}
	}
}
