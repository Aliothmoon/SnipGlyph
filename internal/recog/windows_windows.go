//go:build windows

package recog

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/pin"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

// CommonCallbacks wires all 5 recognition windows to SnipGlyph's unified Workspace & Toast system.
type CommonCallbacks struct {
	OnHandoffToWorkspace func(kind string, payload string, img *image.NRGBA) // 1-click handoff into unified Workspace!
	OnToast              func(msg string)
}

type hitBtn struct {
	id   string
	idx  int
	rect gfx.Rect
}

// Remembered standalone popup window dimensions per recognition kind.
var (
	winSizeMu sync.Mutex
	winSizes  = map[string][2]int{}
)

func rememberedSize(key string, defW, defH int) (int, int) {
	winSizeMu.Lock()
	defer winSizeMu.Unlock()
	if sz, ok := winSizes[key]; ok && sz[0] >= 360 && sz[1] >= 240 {
		return sz[0], sz[1]
	}
	return defW, defH
}

func saveWindowSize(key string, w *host.Window) {
	if w == nil || w.Closed() {
		return
	}
	b := w.BoundsPx()
	scale := float64(w.DPI()) / 96.0
	if scale <= 0 {
		scale = 1
	}
	winSizeMu.Lock()
	winSizes[key] = [2]int{int(math.Round(float64(b.Dx()) / scale)), int(math.Round(float64(b.Dy()) / scale))}
	winSizeMu.Unlock()
}

// ---------- 1. Enhanced Offline OCR + Barcode Dual-Pane Window (`Shift+C`) ----------

// OpenOCRWindow launches the dual-pane offline OCR + industrial barcode recognition dialog:
//   - Left pane: source image with clickable OCR bounding boxes & cross-highlighting
//   - Right pane: formatted text with `Ctrl+L` paragraph cycle, strip spaces, EN/CJK punct, vertical order, watermark filter
//   - Integrated barcode/QR strip decoded via Rust rxing (20+ industrial symbologies, 100% free)
//   - One-click handoff into SnipGlyph's unified Workspace!
func OpenOCRWindow(img *image.NRGBA, res ocr.Result, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	opts := FormatOptions{ParaMode: ParaSmart, FilterWatermarks: true}
	formatted, spans := FormatOCR(res, opts)

	var barcodes []native.BarcodeHit
	if img != nil && native.Available() {
		if hits, err := native.DecodeBarcodesBGRA(capture.NRGBAToBGRA(img), img.Bounds().Dx(), img.Bounds().Dy(), false); err == nil {
			barcodes = hits
		}
	}

	var (
		win       *host.Window
		imgBmp    *com.ID2D1Bitmap1
		imgRect   gfx.Rect
		imgScale  float32
		selected  = -1 // Selected span index for cross-highlight!
		hits      []hitBtn
		hot       string
	)
	reformat := func() {
		formatted, spans = FormatOCR(res, opts)
		if selected >= len(spans) {
			selected = -1
		}
		if win != nil {
			win.Invalidate()
		}
	}

	wDIP, hDIP := rememberedSize("ocr", 900, 580)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:     "SnipGlyph 文字与条码识别",
		WidthDIP:  wDIP,
		HeightDIP: hDIP,
		Resizable: true,
		Backdrop:  host.BackdropMica,
		Dark:      th.Dark,
		Round:     host.RoundDefault,
		OnRender: func(c *gfx.Canvas, _ time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			c.FillRect(c.Bounds(), pal.WindowBg)

			// Top toolbar
			hits = hits[:0]
			addBtn := func(id string, idx int, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, idx: idx, rect: r})
				bg, fg := pal.Control, pal.Ink
				if primary {
					bg, fg = pal.Accent, gfx.RGBA(255, 255, 255, 1)
				} else if active {
					bg, fg = pal.SelectedBg, pal.Accent
				} else if hot == fmt.Sprintf("%s:%d", id, idx) {
					bg = pal.ControlHover
				}
				c.FillRoundedRect(r, 5, bg)
				c.DrawText(lbl, r, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, fg)
			}

			paraLbl := [3]string{"智能分段", "合并换行", "保留换行"}[opts.ParaMode%3]
			punctLbl := [3]string{"原标点", "英标点", "中标点"}[opts.Punct%3]
			vertLbl := [3]string{"横排", "竖排右→左", "竖排左→右"}[opts.VertOrder%3]
			x := float32(12)
			addBtn("para", 0, gfx.Rect{X: x, Y: 10, W: 76, H: 28}, paraLbl, true, false)
			x += 82
			addBtn("spaces", 0, gfx.Rect{X: x, Y: 10, W: 64, H: 28}, "去空格", opts.StripSpaces, false)
			x += 70
			addBtn("punct", 0, gfx.Rect{X: x, Y: 10, W: 64, H: 28}, punctLbl, opts.Punct != PunctKeep, false)
			x += 70
			addBtn("vert", 0, gfx.Rect{X: x, Y: 10, W: 82, H: 28}, vertLbl, opts.VertOrder != VertNone, false)
			x += 88
			addBtn("wm", 0, gfx.Rect{X: x, Y: 10, W: 64, H: 28}, "去水印", opts.FilterWatermarks, false)
			x += 70
			addBtn("tts", 0, gfx.Rect{X: x, Y: 10, W: 52, H: 28}, "朗读", false, false)

			addBtn("handoff", 0, gfx.Rect{X: w - 188, Y: 10, W: 86, H: 28}, "切入工作台", false, false)
			addBtn("copy", 0, gfx.Rect{X: w - 96, Y: 10, W: 84, H: 28}, "复制全部", false, true)

			// Dual panes
			paneY := float32(48)
			paneH := max(120, h-paneY-12)
			if len(barcodes) > 0 {
				paneH -= 42
			}
			halfW := (w - 32) * 0.5
			leftR := gfx.Rect{X: 12, Y: paneY, W: halfW, H: paneH}
			rightR := gfx.Rect{X: 20 + halfW, Y: paneY, W: halfW, H: paneH}

			// Left pane: source image + OCR line boxes with cross-highlight
			c.FillRoundedRect(leftR, 8, pal.Layer)
			c.StrokeRoundedRect(leftR, 8, pal.Stroke, 1)
			if img != nil {
				if imgBmp == nil {
					if bmp, err := win.Surface().NewBitmapFromNRGBA(img.Bounds().Dx(), img.Bounds().Dy(), img.Pix); err == nil {
						imgBmp = bmp
					}
				}
				if imgBmp != nil {
					iw, ih := float32(img.Bounds().Dx()), float32(img.Bounds().Dy())
					sc := float32(math.Min(float64(leftR.W-16)/float64(iw), float64(leftR.H-16)/float64(ih)))
					if sc > 1 {
						sc = 1
					}
					dw, dh := iw*sc, ih*sc
					ox, oy := leftR.X+(leftR.W-dw)*0.5, leftR.Y+(leftR.H-dh)*0.5
					imgRect = gfx.Rect{X: ox, Y: oy, W: dw, H: dh}
					imgScale = sc
					c.DrawBitmap(imgBmp, imgRect, 1.0, false)

					for i, sp := range spans {
						br := gfx.Rect{
							X: ox + float32(sp.Box.Min.X)*sc,
							Y: oy + float32(sp.Box.Min.Y)*sc,
							W: max(4, float32(sp.Box.Dx())*sc),
							H: max(4, float32(sp.Box.Dy())*sc),
						}
						if i == selected {
							c.FillRect(br, gfx.RGBA(59, 130, 246, 0.30))
							c.StrokeRect(br, pal.Accent, 1.8)
						} else {
							c.StrokeRect(br, gfx.RGBA(59, 130, 246, 0.35), 1)
						}
					}
				}
			}

			// Right pane: interactive line list with cross-highlight
			c.FillRoundedRect(rightR, 8, pal.Layer)
			c.StrokeRoundedRect(rightR, 8, pal.Stroke, 1)
			ry := rightR.Y + 10
			for i, sp := range spans {
				if ry+24 > rightR.Y+rightR.H-8 {
					break
				}
				rowR := gfx.Rect{X: rightR.X + 8, Y: ry, W: rightR.W - 16, H: 24}
				hits = append(hits, hitBtn{id: "span", idx: i, rect: rowR})
				if i == selected {
					c.FillRoundedRect(rowR, 4, pal.SelectedBg)
				}
				c.DrawText(sp.Text, gfx.Rect{X: rowR.X + 6, Y: rowR.Y, W: rowR.W - 12, H: rowR.H},
					gfx.TextStyle{Family: th.FontSans, Size: 12.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
				ry += 26
			}
			if len(spans) == 0 {
				c.DrawText("未识别到文字", rightR, gfx.TextStyle{Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
			}

			// Bottom barcode strip if any QR / industrial barcodes were detected
			if len(barcodes) > 0 {
				barR := gfx.Rect{X: 12, Y: h - 42, W: w - 24, H: 32}
				c.FillRoundedRect(barR, 6, pal.Layer)
				c.StrokeRoundedRect(barR, 6, pal.Stroke, 1)
				first := barcodes[0]
				c.DrawText(fmt.Sprintf("条码/二维码 [%s]: %s", first.Format, first.Text),
					gfx.Rect{X: barR.X + 10, Y: barR.Y, W: barR.W - 110, H: barR.H},
					gfx.TextStyle{Family: th.FontMono, Size: 11.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
				addBtn("copy_bc", 0, gfx.Rect{X: barR.X + barR.W - 92, Y: barR.Y + 4, W: 84, H: 24}, "复制条码", false, false)
			}
			return false
		},
		OnEvent: func(ev host.Event) {
			switch ev.Kind {
			case host.EventMouseMove:
				old := hot
				hot = ""
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						hot = fmt.Sprintf("%s:%d", b.id, b.idx)
						break
					}
				}
				if hot != old {
					win.Invalidate()
				}
			case host.EventKeyDown:
				if ev.Mods.Ctrl && ev.VK == 'L' {
					opts.ParaMode = (opts.ParaMode + 1) % 3
					reformat()
				} else if ev.Mods.Ctrl && ev.VK == 'C' {
					txt := formatted
					if selected >= 0 && selected < len(spans) {
						txt = spans[selected].Text
					}
					_ = winclip.SetText(context.Background(), txt, winclip.WriteOptions{})
				} else if ev.VK == 0x1B {
					win.Close()
				}
			case host.EventMouseDown:
				if ev.Button != host.ButtonLeft {
					return
				}
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						switch b.id {
						case "para":
							opts.ParaMode = (opts.ParaMode + 1) % 3
							reformat()
						case "spaces":
							opts.StripSpaces = !opts.StripSpaces
							reformat()
						case "punct":
							opts.Punct = (opts.Punct + 1) % 3
							reformat()
						case "vert":
							opts.VertOrder = (opts.VertOrder + 1) % 3
							reformat()
						case "wm":
							opts.FilterWatermarks = !opts.FilterWatermarks
							reformat()
						case "tts":
							SpeakAsync(formatted)
						case "copy":
							_ = winclip.SetText(context.Background(), formatted, winclip.WriteOptions{})
							if cb.OnToast != nil {
								cb.OnToast("已复制全部识别文字")
							}
						case "copy_bc":
							if len(barcodes) > 0 {
								_ = winclip.SetText(context.Background(), barcodes[0].Text, winclip.WriteOptions{})
							}
						case "handoff":
							if cb.OnHandoffToWorkspace != nil {
								cb.OnHandoffToWorkspace("ocr", formatted, img)
							}
							win.Close()
						case "span":
							if selected == b.idx {
								selected = -1
							} else {
								selected = b.idx
							}
							win.Invalidate()
						}
						return
					}
				}
				// Click directly on left-pane image OCR box -> highlight matching right-pane line!
				if imgRect.Contains(ev.X, ev.Y) && imgScale > 0 {
					ix := int((ev.X - imgRect.X) / imgScale)
					iy := int((ev.Y - imgRect.Y) / imgScale)
					selected = -1
					for i, sp := range spans {
						if ix >= sp.Box.Min.X && ix <= sp.Box.Max.X && iy >= sp.Box.Min.Y && iy <= sp.Box.Max.Y {
							selected = i
							break
						}
					}
					win.Invalidate()
				}
			}
		},
		OnDestroy: func() {
			saveWindowSize("ocr", win)
			com.Release(&imgBmp)
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}

// ---------- 2. Dedicated 20+ Industrial Barcode & QR Window ----------

// OpenBarcodeWindow shows all decoded QR & industrial barcodes (Code128/EAN/UPC/PDF417/DataMatrix/Aztec/etc.).
func OpenBarcodeWindow(hitsList []native.BarcodeHit, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		win  *host.Window
		btns []hitBtn
		hot  string
	)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:     "SnipGlyph 条码与二维码识别",
		WidthDIP:  540,
		HeightDIP: 360,
		Resizable: true,
		Backdrop:  host.BackdropMica,
		Dark:      th.Dark,
		Round:     host.RoundDefault,
		OnRender: func(c *gfx.Canvas, _ time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, _ := c.Width(), c.Height()
			c.FillRect(c.Bounds(), pal.WindowBg)
			btns = btns[:0]
			c.DrawText(fmt.Sprintf("共识别到 %d 个条码 / 二维码", len(hitsList)), gfx.Rect{X: 14, Y: 12, W: w - 28, H: 22},
				gfx.TextStyle{Family: th.FontSans, Size: 13, Weight: 600, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink)
			y := float32(44)
			for i, h := range hitsList {
				card := gfx.Rect{X: 14, Y: y, W: w - 28, H: 66}
				c.FillRoundedRect(card, 7, pal.Layer)
				c.StrokeRoundedRect(card, 7, pal.Stroke, 1)
				c.DrawText(h.Format, gfx.Rect{X: card.X + 10, Y: card.Y + 6, W: 140, H: 18},
					gfx.TextStyle{Family: th.FontMono, Size: 10.5, Weight: 600, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Accent)
				c.DrawText(h.Text, gfx.Rect{X: card.X + 10, Y: card.Y + 26, W: card.W - 140, H: 32},
					gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
				cpR := gfx.Rect{X: card.X + card.W - 64, Y: card.Y + 19, W: 54, H: 28}
				btns = append(btns, hitBtn{id: "copy", idx: i, rect: cpR})
				c.FillRoundedRect(cpR, 5, pal.Accent)
				c.DrawText("复制", cpR, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, gfx.RGBA(255, 255, 255, 1))
				if strings.HasPrefix(h.Text, "http://") || strings.HasPrefix(h.Text, "https://") {
					opR := gfx.Rect{X: card.X + card.W - 124, Y: card.Y + 19, W: 54, H: 28}
					btns = append(btns, hitBtn{id: "open", idx: i, rect: opR})
					c.FillRoundedRect(opR, 5, pal.Control)
					c.DrawText("打开", opR, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink)
				}
				y += 74
			}
			return false
		},
		OnEvent: func(ev host.Event) {
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
				for _, b := range btns {
					if b.rect.Contains(ev.X, ev.Y) {
						if b.id == "copy" {
							_ = winclip.SetText(context.Background(), hitsList[b.idx].Text, winclip.WriteOptions{})
							if cb.OnToast != nil {
								cb.OnToast("已复制条码内容")
							}
						} else if b.id == "open" {
							_ = exec.Command("cmd", "/c", "start", "", hitsList[b.idx].Text).Start()
						}
						return
					}
				}
			} else if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
				win.Close()
			}
			_ = hot
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}

// ---------- 3. AI In-Place Image & Text Translation Window (`Ctrl+Q`) ----------

// TranslateViewMode selects one of 4 translation views.
type TranslateViewMode int

const (
	ViewTextOnly     TranslateViewMode = iota // 仅文本
	ViewTextAndImage                          // 文本与图像
	ViewImageOnly                             // 仅图像（译图）
	ViewOriginalAndTranslated                 // 原图译图（同步缩放）
)

// OpenTranslateWindow launches the 17-language Image-to-Image / Image-to-Text Translation dialog.
// Switching target languages automatically reuses cached OCR lines!
func OpenTranslateWindow(img *image.NRGBA, ocrRes ocr.Result, rawText string, client *ai.Client, primaryLang, fallbackLang string, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		mu             sync.Mutex
		win            *host.Window
		viewMode       = ViewOriginalAndTranslated
		langIdx        = 0
		blocks         []ai.TranslateBlock
		translatedImg  *image.NRGBA
		translatedText string
		loading        bool
		errMsg         string
		origBmp        *com.ID2D1Bitmap1
		trBmp          *com.ID2D1Bitmap1
		trDirty        bool
		hits           []hitBtn
		hot            string
	)
	if img == nil {
		viewMode = ViewTextOnly
	}
	// Seed cached blocks from OCR result so changing target language never re-runs OCR!
	for _, l := range ocrRes.Lines {
		if strings.TrimSpace(l.Text) != "" {
			blocks = append(blocks, ai.TranslateBlock{Box: QuadBounds(l.Box), Source: l.Text})
		}
	}
	if rawText == "" {
		rawText = ocrRes.Text()
	}
	_, resolvedTarget := ai.ResolveTargetLanguage(rawText, primaryLang, fallbackLang)
	for i, l := range ai.SupportedLanguages {
		if strings.EqualFold(l.Code, resolvedTarget) {
			langIdx = i
			break
		}
	}

	runTranslate := func() {
		mu.Lock()
		if client == nil {
			errMsg = "请先在设置 → AI 服务中配置翻译接口或 API Key"
			mu.Unlock()
			if win != nil {
				win.Invalidate()
			}
			return
		}
		targetCode := ai.SupportedLanguages[langIdx].Code
		srcBlocks := append([]ai.TranslateBlock(nil), blocks...)
		loading = true
		errMsg = ""
		mu.Unlock()
		if win != nil {
			win.Invalidate()
		}

		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			if len(srcBlocks) > 0 && img != nil {
				resBlks, err := client.TranslateBlocks(ctx, srcBlocks, "auto", targetCode)
				mu.Lock()
				loading = false
				if err != nil {
					errMsg = err.Error()
				} else {
					blocks = resBlks
					var lines []string
					for _, b := range resBlks {
						lines = append(lines, b.Translated)
					}
					translatedText = strings.Join(lines, "\n")
					translatedImg = RenderTranslatedImage(img, resBlks)
					trDirty = true
				}
				mu.Unlock()
			} else {
				tr, err := client.TranslateText(ctx, rawText, "auto", targetCode)
				mu.Lock()
				loading = false
				if err != nil {
					errMsg = err.Error()
				} else {
					translatedText = tr
				}
				mu.Unlock()
			}
			host.Post(func() {
				if win != nil && !win.Closed() {
					win.Invalidate()
				}
			})
		}()
	}

	wDIP, hDIP := rememberedSize("translate", 940, 600)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:     "SnipGlyph AI 截图与原位翻译",
		WidthDIP:  wDIP,
		HeightDIP: hDIP,
		Resizable: true,
		Backdrop:  host.BackdropMica,
		Dark:      th.Dark,
		Round:     host.RoundDefault,
		OnRender: func(c *gfx.Canvas, _ time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			c.FillRect(c.Bounds(), pal.WindowBg)

			mu.Lock()
			vm := viewMode
			li := langIdx
			trTxt := translatedText
			trImg := translatedImg
			busy := loading
			eMsg := errMsg
			dirty := trDirty
			trDirty = false
			mu.Unlock()

			hits = hits[:0]
			addBtn := func(id string, idx int, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, idx: idx, rect: r})
				bg, fg := pal.Control, pal.Ink
				if primary {
					bg, fg = pal.Accent, gfx.RGBA(255, 255, 255, 1)
				} else if active {
					bg, fg = pal.SelectedBg, pal.Accent
				} else if hot == fmt.Sprintf("%s:%d", id, idx) {
					bg = pal.ControlHover
				}
				c.FillRoundedRect(r, 5, bg)
				c.DrawText(lbl, r, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, fg)
			}

			lang := ai.SupportedLanguages[li]
			addBtn("lang", 0, gfx.Rect{X: 12, Y: 10, W: 112, H: 28}, "目标: "+lang.Name, true, false)
			viewNames := [4]string{"仅文本", "文本与图像", "仅图像", "原图译图"}
			vx := float32(132)
			for i, vn := range viewNames {
				addBtn("view", i, gfx.Rect{X: vx, Y: 10, W: 76, H: 28}, vn, vm == TranslateViewMode(i), false)
				vx += 82
			}
			addBtn("tts", 0, gfx.Rect{X: vx + 4, Y: 10, W: 54, H: 28}, "朗读", false, false)
			addBtn("handoff", 0, gfx.Rect{X: w - 188, Y: 10, W: 86, H: 28}, "切入工作台", false, false)
			addBtn("copy", 0, gfx.Rect{X: w - 96, Y: 10, W: 84, H: 28}, "复制译文", false, true)

			body := gfx.Rect{X: 12, Y: 48, W: w - 24, H: max(120, h-60)}
			if busy {
				c.FillRoundedRect(body, 8, pal.Layer)
				c.DrawText("正在翻译 ("+lang.Name+")...", body, gfx.TextStyle{Family: th.FontSans, Size: 14, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
				return false
			}
			if eMsg != "" {
				c.FillRoundedRect(body, 8, pal.Layer)
				c.DrawText("翻译提示: "+eMsg, body, gfx.TextStyle{Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true}, pal.Danger)
				return false
			}

			// Upload GPU bitmaps on demand.
			if img != nil && origBmp == nil {
				if bmp, err := win.Surface().NewBitmapFromNRGBA(img.Bounds().Dx(), img.Bounds().Dy(), img.Pix); err == nil {
					origBmp = bmp
				}
			}
			if trImg != nil && (trBmp == nil || dirty) {
				com.Release(&trBmp)
				if bmp, err := win.Surface().NewBitmapFromNRGBA(trImg.Bounds().Dx(), trImg.Bounds().Dy(), trImg.Pix); err == nil {
					trBmp = bmp
				}
			}
			drawFitBmp := func(bmp *com.ID2D1Bitmap1, iw, ih int, r gfx.Rect) {
				c.FillRoundedRect(r, 8, pal.Layer)
				c.StrokeRoundedRect(r, 8, pal.Stroke, 1)
				if bmp == nil || iw <= 0 || ih <= 0 {
					return
				}
				sc := float32(math.Min(float64(r.W-16)/float64(iw), float64(r.H-16)/float64(ih)))
				if sc > 1 {
					sc = 1
				}
				dw, dh := float32(iw)*sc, float32(ih)*sc
				c.DrawBitmap(bmp, gfx.Rect{X: r.X + (r.W-dw)*0.5, Y: r.Y + (r.H-dh)*0.5, W: dw, H: dh}, 1.0, false)
			}

			halfW := (body.W - 10) * 0.5
			leftR := gfx.Rect{X: body.X, Y: body.Y, W: halfW, H: body.H}
			rightR := gfx.Rect{X: body.X + halfW + 10, Y: body.Y, W: halfW, H: body.H}

			switch vm {
			case ViewTextOnly:
				c.FillRoundedRect(body, 8, pal.Layer)
				c.StrokeRoundedRect(body, 8, pal.Stroke, 1)
				c.DrawText(trTxt, gfx.Rect{X: body.X + 14, Y: body.Y + 12, W: body.W - 28, H: body.H - 24},
					gfx.TextStyle{Family: th.FontSans, Size: 13.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true}, pal.Ink)
			case ViewImageOnly:
				if trImg != nil {
					drawFitBmp(trBmp, trImg.Bounds().Dx(), trImg.Bounds().Dy(), body)
				}
			case ViewTextAndImage:
				if img != nil {
					drawFitBmp(origBmp, img.Bounds().Dx(), img.Bounds().Dy(), leftR)
				}
				c.FillRoundedRect(rightR, 8, pal.Layer)
				c.StrokeRoundedRect(rightR, 8, pal.Stroke, 1)
				c.DrawText(trTxt, gfx.Rect{X: rightR.X + 12, Y: rightR.Y + 12, W: rightR.W - 24, H: rightR.H - 24},
					gfx.TextStyle{Family: th.FontSans, Size: 13, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true}, pal.Ink)
			default: // ViewOriginalAndTranslated
				if img != nil {
					drawFitBmp(origBmp, img.Bounds().Dx(), img.Bounds().Dy(), leftR)
				}
				if trImg != nil {
					drawFitBmp(trBmp, trImg.Bounds().Dx(), trImg.Bounds().Dy(), rightR)
				}
			}
			return false
		},
		OnEvent: func(ev host.Event) {
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						switch b.id {
						case "lang":
							mu.Lock()
							langIdx = (langIdx + 1) % len(ai.SupportedLanguages)
							mu.Unlock()
							runTranslate()
						case "view":
							mu.Lock()
							viewMode = TranslateViewMode(b.idx)
							mu.Unlock()
							win.Invalidate()
						case "tts":
							mu.Lock()
							t := translatedText
							mu.Unlock()
							SpeakAsync(t)
						case "copy":
							mu.Lock()
							t := translatedText
							ti := translatedImg
							vm := viewMode
							mu.Unlock()
							if vm == ViewImageOnly && ti != nil {
								_ = winclip.SetImage(context.Background(), ti, true)
							} else {
								_ = winclip.SetText(context.Background(), t, winclip.WriteOptions{})
							}
						case "handoff":
							mu.Lock()
							t := translatedText
							ti := translatedImg
							mu.Unlock()
							if cb.OnHandoffToWorkspace != nil {
								cb.OnHandoffToWorkspace("translate", t, ti)
							}
							win.Close()
						}
						return
					}
				}
			} else if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
				win.Close()
			}
		},
		OnDestroy: func() {
			saveWindowSize("translate", win)
			com.Release(&origBmp)
			com.Release(&trBmp)
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	runTranslate()
	return win, nil
}

// ---------- 4. Editable Table Recognition Window (`Shift+Q`) ----------

// OpenTableWindow launches the AI Table Recognition spreadsheet editor (`XLSX` / `CSV` / Excel open).
func OpenTableWindow(img *image.NRGBA, client *ai.Client, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		mu       sync.Mutex
		win      *host.Window
		model    = NewTableModel(ai.TableResult{})
		loading  = true
		status   = "正在识别表格结构..."
		selR     = 0
		selC     = 0
		sortAsc  = true
		hits     []hitBtn
		hot      string
	)
	wDIP, hDIP := rememberedSize("table", 920, 580)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:     "SnipGlyph 表格识别与编辑",
		WidthDIP:  wDIP,
		HeightDIP: hDIP,
		Resizable: true,
		Backdrop:  host.BackdropMica,
		Dark:      th.Dark,
		Round:     host.RoundDefault,
		OnRender: func(c *gfx.Canvas, _ time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			c.FillRect(c.Bounds(), pal.WindowBg)

			mu.Lock()
			busy := loading
			st := status
			tm := model
			sr, sc := selR, selC
			mu.Unlock()

			hits = hits[:0]
			addBtn := func(id string, idx int, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, idx: idx, rect: r})
				bg, fg := pal.Control, pal.Ink
				if primary {
					bg, fg = pal.Accent, gfx.RGBA(255, 255, 255, 1)
				} else if active {
					bg, fg = pal.SelectedBg, pal.Accent
				} else if hot == fmt.Sprintf("%s:%d", id, idx) {
					bg = pal.ControlHover
				}
				c.FillRoundedRect(r, 5, bg)
				c.DrawText(lbl, r, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, fg)
			}

			x := float32(12)
			addBtn("add_row", 0, gfx.Rect{X: x, Y: 10, W: 64, H: 28}, "+ 插行", false, false)
			x += 70
			addBtn("del_row", 0, gfx.Rect{X: x, Y: 10, W: 64, H: 28}, "- 删行", false, false)
			x += 70
			addBtn("add_col", 0, gfx.Rect{X: x, Y: 10, W: 64, H: 28}, "+ 插列", false, false)
			x += 70
			addBtn("del_col", 0, gfx.Rect{X: x, Y: 10, W: 64, H: 28}, "- 删列", false, false)
			x += 70
			addBtn("sort", 0, gfx.Rect{X: x, Y: 10, W: 64, H: 28}, "列排序", false, false)
			x += 70
			addBtn("freeze", 0, gfx.Rect{X: x, Y: 10, W: 76, H: 28}, "冻结首行", tm.FreezeHeader, false)
			x += 82
			addBtn("exp_csv", 0, gfx.Rect{X: w - 266, Y: 10, W: 78, H: 28}, "导出 CSV", false, false)
			addBtn("open_xl", 0, gfx.Rect{X: w - 182, Y: 10, W: 82, H: 28}, "Excel 打开", false, false)
			addBtn("exp_xlsx", 0, gfx.Rect{X: w - 94, Y: 10, W: 82, H: 28}, "导出 XLSX", false, true)

			gridR := gfx.Rect{X: 12, Y: 48, W: w - 24, H: max(120, h-82)}
			c.FillRoundedRect(gridR, 8, pal.Layer)
			c.StrokeRoundedRect(gridR, 8, pal.Stroke, 1)

			if busy {
				c.DrawText(st, gridR, gfx.TextStyle{Family: th.FontSans, Size: 13.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
			} else {
				rows, cols := tm.NumRows(), tm.NumCols()
				rowHdrW := float32(36)
				colW := max(72, (gridR.W-rowHdrW-8)/float32(max(1, cols)))
				rowH := float32(28)

				// Column header bar (A, B, C...)
				for col := 0; col < cols; col++ {
					hr := gfx.Rect{X: gridR.X + rowHdrW + float32(col)*colW, Y: gridR.Y + 4, W: colW, H: 22}
					if hr.X+hr.W > gridR.X+gridR.W {
						break
					}
					c.FillRect(hr, pal.Control)
					c.StrokeRect(hr, pal.Stroke, 0.8)
					c.DrawText(ColName(col), hr, gfx.TextStyle{Family: th.FontMono, Size: 11, Weight: 600, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
				}
				// Cells
				for r := 0; r < rows; r++ {
					y := gridR.Y + 26 + float32(r)*rowH
					if y+rowH > gridR.Y+gridR.H {
						break
					}
					nh := gfx.Rect{X: gridR.X + 4, Y: y, W: rowHdrW - 4, H: rowH}
					c.FillRect(nh, pal.Control)
					c.DrawText(fmt.Sprintf("%d", r+1), nh, gfx.TextStyle{Family: th.FontMono, Size: 10.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
					for col := 0; col < cols; col++ {
						cr := gfx.Rect{X: gridR.X + rowHdrW + float32(col)*colW, Y: y, W: colW, H: rowH}
						if cr.X+cr.W > gridR.X+gridR.W {
							break
						}
						hits = append(hits, hitBtn{id: "cell", idx: r*1000 + col, rect: cr})
						if r == sr && col == sc {
							c.FillRect(cr, pal.SelectedBg)
						} else if r == 0 && tm.FreezeHeader {
							c.FillRect(cr, pal.Control)
						}
						c.StrokeRect(cr, pal.Stroke, 0.8)
						c.DrawText(tm.Cells[r][col], gfx.Rect{X: cr.X + 5, Y: cr.Y, W: cr.W - 10, H: cr.H},
							gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
					}
				}
			}

			c.DrawText(st, gfx.Rect{X: 16, Y: h - 26, W: w - 32, H: 20},
				gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
			return false
		},
		OnEvent: func(ev host.Event) {
			switch ev.Kind {
			case host.EventMouseDown:
				if ev.Button != host.ButtonLeft {
					return
				}
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						mu.Lock()
						switch b.id {
						case "cell":
							selR, selC = b.idx/1000, b.idx%1000
						case "add_row":
							model.InsertRow(selR + 1)
						case "del_row":
							model.DeleteRow(selR)
						case "add_col":
							model.InsertCol(selC + 1)
						case "del_col":
							model.DeleteCol(selC)
						case "sort":
							model.SortColumn(selC, sortAsc)
							sortAsc = !sortAsc
						case "freeze":
							model.FreezeHeader = !model.FreezeHeader
						case "exp_xlsx":
							data, err := model.ExportXLSX()
							mu.Unlock()
							if err == nil {
								if p, ok, _ := save.ShowClassicSaveDialog("", "table.xlsx"); ok {
									_ = os.WriteFile(p, data, 0o644)
								}
							}
							return
						case "open_xl":
							data, err := model.ExportXLSX()
							mu.Unlock()
							if err == nil {
								if f, err := os.CreateTemp("", "snipglyph-table-*.xlsx"); err == nil {
									_, _ = f.Write(data)
									name := f.Name()
									_ = f.Close()
									_ = exec.Command("cmd", "/c", "start", "", name).Start()
								}
							}
							return
						case "exp_csv":
							data, conflict := model.ExportCSV()
							if conflict {
								status = "提示: 存在合并单元格，CSV 格式不包含合并样式"
							}
							mu.Unlock()
							if p, ok, _ := save.ShowClassicSaveDialog("", "table.csv"); ok {
								_ = os.WriteFile(p, data, 0o644)
							}
							win.Invalidate()
							return
						}
						mu.Unlock()
						win.Invalidate()
						return
					}
				}
			case host.EventKeyDown:
				if ev.VK == 0x1B {
					win.Close()
				} else if ev.Mods.Ctrl && ev.VK == 0xBD { // Ctrl+- delete current row
					mu.Lock()
					model.DeleteRow(selR)
					mu.Unlock()
					win.Invalidate()
				}
			}
		},
		OnDestroy: func() { saveWindowSize("table", win) },
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)

	// Run VLM table extraction asynchronously.
	go func() {
		if client == nil {
			mu.Lock()
			loading = false
			status = "请先在设置 → AI 服务中配置多模态模型"
			mu.Unlock()
			host.Post(func() {
				if win != nil && !win.Closed() {
					win.Invalidate()
				}
			})
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		res, err := client.RecognizeTable(ctx, img)
		mu.Lock()
		loading = false
		if err != nil {
			status = "识别失败: " + err.Error()
		} else {
			model = NewTableModel(res)
			status = fmt.Sprintf("已识别 %d 行 × %d 列 (Ctrl+- 删行)", model.NumRows(), model.NumCols())
		}
		mu.Unlock()
		host.Post(func() {
			if win != nil && !win.Closed() {
				win.Invalidate()
			}
		})
	}()
	return win, nil
}

// ---------- 5. Formula Recognition Window (`Shift+F`) ----------

// OpenFormulaWindow launches the 3-pane multi-formula viewer + live RaTeX renderer + 7 delimiters & 7 copy formats.
func OpenFormulaWindow(img *image.NRGBA, client *ai.Client, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		mu         sync.Mutex
		win        *host.Window
		formulas   []ai.FormulaItem
		activeIdx  = 0
		delim      = DelimDollar
		loading    = true
		status     = "正在识别数学公式..."
		previewBmp *com.ID2D1Bitmap1
		dirty      bool
		hits       []hitBtn
	)
	wDIP, hDIP := rememberedSize("formula", 880, 520)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:     "SnipGlyph 公式识别 (RaTeX 原生渲染)",
		WidthDIP:  wDIP,
		HeightDIP: hDIP,
		Resizable: true,
		Backdrop:  host.BackdropMica,
		Dark:      th.Dark,
		Round:     host.RoundDefault,
		OnRender: func(c *gfx.Canvas, _ time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			c.FillRect(c.Bounds(), pal.WindowBg)

			mu.Lock()
			busy := loading
			st := status
			list := append([]ai.FormulaItem(nil), formulas...)
			idx := activeIdx
			dl := delim
			needRender := dirty
			dirty = false
			mu.Unlock()

			var curLatex string
			if idx >= 0 && idx < len(list) {
				curLatex = list[idx].LaTeX
			}
			hits = hits[:0]
			addBtn := func(id string, i int, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, idx: i, rect: r})
				bg, fg := pal.Control, pal.Ink
				if primary {
					bg, fg = pal.Accent, gfx.RGBA(255, 255, 255, 1)
				} else if active {
					bg, fg = pal.SelectedBg, pal.Accent
				}
				c.FillRoundedRect(r, 5, bg)
				c.DrawText(lbl, r, gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, fg)
			}

			// Top bar: delimiter switcher + 7 copy formats + Word/SVG export
			addBtn("delim", 0, gfx.Rect{X: 12, Y: 10, W: 118, H: 28}, "定界: "+DelimiterLabels[dl%7], true, false)
			addBtn("cp_latex", 0, gfx.Rect{X: 136, Y: 10, W: 64, H: 28}, "LaTeX", false, true)
			addBtn("cp_plain", 0, gfx.Rect{X: 206, Y: 10, W: 58, H: 28}, "纯文本", false, false)
			addBtn("cp_img", 0, gfx.Rect{X: 270, Y: 10, W: 52, H: 28}, "图像", false, false)
			addBtn("cp_mml", 0, gfx.Rect{X: 328, Y: 10, W: 64, H: 28}, "MathML", false, false)
			addBtn("cp_am", 0, gfx.Rect{X: 398, Y: 10, W: 76, H: 28}, "AsciiMath", false, false)
			addBtn("cp_typst", 0, gfx.Rect{X: 480, Y: 10, W: 56, H: 28}, "Typst", false, false)
			addBtn("cp_omml", 0, gfx.Rect{X: 542, Y: 10, W: 76, H: 28}, "Word OMML", false, false)
			addBtn("exp_docx", 0, gfx.Rect{X: w - 166, Y: 10, W: 76, H: 28}, "存 DOCX", false, false)
			addBtn("exp_svg", 0, gfx.Rect{X: w - 84, Y: 10, W: 72, H: 28}, "存 SVG", false, false)

			// 3 panes: Formula list (left) | RaTeX live render (top-right) | Wrapped LaTeX source (bottom-right)
			listR := gfx.Rect{X: 12, Y: 48, W: 180, H: h - 76}
			prevR := gfx.Rect{X: 202, Y: 48, W: w - 214, H: (h - 86) * 0.56}
			srcR := gfx.Rect{X: 202, Y: prevR.Y + prevR.H + 10, W: w - 214, H: h - 76 - prevR.H - 10}

			c.FillRoundedRect(listR, 8, pal.Layer)
			c.StrokeRoundedRect(listR, 8, pal.Stroke, 1)
			for i := range list {
				rr := gfx.Rect{X: listR.X + 8, Y: listR.Y + 8 + float32(i)*32, W: listR.W - 16, H: 28}
				addBtn("sel", i, rr, fmt.Sprintf("公式 #%d", i+1), i == idx, false)
			}

			c.FillRoundedRect(prevR, 8, pal.Layer)
			c.StrokeRoundedRect(prevR, 8, pal.Stroke, 1)
			if busy {
				c.DrawText(st, prevR, gfx.TextStyle{Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
			} else if curLatex != "" && native.Available() {
				if needRender || previewBmp == nil {
					col := uint32(0x111827FF)
					if th.Dark {
						col = 0xF8FAFCFF
					}
					if bgra, err := native.MathToBGRA(curLatex, true, 36, 1.5, col); err == nil {
						im := capture.BGRAToNRGBA(bgra.Pix, bgra.Width, bgra.Height, false)
						com.Release(&previewBmp)
						if bmp, err := win.Surface().NewBitmapFromNRGBA(im.Bounds().Dx(), im.Bounds().Dy(), im.Pix); err == nil {
							previewBmp = bmp
						}
					}
				}
				if previewBmp != nil {
					sz := previewBmp.GetPixelSize()
					iw, ih := float32(sz.Width), float32(sz.Height)
					sc := float32(math.Min(float64(prevR.W-24)/float64(max(1, iw)), float64(prevR.H-24)/float64(max(1, ih))))
					if sc > 1 {
						sc = 1
					}
					dw, dh := iw*sc, ih*sc
					c.DrawBitmap(previewBmp, gfx.Rect{X: prevR.X + (prevR.W-dw)*0.5, Y: prevR.Y + (prevR.H-dh)*0.5, W: dw, H: dh}, 1.0, false)
				}
			}

			c.FillRoundedRect(srcR, 8, pal.Layer)
			c.StrokeRoundedRect(srcR, 8, pal.Stroke, 1)
			c.DrawText(WrapFormula(curLatex, dl), gfx.Rect{X: srcR.X + 12, Y: srcR.Y + 10, W: srcR.W - 24, H: srcR.H - 20},
				gfx.TextStyle{Family: th.FontMono, Size: 12.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true}, pal.Ink)

			c.DrawText(st, gfx.Rect{X: 16, Y: h - 22, W: w - 32, H: 18},
				gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
			return false
		},
		OnEvent: func(ev host.Event) {
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						mu.Lock()
						var cur string
						if activeIdx >= 0 && activeIdx < len(formulas) {
							cur = formulas[activeIdx].LaTeX
						}
						dl := delim
						switch b.id {
						case "sel":
							activeIdx = b.idx
							dirty = true
						case "delim":
							delim = (delim + 1) % 7
						case "cp_latex":
							_ = winclip.SetText(context.Background(), WrapFormula(cur, dl), winclip.WriteOptions{})
							status = "已复制 LaTeX"
						case "cp_plain":
							_ = winclip.SetText(context.Background(), LaTeXToPlainText(cur), winclip.WriteOptions{})
							status = "已复制纯文本公式"
						case "cp_img":
							if bgra, err := native.MathToBGRA(cur, true, 48, 2.0, 0x111111FF); err == nil {
								im := capture.BGRAToNRGBA(bgra.Pix, bgra.Width, bgra.Height, false)
								_ = winclip.SetImage(context.Background(), im, true)
								status = "已复制公式图像"
							}
						case "cp_mml":
							if s, err := native.ConvertMath(cur, native.MathML, true); err == nil {
								_ = winclip.SetText(context.Background(), s, winclip.WriteOptions{})
								status = "已复制 MathML"
							}
						case "cp_am":
							if s, err := native.ConvertMath(cur, native.AsciiMath, true); err == nil {
								_ = winclip.SetText(context.Background(), s, winclip.WriteOptions{})
								status = "已复制 AsciiMath"
							}
						case "cp_typst":
							if s, err := native.ConvertMath(cur, native.MathTypst, true); err == nil {
								_ = winclip.SetText(context.Background(), s, winclip.WriteOptions{})
								status = "已复制 Typst"
							}
						case "cp_omml":
							if s, err := native.ConvertMath(cur, native.MathOMML, true); err == nil {
								_ = winclip.SetText(context.Background(), s, winclip.WriteOptions{})
								status = "已复制 Word OMML"
							}
						case "exp_docx":
							mu.Unlock()
							if omml, err := native.ConvertMath(cur, native.MathOMML, true); err == nil {
								if docx, err := pin.BuildDOCXWithOMML(omml); err == nil {
									if p, ok, _ := save.ShowClassicSaveDialog("", "formula.docx"); ok {
										_ = os.WriteFile(p, docx, 0o644)
									}
								}
							}
							return
						case "exp_svg":
							mu.Unlock()
							if svg, err := native.MathToSVG(cur, true, 36, 0x111111FF); err == nil {
								if p, ok, _ := save.ShowClassicSaveDialog("", "formula.svg"); ok {
									_ = os.WriteFile(p, []byte(svg), 0o644)
								}
							}
							return
						}
						mu.Unlock()
						win.Invalidate()
						return
					}
				}
			} else if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
				win.Close()
			}
		},
		OnDestroy: func() {
			saveWindowSize("formula", win)
			com.Release(&previewBmp)
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)

	go func() {
		if client == nil {
			mu.Lock()
			loading = false
			status = "请先在设置 → AI 服务中配置多模态模型"
			mu.Unlock()
			host.Post(func() {
				if win != nil && !win.Closed() {
					win.Invalidate()
				}
			})
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		list, err := client.RecognizeFormulas(ctx, img)
		mu.Lock()
		loading = false
		if err != nil {
			status = "识别失败: " + err.Error()
		} else {
			formulas = list
			activeIdx = 0
			dirty = true
			status = fmt.Sprintf("识别到 %d 个公式", len(list))
		}
		mu.Unlock()
		host.Post(func() {
			if win != nil && !win.Closed() {
				win.Invalidate()
			}
		})
	}()
	return win, nil
}

// ---------- 6. Document Recognition Window (`Shift+E`) ----------

// OpenDocumentWindow launches the split-pane Document Recognition window (Preview via Blitz + Markdown source)
// with `.docx` / `.pdf` / `.tex` (`snipglyph-assets/`) / `.md` export and `去除公式空格` toggle.
func OpenDocumentWindow(img *image.NRGBA, client *ai.Client, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		mu          sync.Mutex
		win         *host.Window
		markdown    string
		stripSpaces = false
		showPreview = true
		loading     = true
		status      = "正在识别文档结构与公式..."
		blitzBmp    *com.ID2D1Bitmap1
		dirty       bool
		hits        []hitBtn
	)
	wDIP, hDIP := rememberedSize("document", 960, 620)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:     "SnipGlyph 文档识别 (Blitz 排版预览)",
		WidthDIP:  wDIP,
		HeightDIP: hDIP,
		Resizable: true,
		Backdrop:  host.BackdropMica,
		Dark:      th.Dark,
		Round:     host.RoundDefault,
		OnRender: func(c *gfx.Canvas, _ time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			c.FillRect(c.Bounds(), pal.WindowBg)

			mu.Lock()
			busy := loading
			st := status
			md := markdown
			if stripSpaces {
				md = StripFormulaSpaces(md)
			}
			prevMode := showPreview
			needRender := dirty
			dirty = false
			mu.Unlock()

			hits = hits[:0]
			addBtn := func(id string, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, rect: r})
				bg, fg := pal.Control, pal.Ink
				if primary {
					bg, fg = pal.Accent, gfx.RGBA(255, 255, 255, 1)
				} else if active {
					bg, fg = pal.SelectedBg, pal.Accent
				}
				c.FillRoundedRect(r, 5, bg)
				c.DrawText(lbl, r, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, fg)
			}

			addBtn("mode_prev", gfx.Rect{X: 12, Y: 10, W: 72, H: 28}, "渲染预览", prevMode, false)
			addBtn("mode_md", gfx.Rect{X: 90, Y: 10, W: 84, H: 28}, "Markdown", !prevMode, false)
			addBtn("strip_sp", gfx.Rect{X: 180, Y: 10, W: 96, H: 28}, "去公式空格", stripSpaces, false)
			addBtn("copy_md", gfx.Rect{X: 282, Y: 10, W: 64, H: 28}, "复制", false, false)

			addBtn("exp_md", gfx.Rect{X: w - 332, Y: 10, W: 74, H: 28}, "存 MD", false, false)
			addBtn("exp_tex", gfx.Rect{X: w - 252, Y: 10, W: 74, H: 28}, "存 LaTeX", false, false)
			addBtn("exp_pdf", gfx.Rect{X: w - 172, Y: 10, W: 74, H: 28}, "存 PDF", false, false)
			addBtn("exp_docx", gfx.Rect{X: w - 92, Y: 10, W: 80, H: 28}, "存 Word", false, true)

			body := gfx.Rect{X: 12, Y: 48, W: w - 24, H: max(140, h-78)}
			c.FillRoundedRect(body, 8, pal.Layer)
			c.StrokeRoundedRect(body, 8, pal.Stroke, 1)

			if busy {
				c.DrawText(st, body, gfx.TextStyle{Family: th.FontSans, Size: 13.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
			} else if prevMode && native.Available() && md != "" {
				if needRender || blitzBmp == nil {
					bw := uint32(max(320, int(body.W-24)))
					if sess, err := native.NewHTMLSession(md, true, bw, 1.0, th.Dark); err == nil {
						_, mh, _ := sess.Measure(bw, 1.0)
						rh := uint32(min(4096, max(int(body.H-24), mh+24)))
						if bgra, err := sess.RenderBGRA(bw, rh, 0); err == nil {
							im := capture.BGRAToNRGBA(bgra.Pix, bgra.Width, bgra.Height, true)
							com.Release(&blitzBmp)
							if bmp, err := win.Surface().NewBitmapFromNRGBA(im.Bounds().Dx(), im.Bounds().Dy(), im.Pix); err == nil {
								blitzBmp = bmp
							}
						}
						_ = sess.Close()
					}
				}
				if blitzBmp != nil {
					sz := blitzBmp.GetPixelSize()
					c.PushClip(gfx.Rect{X: body.X + 8, Y: body.Y + 8, W: body.W - 16, H: body.H - 16})
					c.DrawBitmap(blitzBmp, gfx.Rect{X: body.X + 12, Y: body.Y + 12, W: float32(sz.Width), H: float32(sz.Height)}, 1.0, false)
					c.PopClip()
				}
			} else {
				c.DrawText(md, gfx.Rect{X: body.X + 12, Y: body.Y + 10, W: body.W - 24, H: body.H - 20},
					gfx.TextStyle{Family: th.FontMono, Size: 12, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true}, pal.Ink)
			}

			c.DrawText(st, gfx.Rect{X: 16, Y: h - 22, W: w - 32, H: 18},
				gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
			return false
		},
		OnEvent: func(ev host.Event) {
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						mu.Lock()
						md := markdown
						if stripSpaces {
							md = StripFormulaSpaces(md)
						}
						switch b.id {
						case "mode_prev":
							showPreview = true
						case "mode_md":
							showPreview = false
						case "strip_sp":
							stripSpaces = !stripSpaces
							dirty = true
						case "copy_md":
							_ = winclip.SetText(context.Background(), md, winclip.WriteOptions{})
							status = "已复制 Markdown"
						case "exp_md":
							mu.Unlock()
							if p, ok, _ := save.ShowClassicSaveDialog("", "document.md"); ok {
								base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
								_, _ = ExportDocumentMD(filepath.Dir(p), base, md, nil)
							}
							return
						case "exp_tex":
							mu.Unlock()
							if p, ok, _ := save.ShowClassicSaveDialog("", "document.tex"); ok {
								base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
								_, _ = ExportDocumentLaTeX(filepath.Dir(p), base, md, nil)
							}
							return
						case "exp_pdf":
							mu.Unlock()
							if data, err := ExportDocumentPDF(md, 820); err == nil {
								if p, ok, _ := save.ShowClassicSaveDialog("", "document.pdf"); ok {
									_ = os.WriteFile(p, data, 0o644)
								}
							}
							return
						case "exp_docx":
							mu.Unlock()
							if data, err := ExportDocumentDOCX(md, nil); err == nil {
								if p, ok, _ := save.ShowClassicSaveDialog("", "document.docx"); ok {
									_ = os.WriteFile(p, data, 0o644)
								}
							}
							return
						}
						mu.Unlock()
						win.Invalidate()
						return
					}
				}
			} else if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
				win.Close()
			}
		},
		OnDestroy: func() {
			saveWindowSize("document", win)
			com.Release(&blitzBmp)
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)

	go func() {
		if client == nil {
			mu.Lock()
			loading = false
			status = "请先在设置 → AI 服务中配置多模态模型"
			mu.Unlock()
			host.Post(func() {
				if win != nil && !win.Closed() {
					win.Invalidate()
				}
			})
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		defer cancel()
		res, err := client.RecognizeDocument(ctx, img)
		mu.Lock()
		loading = false
		if err != nil {
			status = "识别失败: " + err.Error()
		} else {
			markdown = res.Markdown
			dirty = true
			status = "文档识别完成 (支持导出 Word / PDF / LaTeX / Markdown)"
		}
		mu.Unlock()
		host.Post(func() {
			if win != nil && !win.Closed() {
				win.Invalidate()
			}
		})
	}()
	return win, nil
}
