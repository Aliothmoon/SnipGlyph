//go:build windows

package recog

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/pin"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/shellexec"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/winclip"
)

// CommonCallbacks wires all recognition windows to SnipGlyph's unified Workspace & Toast system.
type CommonCallbacks struct {
	OnHandoffToWorkspace func(kind string, payload string, img *image.NRGBA)
	OnPinFormula         func(latex string)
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
	if w == nil || w.Closed() || w.Maximized() || w.Minimized() {
		return
	}
	winSizeMu.Lock()
	winSizes[key] = [2]int{int(w.WidthDIP()), int(w.HeightDIP())}
	winSizeMu.Unlock()
}

func newRecogTitleBar(title string, icon icons.ID, winPtr **host.Window, topMost *bool) *widget.TitleBar {
	tb := widget.NewTitleBar(title, icon)
	tb.ShowMin = true
	tb.ShowMax = true
	pinBtn := &widget.Button{
		Kind:    widget.ButtonIcon,
		Icon:    icons.Topmost,
		Tooltip: i18n.Tr("窗口置顶"),
		Active:  *topMost,
	}
	pinBtn.OnClick = func() {
		*topMost = !*topMost
		pinBtn.Active = *topMost
		if w := *winPtr; w != nil && !w.Closed() {
			w.SetTopMost(*topMost)
			w.Invalidate()
		}
	}
	tb.Extra = []*widget.Button{pinBtn}
	tb.OnMinimize = func() {
		if w := *winPtr; w != nil && !w.Closed() {
			w.Minimize()
		}
	}
	tb.OnMaximize = func() {
		if w := *winPtr; w != nil && !w.Closed() {
			w.ToggleMaximize()
		}
	}
	tb.OnClose = func() {
		if w := *winPtr; w != nil && !w.Closed() {
			w.FadeClose(theme.Current().ReducedMotion, nil)
		}
	}
	return tb
}

// newWindowSpeaker returns a Speaker that repaints *winPtr whenever its reading starts,
// pauses, resumes or ends.
func newWindowSpeaker(winPtr **host.Window) *Speaker {
	return NewSpeaker(func() {
		host.Post(func() {
			if w := *winPtr; w != nil && !w.Closed() {
				w.Invalidate()
			}
		})
	})
}

// speechButtonLabel is the read-aloud button's label: it starts reading, then pauses and
// resumes it.
func speechButtonLabel(st SpeechState) string {
	switch st {
	case SpeechSpeaking:
		return i18n.Tr("暂停")
	case SpeechPaused:
		return i18n.Tr("继续")
	}
	return i18n.Tr("朗读")
}

// toggleSpeech starts reading text aloud, or pauses or resumes the reading under way.
func toggleSpeech(s *Speaker, text string) {
	if s.State() == SpeechIdle {
		s.Speak(text)
	} else {
		s.TogglePause()
	}
}

func clampScroll(cur, delta, maxVal float32) float32 {
	if maxVal <= 0 {
		return 0
	}
	next := cur + delta
	if next < 0 {
		return 0
	}
	if next > maxVal {
		return maxVal
	}
	return next
}

func wheelStepDIP(wheelDelta int) float32 {
	if wheelDelta == 0 {
		return 0
	}
	return (float32(-wheelDelta) / 120.0) * 52.0
}

// drawBusy draws a spinning progress ring above label, both centred in r, while an AI
// request runs, and reports whether the ring needs another frame.
func drawBusy(c *gfx.Canvas, th *theme.Theme, ring *widget.ProgressRing, r gfx.Rect, label string, now time.Time) bool {
	const ringDIP, gap, labelH = 32, 14, 22
	top := r.Y + (r.H-ringDIP-gap-labelH)*0.5
	ring.Bounds = gfx.Rect{X: r.X + (r.W-ringDIP)*0.5, Y: top, W: ringDIP, H: ringDIP}
	anim := ring.Draw(c, th, now)
	c.DrawText(label, gfx.Rect{X: r.X + 12, Y: top + ringDIP + gap, W: max(1, r.W-24), H: labelH},
		gfx.TextStyle{Family: th.FontSans, Size: 13.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true}, th.Palette.Ink2)
	return anim
}

// ---------- 1. Enhanced Offline OCR + Barcode Dual-Pane Window (`Shift+C`) ----------

func OpenOCRWindow(img *image.NRGBA, res ocr.Result, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	opts := FormatOptions{ParaMode: ParaSmart, FilterWatermarks: true}
	formatted, spans := FormatOCR(res, opts)

	var barcodes []native.BarcodeHit

	var (
		win       *host.Window
		topMost   = false
		tb        = newRecogTitleBar(i18n.Tr("SnipGlyph 文字与条码识别"), icons.OCR, &win, &topMost)
		imgBmp    *com.ID2D1Bitmap1
		imgRect   gfx.Rect
		rightRect gfx.Rect
		imgScale  float32
		selected  = -1
		scrollY   float32
		maxScroll float32
		hits      []hitBtn
		hot       string
	)
	speaker := newWindowSpeaker(&win)
	reformat := func() {
		formatted, spans = FormatOCR(res, opts)
		if selected >= len(spans) {
			selected = -1
		}
		if win != nil {
			win.Invalidate()
		}
	}

	wDIP, hDIP := rememberedSize("ocr", 920, 600)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("SnipGlyph 文字与条码识别"),
		WidthDIP:     wDIP,
		HeightDIP:    hDIP,
		MinWidthDIP:  760,
		MinHeightDIP: 380,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			tb.Layout(w, win.Maximized())
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, th, now)

			barY := tb.Height + 6
			hits = hits[:0]
			addBtn := func(id string, idx int, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, idx: idx, rect: r})
				widget.DrawPillButton(c, th, r, lbl, icons.None, hot == fmt.Sprintf("%s:%d", id, idx), active, primary, false, false)
			}

			paraLbl := [3]string{i18n.Tr("智能分段"), i18n.Tr("合并换行"), i18n.Tr("保留换行")}[opts.ParaMode%3]
			punctLbl := [3]string{i18n.Tr("原标点"), i18n.Tr("英标点"), i18n.Tr("中标点")}[opts.Punct%3]
			vertLbl := [3]string{i18n.Tr("横排"), i18n.Tr("竖排右→左"), i18n.Tr("竖排左→右")}[opts.VertOrder%3]
			x := float32(12)
			addBtn("para", 0, gfx.Rect{X: x, Y: barY, W: 76, H: 28}, paraLbl, true, false)
			x += 82
			addBtn("spaces", 0, gfx.Rect{X: x, Y: barY, W: 64, H: 28}, i18n.Tr("去空格"), opts.StripSpaces, false)
			x += 70
			addBtn("punct", 0, gfx.Rect{X: x, Y: barY, W: 64, H: 28}, punctLbl, opts.Punct != PunctKeep, false)
			x += 70
			addBtn("vert", 0, gfx.Rect{X: x, Y: barY, W: 82, H: 28}, vertLbl, opts.VertOrder != VertNone, false)
			x += 88
			addBtn("wm", 0, gfx.Rect{X: x, Y: barY, W: 64, H: 28}, i18n.Tr("去水印"), opts.FilterWatermarks, false)
			x += 70
			ttsSt := speaker.State()
			addBtn("tts", 0, gfx.Rect{X: x, Y: barY, W: 58, H: 28}, speechButtonLabel(ttsSt), ttsSt != SpeechIdle, false)
			if ttsSt != SpeechIdle {
				addBtn("tts_stop", 0, gfx.Rect{X: x + 64, Y: barY, W: 58, H: 28}, i18n.Tr("停止"), false, false)
			}

			addBtn("handoff", 0, gfx.Rect{X: w - 188, Y: barY, W: 86, H: 28}, i18n.Tr("切入工作台"), false, false)
			addBtn("copy", 0, gfx.Rect{X: w - 96, Y: barY, W: 84, H: 28}, i18n.Tr("复制全部"), false, true)

			paneY := barY + 38
			paneH := max(120, h-paneY-12)
			if len(barcodes) > 0 {
				paneH -= 42
			}
			halfW := (w - 32) * 0.5
			leftR := gfx.Rect{X: 12, Y: paneY, W: halfW, H: paneH}
			rightR := gfx.Rect{X: 20 + halfW, Y: paneY, W: halfW, H: paneH}
			rightRect = rightR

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
							c.FillRect(br, gfx.RGBA(4, 133, 247, 0.28))
							c.StrokeRect(br, pal.Accent, 1.8)
						} else {
							c.StrokeRect(br, gfx.RGBA(4, 133, 247, 0.35), 1)
						}
					}
				}
			}

			c.FillRoundedRect(rightR, 8, pal.Layer)
			c.StrokeRoundedRect(rightR, 8, pal.Stroke, 1)
			contentH := float32(len(spans)) * 26
			maxScroll = max(0, contentH-(rightR.H-16))
			scrollY = clampScroll(scrollY, 0, maxScroll)

			c.PushClip(gfx.Rect{X: rightR.X + 2, Y: rightR.Y + 4, W: rightR.W - 4, H: rightR.H - 8})
			for i, sp := range spans {
				ry := rightR.Y + 8 + float32(i)*26 - scrollY
				if ry+24 < rightR.Y || ry > rightR.Bottom() {
					continue
				}
				rowR := gfx.Rect{X: rightR.X + 8, Y: ry, W: rightR.W - 16, H: 24}
				hits = append(hits, hitBtn{id: "span", idx: i, rect: rowR})
				if i == selected {
					c.FillRoundedRect(rowR, 4, pal.SelectedBg)
				} else if hot == fmt.Sprintf("span:%d", i) {
					c.FillRoundedRect(rowR, 4, pal.ControlHover)
				}
				c.DrawText(sp.Text, gfx.Rect{X: rowR.X + 6, Y: rowR.Y, W: rowR.W - 12, H: rowR.H},
					gfx.TextStyle{Family: th.FontSans, Size: 12.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
			}
			c.PopClip()
			if len(spans) == 0 {
				c.DrawText(i18n.Tr("未识别到文字"), rightR, gfx.TextStyle{Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
			}

			if len(barcodes) > 0 {
				barR := gfx.Rect{X: 12, Y: h - 42, W: w - 24, H: 32}
				c.FillRoundedRect(barR, 6, pal.Layer)
				c.StrokeRoundedRect(barR, 6, pal.Stroke, 1)
				first := barcodes[0]
				c.DrawText(i18n.Trf("条码/二维码 [%s]: %s", first.Format, first.Text), gfx.Rect{X: barR.X + 10, Y: barR.Y, W: barR.W - 110, H: barR.H},
					gfx.TextStyle{Family: th.FontMono, Size: 11.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
				addBtn("copy_bc", 0, gfx.Rect{X: barR.X + barR.W - 92, Y: barR.Y + 4, W: 84, H: 24}, i18n.Tr("复制条码"), false, false)
			}
			return anim
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			switch ev.Kind {
			case host.EventMouseWheel:
				if rightRect.Contains(ev.X, ev.Y) || maxScroll > 0 {
					old := scrollY
					scrollY = clampScroll(scrollY, wheelStepDIP(ev.WheelDelta), maxScroll)
					if scrollY != old {
						win.Invalidate()
					}
				}
			case host.EventMouseMove:
				old := hot
				hot = ""
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						hot = fmt.Sprintf("%s:%d", b.id, b.idx)
						break
					}
				}
				if hot != "" {
					win.SetCursor(host.CursorHand)
				} else {
					win.SetCursor(host.CursorArrow)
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
					winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
						if err == nil && cb.OnToast != nil {
							cb.OnToast(i18n.Tr("已复制文字"))
						}
					})
				} else if ev.VK == 0x1B {
					win.FadeClose(curTh.ReducedMotion, nil)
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
							toggleSpeech(speaker, formatted)
						case "tts_stop":
							speaker.Stop()
						case "copy":
							txt := formatted
							winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
								if err == nil && cb.OnToast != nil {
									cb.OnToast(i18n.Tr("已复制全部识别文字"))
								}
							})
						case "copy_bc":
							if len(barcodes) > 0 {
								bc := barcodes[0].Text
								winclip.SetTextAsync(bc, winclip.WriteOptions{}, func(err error) {
									if err == nil && cb.OnToast != nil {
										cb.OnToast(i18n.Tr("已复制条码内容"))
									}
								})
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
				if imgRect.Contains(ev.X, ev.Y) && imgScale > 0 {
					ix := int((ev.X - imgRect.X) / imgScale)
					iy := int((ev.Y - imgRect.Y) / imgScale)
					selected = -1
					for i, sp := range spans {
						if ix >= sp.Box.Min.X && ix <= sp.Box.Max.X && iy >= sp.Box.Min.Y && iy <= sp.Box.Max.Y {
							selected = i
							targetY := float32(i) * 26
							if targetY < scrollY || targetY+26 > scrollY+rightRect.H-16 {
								scrollY = clampScroll(targetY-rightRect.H*0.35, 0, maxScroll)
							}
							break
						}
					}
					win.Invalidate()
				}
			}
		},
		OnDestroy: func() {
			speaker.Stop()
			saveWindowSize("ocr", win)
			com.Release(&imgBmp)
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	if img != nil && native.Available() {
		go func(srcImg *image.NRGBA) {
			hits, err := native.DecodeBarcodesBGRA(capture.NRGBAToBGRA(srcImg), srcImg.Bounds().Dx(), srcImg.Bounds().Dy(), false)
			if err == nil && len(hits) > 0 {
				host.Post(func() {
					if win != nil && !win.Closed() {
						barcodes = hits
						win.Invalidate()
					}
				})
			}
		}(img)
	}
	return win, nil
}

// ---------- 2. Dedicated 20+ Industrial Barcode & QR Window ----------

func OpenBarcodeWindow(hitsList []native.BarcodeHit, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		win       *host.Window
		topMost   = false
		tb        = newRecogTitleBar(i18n.Tr("SnipGlyph 条码与二维码识别"), icons.QRCode, &win, &topMost)
		btns      []hitBtn
		hot       string
		scrollY   float32
		maxScroll float32
	)
	wDIP, hDIP := rememberedSize("barcode", 560, 400)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("SnipGlyph 条码与二维码识别"),
		WidthDIP:     wDIP,
		HeightDIP:    hDIP,
		MinWidthDIP:  420,
		MinHeightDIP: 280,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			tb.Layout(w, win.Maximized())
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, th, now)
			btns = btns[:0]

			hdrY := tb.Height + 6
			c.DrawText(i18n.Trf("共识别到 %d 个条码 / 二维码", len(hitsList)), gfx.Rect{X: 14, Y: hdrY, W: w - 28, H: 22},
				gfx.TextStyle{Family: th.FontSans, Size: 13, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink)

			listTop := hdrY + 28
			listR := gfx.Rect{X: 10, Y: listTop, W: w - 20, H: max(80, h-listTop-12)}
			maxScroll = max(0, float32(len(hitsList))*74-listR.H)
			scrollY = clampScroll(scrollY, 0, maxScroll)

			c.PushClip(listR)
			for i, hit := range hitsList {
				y := listTop + float32(i)*74 - scrollY
				if y+66 < listR.Y || y > listR.Bottom() {
					continue
				}
				card := gfx.Rect{X: 14, Y: y, W: w - 28, H: 66}
				c.FillRoundedRect(card, 7, pal.Layer)
				c.StrokeRoundedRect(card, 7, pal.Stroke, 1)
				c.DrawText(hit.Format, gfx.Rect{X: card.X + 10, Y: card.Y + 6, W: 140, H: 18},
					gfx.TextStyle{Family: th.FontMono, Size: 10.5, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Accent)
				c.DrawText(hit.Text, gfx.Rect{X: card.X + 10, Y: card.Y + 26, W: card.W - 140, H: 32},
					gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)

				cpR := gfx.Rect{X: card.X + card.W - 68, Y: card.Y + 19, W: 58, H: 28}
				btns = append(btns, hitBtn{id: "copy", idx: i, rect: cpR})
				widget.DrawPillButton(c, th, cpR, i18n.Tr("复制"), icons.None, hot == fmt.Sprintf("copy:%d", i), false, true, false, false)
				if strings.HasPrefix(hit.Text, "http://") || strings.HasPrefix(hit.Text, "https://") {
					opR := gfx.Rect{X: card.X + card.W - 132, Y: card.Y + 19, W: 58, H: 28}
					btns = append(btns, hitBtn{id: "open", idx: i, rect: opR})
					widget.DrawPillButton(c, th, opR, i18n.Tr("打开"), icons.None, hot == fmt.Sprintf("open:%d", i), false, false, false, false)
				}
			}
			c.PopClip()
			return anim
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			switch ev.Kind {
			case host.EventMouseWheel:
				if maxScroll > 0 {
					old := scrollY
					scrollY = clampScroll(scrollY, wheelStepDIP(ev.WheelDelta), maxScroll)
					if scrollY != old {
						win.Invalidate()
					}
				}
			case host.EventMouseMove:
				old := hot
				hot = ""
				for _, b := range btns {
					if b.rect.Contains(ev.X, ev.Y) {
						hot = fmt.Sprintf("%s:%d", b.id, b.idx)
						break
					}
				}
				if hot != "" {
					win.SetCursor(host.CursorHand)
				} else {
					win.SetCursor(host.CursorArrow)
				}
				if hot != old {
					win.Invalidate()
				}
			case host.EventMouseDown:
				if ev.Button == host.ButtonLeft {
					for _, b := range btns {
						if b.rect.Contains(ev.X, ev.Y) {
							if b.id == "copy" {
								txt := hitsList[b.idx].Text
								winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
									if err == nil && cb.OnToast != nil {
										cb.OnToast(i18n.Tr("已复制条码内容"))
									}
								})
							} else if b.id == "open" {
								shellexec.Start(hitsList[b.idx].Text, "", "")
							}
							return
						}
					}
				}
			case host.EventKeyDown:
				if ev.VK == 0x1B {
					win.FadeClose(curTh.ReducedMotion, nil)
				}
			}
		},
		OnDestroy: func() { saveWindowSize("barcode", win) },
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}

// ---------- 3. AI In-Place Image & Text Translation Window (`Ctrl+Q`) ----------

type TranslateViewMode int

const (
	ViewTextOnly TranslateViewMode = iota
	ViewTextAndImage
	ViewImageOnly
	ViewOriginalAndTranslated
)

func recogLangLabel(code string) string {
	trimmed := strings.TrimSpace(code)
	names := i18n.Current().LangNames
	if n, ok := names[trimmed]; ok {
		return n
	}
	if n, ok := names[strings.ToLower(trimmed)]; ok {
		return n
	}
	return trimmed
}

func buildRecogTranslateLangs(primaryLang, fallbackLang, rawText string) (langs []ai.Language, labels []string, selected int) {
	langs = append([]ai.Language(nil), ai.SupportedLanguages...)
	primary := strings.TrimSpace(primaryLang)
	if primary != "" && !strings.EqualFold(primary, "auto") {
		resolvedPrimary := ai.LookupLanguage(primary)
		found := false
		for _, l := range langs {
			if strings.EqualFold(l.Code, resolvedPrimary.Code) {
				found = true
				break
			}
		}
		if !found {
			resolvedPrimary.Name = recogLangLabel(resolvedPrimary.Code)
			langs = append(langs, resolvedPrimary)
		}
	}
	_, resolvedTarget := ai.ResolveTargetLanguageWithThreshold(rawText, primary, fallbackLang, 0.60)
	resolvedCode := ai.LookupLanguage(resolvedTarget).Code
	labels = make([]string, len(langs)+1)
	for i, l := range langs {
		labels[i] = i18n.Tr("目标: ") + l.Name
		if strings.EqualFold(l.Code, resolvedCode) {
			selected = i
		}
	}
	labels[len(langs)] = i18n.Tr("自定义…")
	return langs, labels, selected
}

func OpenTranslateWindow(img *image.NRGBA, ocrRes ocr.Result, rawText string, client *ai.Client, primaryLang, fallbackLang string, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		mu               sync.Mutex
		win              *host.Window
		topMost          = false
		tb               = newRecogTitleBar(i18n.Tr("SnipGlyph AI 截图与原位翻译"), icons.Translate, &win, &topMost)
		viewMode         = ViewOriginalAndTranslated
		langIdx          = 0
		smartMerge       = true
		blocks           []ai.TranslateBlock
		editBlkIdx       = -1
		blockEd          = text.New(text.Config{Placeholder: i18n.Tr("点击译图中的文字块可直接修改译文...")})
		syncingBlkEd     = false
		cmp              = save.NewSplitCompareView() // zoomable original / translation view
		cmpTr            *image.NRGBA                 // the translation cmp shows
		pressed          bool                         // a left press on the image, to tell a click from a pan
		pressX, pressY   float32
		translatedImg    *image.NRGBA
		translatedText   string
		translatedTarget string
		loading          bool
		ring             widget.ProgressRing
		errMsg           string
		transGen         uint64
		transCancel      context.CancelFunc
		editGen          uint64
		editTimer        *time.Timer
		trDirty          bool
		scrollY          float32
		hits             []hitBtn
		hot              string
	)
	speaker := newWindowSpeaker(&win)
	if img == nil {
		viewMode = ViewTextOnly
	} else {
		cmp.SetBefore(imgcodec.FromNRGBA(img))
	}
	cmp.BeforeLabel, cmp.AfterLabel, cmp.NoUpscale = i18n.Tr("原图"), i18n.Tr("译图"), true
	rebuildBlocks := func(merged bool) {
		if merged {
			blocks = MergeLayoutBlocks(ocrRes.Lines)
		} else {
			blocks = BuildLineBlocks(ocrRes.Lines)
		}
		editBlkIdx = -1
	}
	rebuildBlocks(smartMerge)
	applyBlockEdit := func(val string) {
		if syncingBlkEd {
			return
		}
		mu.Lock()
		if editBlkIdx < 0 || editBlkIdx >= len(blocks) {
			mu.Unlock()
			return
		}
		blocks[editBlkIdx].Translated = val
		blkSnap := blocks[editBlkIdx]
		blkTarget := translate.Lang(translatedTarget)
		lines := make([]string, len(blocks))
		for i, b := range blocks {
			lines[i] = b.Translated
		}
		translatedText = strings.Join(lines, "\n")
		if img == nil {
			mu.Unlock()
			return
		}
		editGen++
		gen := editGen
		if editTimer != nil {
			editTimer.Stop()
		}
		editTimer = time.AfterFunc(100*time.Millisecond, func() {
			patch, padR := renderBlockPatch(img, blkSnap, blkTarget)
			if patch == nil || padR.Empty() {
				return
			}
			host.Post(func() {
				if win == nil || win.Closed() {
					return
				}
				mu.Lock()
				if editGen != gen {
					mu.Unlock()
					return
				}
				if translatedImg == nil || translatedImg.Bounds() != img.Bounds() {
					translatedImg = RenderTranslatedImage(img, blocks, translate.Lang(translatedTarget))
				} else {
					blitNRGBARect(translatedImg, patch, padR.Min.X, padR.Min.Y)
				}
				trDirty = true
				mu.Unlock()
				win.Invalidate()
			})
		})
		mu.Unlock()
	}
	if rawText == "" {
		rawText = ocrRes.Text()
	}
	langs, langNames, langIdx := buildRecogTranslateLangs(primaryLang, fallbackLang, rawText)
	ddLang := widget.NewDropdown(langNames, langIdx)
	isCustomTarget := func(li int) bool { return li == len(langs) }
	var customLangEd *text.Editor
	currentTarget := func(li int) (code, label string) {
		if isCustomTarget(li) {
			if customLangEd == nil {
				return "", ""
			}
			code = strings.TrimSpace(customLangEd.Text())
			if code == "" {
				return "", ""
			}
			return code, recogLangLabel(code)
		}
		if li >= 0 && li < len(langs) {
			return langs[li].Code, langs[li].Name
		}
		return "en", "English"
	}

	runTranslate := func() {
		mu.Lock()
		if client == nil {
			errMsg = i18n.Tr("请先在设置 → AI 服务中配置翻译接口或 API Key")
			mu.Unlock()
			if win != nil {
				win.Invalidate()
			}
			return
		}
		targetCode, _ := currentTarget(langIdx)
		if targetCode == "" {
			loading = false
			errMsg = ""
			mu.Unlock()
			if win != nil {
				win.Invalidate()
			}
			return
		}
		srcBlocks := append([]ai.TranslateBlock(nil), blocks...)
		if transCancel != nil {
			transCancel()
		}
		transGen++
		gen := transGen
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		transCancel = cancel
		loading = true
		errMsg = ""
		scrollY = 0
		mu.Unlock()
		if win != nil {
			win.Invalidate()
		}

		go func() {
			defer cancel()
			if len(srcBlocks) > 0 && img != nil {
				resBlks, err := client.TranslateBlocks(ctx, srcBlocks, "auto", targetCode)
				mu.Lock()
				if gen != transGen {
					mu.Unlock()
					return
				}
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
					translatedTarget = targetCode
					translatedImg = RenderTranslatedImage(img, resBlks, translate.Lang(targetCode))
					trDirty = true
				}
				mu.Unlock()
			} else {
				tr, err := client.TranslateText(ctx, rawText, "auto", targetCode)
				mu.Lock()
				if gen != transGen {
					mu.Unlock()
					return
				}
				loading = false
				if err != nil {
					errMsg = err.Error()
				} else {
					translatedText = tr
					translatedTarget = targetCode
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

	customLangEd = text.New(text.Config{
		FontSize:    12.5,
		Placeholder: "fa",
		OnSubmit: func(string) {
			runTranslate()
		},
	})

	ddLang.OnChange = func(idx int) {
		mu.Lock()
		langIdx = idx
		mu.Unlock()
		reduced := theme.Current().ReducedMotion
		if isCustomTarget(idx) {
			if win != nil {
				blockEd.Focus(win, false, true)
				customLangEd.Focus(win, true, reduced)
			}
			if strings.TrimSpace(customLangEd.Text()) != "" {
				runTranslate()
				return
			}
			if win != nil {
				win.Invalidate()
			}
			return
		}
		if customLangEd.Focused() && win != nil {
			customLangEd.Focus(win, false, reduced)
		}
		runTranslate()
	}

	wDIP, hDIP := rememberedSize("translate", 960, 620)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("SnipGlyph AI 截图与原位翻译"),
		WidthDIP:     wDIP,
		HeightDIP:    hDIP,
		MinWidthDIP:  780,
		MinHeightDIP: 400,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			tb.Layout(w, win.Maximized())
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, th, now)

			mu.Lock()
			vm := viewMode
			li := langIdx
			trTxt := translatedText
			trTarget := translatedTarget
			trImg := translatedImg
			busy := loading
			eMsg := errMsg
			dirty := trDirty
			trDirty = false
			mu.Unlock()

			barY := tb.Height + 6
			ddW := float32(136)
			if isCustomTarget(li) {
				ddW = 104
			}
			ddLang.Bounds = gfx.Rect{X: 12, Y: barY, W: ddW, H: 28}
			vx := ddLang.Bounds.Right() + 8
			if isCustomTarget(li) {
				customLangEd.SetBounds(gfx.Rect{X: ddLang.Bounds.Right() + 6, Y: barY, W: 64, H: 28})
				vx = customLangEd.Bounds().Right() + 8
			} else {
				customLangEd.SetBounds(gfx.Rect{})
			}
			hits = hits[:0]
			addBtn := func(id string, idx int, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, idx: idx, rect: r})
				widget.DrawPillButton(c, th, r, lbl, icons.None, hot == fmt.Sprintf("%s:%d", id, idx), active, primary, false, false)
			}

			_, langLabel := currentTarget(li)
			viewNames := [4]string{i18n.Tr("仅文本"), i18n.Tr("文本与图像"), i18n.Tr("仅图像"), i18n.Tr("原图译图")}
			ttsSt := speaker.State()
			ttsN := float32(1) // the read-aloud button, plus a stop button while reading
			if ttsSt != SpeechIdle {
				ttsN = 2
			}
			viewW, mergeW, ttsW, btnGap := float32(76), float32(76), float32(58), float32(6)
			midAvail := (w - 196) - vx
			if need := 4*viewW + mergeW + ttsN*ttsW + (4+ttsN)*btnGap; midAvail < need && midAvail > 0 {
				btnGap = 4
				scale := max(0.68, (midAvail-(4+ttsN)*btnGap)/(4*viewW+mergeW+ttsN*ttsW))
				viewW = float32(int(viewW * scale))
				mergeW = float32(int(mergeW * scale))
				ttsW = float32(int(ttsW * scale))
			}
			for i, vn := range viewNames {
				addBtn("view", i, gfx.Rect{X: vx, Y: barY, W: viewW, H: 28}, vn, vm == TranslateViewMode(i), false)
				vx += viewW + btnGap
			}
			addBtn("merge", 0, gfx.Rect{X: vx + 2, Y: barY, W: mergeW, H: 28}, i18n.Tr("智能合并"), smartMerge, false)
			ttsX := vx + mergeW + btnGap + 2
			addBtn("tts", 0, gfx.Rect{X: ttsX, Y: barY, W: ttsW, H: 28}, speechButtonLabel(ttsSt), ttsSt != SpeechIdle, false)
			if ttsSt != SpeechIdle {
				addBtn("tts_stop", 0, gfx.Rect{X: ttsX + ttsW + btnGap, Y: barY, W: ttsW, H: 28}, i18n.Tr("停止"), false, false)
			}
			addBtn("handoff", 0, gfx.Rect{X: w - 188, Y: barY, W: 86, H: 28}, i18n.Tr("切入工作台"), false, false)
			addBtn("copy", 0, gfx.Rect{X: w - 96, Y: barY, W: 84, H: 28}, i18n.Tr("复制译文"), false, true)

			bodyTop := barY + 38
			mu.Lock()
			eIdx := editBlkIdx
			mu.Unlock()
			if eIdx >= 0 {
				badgeR := gfx.Rect{X: 12, Y: bodyTop, W: 64, H: 28}
				c.FillRoundedRect(badgeR, 5, pal.Layer)
				c.StrokeRoundedRect(badgeR, 5, pal.Stroke, 1)
				c.DrawText(i18n.Trf("块 #%d", eIdx+1), badgeR, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Accent)
				blockEd.SetBounds(gfx.Rect{X: 82, Y: bodyTop, W: w - 94, H: 28})
				if blockEd.Draw(c, th, now) {
					anim = true
				}
				bodyTop += 34
			}
			body := gfx.Rect{X: 12, Y: bodyTop, W: w - 24, H: max(120, h-bodyTop-12)}
			cmp.Bounds = gfx.Rect{}
			if busy {
				c.FillRoundedRect(body, 8, pal.Layer)
				if drawBusy(c, th, &ring, body, i18n.Tr("正在翻译 (")+langLabel+")...", now) {
					anim = true
				}
			} else if eMsg != "" {
				c.FillRoundedRect(body, 8, pal.Layer)
				c.DrawText(i18n.Tr("翻译提示: ")+eMsg, body, gfx.TextStyle{Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true}, pal.Danger)
			} else {
				if trImg != nil && (cmpTr != trImg || dirty) {
					cmp.SetAfter(imgcodec.FromNRGBA(trImg))
					cmpTr = trImg
				}
				// drawImg shows the image view in r: the original, the translation, or both split by a
				// draggable curtain, zoomable and pannable, with the block being edited outlined.
				drawImg := func(r gfx.Rect, mode save.CompareViewMode) {
					cmp.Bounds, cmp.Mode = r, mode
					cmp.Draw(c, win.Surface(), th)
					c.DrawText(i18n.Tr("滚轮缩放 · 拖动平移 · 双击切换 100%"), gfx.Rect{X: r.X + 12, Y: r.Bottom() - 30, W: max(40, r.W-90), H: 20},
						gfx.TextStyle{Family: th.FontSans, Size: 11, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink3)
					mu.Lock()
					if editBlkIdx >= 0 && editBlkIdx < len(blocks) {
						hr := cmp.ImageRect(blocks[editBlkIdx].Box, c.DPI())
						c.PushClip(r)
						c.StrokeRoundedRect(hr, 3, pal.Accent, 1.5)
						c.PopClip()
					}
					mu.Unlock()
				}
				drawScrollText := func(r gfx.Rect, txt string) {
					c.FillRoundedRect(r, 8, pal.Layer)
					c.StrokeRoundedRect(r, 8, pal.Stroke, 1)
					c.PushClip(gfx.Rect{X: r.X + 8, Y: r.Y + 8, W: r.W - 16, H: r.H - 16})
					c.DrawText(txt, gfx.Rect{X: r.X + 14, Y: r.Y + 12 - scrollY, W: r.W - 28, H: max(r.H*4, 2400)},
						gfx.TextStyle{
							Family: th.FontSans, Size: 13.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true,
							RTL: translate.UseRTL(translate.Lang(trTarget), txt),
						}, pal.Ink)
					c.PopClip()
				}

				halfW := (body.W - 10) * 0.5
				leftR := gfx.Rect{X: body.X, Y: body.Y, W: halfW, H: body.H}
				rightR := gfx.Rect{X: body.X + halfW + 10, Y: body.Y, W: halfW, H: body.H}

				switch vm {
				case ViewTextOnly:
					drawScrollText(body, trTxt)
				case ViewImageOnly:
					if trImg != nil {
						drawImg(body, save.CompareModeAfter)
					}
				case ViewTextAndImage:
					if img != nil {
						drawImg(leftR, save.CompareModeBefore)
					}
					drawScrollText(rightR, trTxt)
				default:
					if img != nil {
						mode := save.CompareModeSplit
						if trImg == nil {
							mode = save.CompareModeBefore
						}
						drawImg(body, mode)
					}
				}
			}

			if isCustomTarget(li) && customLangEd.Draw(c, th, now) {
				anim = true
			}
			if ddLang.Draw(c, th, now) {
				anim = true
			}
			if ddLang.DrawOverlay(c, th, now) {
				anim = true
			}
			return anim
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			// pickBlock opens the block under (x, y) for editing; a click off every block closes it.
			pickBlock := func(x, y float32) {
				fx, fy, ok := cmp.ImagePoint(x, y, float32(win.DPI()))
				if !ok {
					return
				}
				ix, iy := int(fx), int(fy)
				mu.Lock()
				found := -1
				for i, blk := range blocks {
					if image.Pt(ix, iy).In(blk.Box.Inset(-4)) {
						found = i
						break
					}
				}
				editBlkIdx = found
				var curVal string
				trTarget := translatedTarget
				if found >= 0 {
					curVal = blocks[found].Translated
				}
				mu.Unlock()
				if found >= 0 {
					syncingBlkEd = true
					blockEd.SetRTL(translate.UseRTL(translate.Lang(trTarget), curVal))
					blockEd.SetText(curVal)
					syncingBlkEd = false
					blockEd.Focus(win, true, curTh.ReducedMotion)
				}
				win.Invalidate()
			}
			if c, d := ddLang.HandleOverlayEvent(win, ev, curTh, win.HeightDIP()); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			if c, d := ddLang.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			mu.Lock()
			hasBlkEdit := editBlkIdx >= 0
			customActive := isCustomTarget(langIdx)
			mu.Unlock()
			if customActive {
				if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft && !customLangEd.Bounds().Contains(ev.X, ev.Y) {
					customLangEd.Focus(win, false, curTh.ReducedMotion)
				}
				if ev.Kind == host.EventKeyDown && ev.VK == 0x0D && ev.Mods.Ctrl {
					runTranslate()
					return
				}
				if c, d := customLangEd.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			if hasBlkEdit {
				if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
					inEd := blockEd.Bounds().Contains(ev.X, ev.Y)
					blockEd.Focus(win, inEd, curTh.ReducedMotion)
					if inEd {
						_, _ = blockEd.HandleEvent(win, ev, curTh)
						win.Invalidate()
						return
					}
				}
				beforeTxt := blockEd.Text()
				if c, d := blockEd.HandleEvent(win, ev, curTh); c || d {
					if !syncingBlkEd && blockEd.Text() != beforeTxt {
						applyBlockEdit(blockEd.Text())
						d = true
					}
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			if !cmp.Bounds.Empty() {
				if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
					pressed = cmp.Bounds.Contains(ev.X, ev.Y) && !cmp.OnDivider(ev.X, ev.Y)
					pressX, pressY = ev.X, ev.Y
				}
				c, d := cmp.HandleEvent(win, ev, float32(win.DPI()))
				if ev.Kind == host.EventMouseUp && ev.Button == host.ButtonLeft && pressed {
					pressed = false
					if dx, dy := ev.X-pressX, ev.Y-pressY; dx*dx+dy*dy < 16 {
						pickBlock(ev.X, ev.Y) // a click, not a pan
					}
				}
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			switch ev.Kind {
			case host.EventMouseWheel:
				mu.Lock()
				lineEst := float32(strings.Count(translatedText, "\n")+4) * 24
				mu.Unlock()
				old := scrollY
				scrollY = clampScroll(scrollY, wheelStepDIP(ev.WheelDelta), max(0, lineEst-160))
				if scrollY != old {
					win.Invalidate()
				}
			case host.EventMouseMove:
				old := hot
				hot = ""
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						hot = fmt.Sprintf("%s:%d", b.id, b.idx)
						break
					}
				}
				if hot != "" {
					win.SetCursor(host.CursorHand)
				} else {
					win.SetCursor(host.CursorArrow)
				}
				if hot != old {
					win.Invalidate()
				}
			case host.EventMouseDown:
				if ev.Button == host.ButtonLeft {
					for _, b := range hits {
						if b.rect.Contains(ev.X, ev.Y) {
							switch b.id {
							case "view":
								mu.Lock()
								viewMode = TranslateViewMode(b.idx)
								scrollY = 0
								mu.Unlock()
								win.Invalidate()
							case "merge":
								mu.Lock()
								smartMerge = !smartMerge
								rebuildBlocks(smartMerge)
								mu.Unlock()
								runTranslate()
							case "tts":
								mu.Lock()
								t := translatedText
								mu.Unlock()
								toggleSpeech(speaker, t)
							case "tts_stop":
								speaker.Stop()
							case "copy":
								mu.Lock()
								t := translatedText
								ti := translatedImg
								vm := viewMode
								mu.Unlock()
								onCopied := func(err error) {
									if err == nil && cb.OnToast != nil {
										cb.OnToast(i18n.Tr("已复制译文"))
									}
								}
								if vm == ViewImageOnly && ti != nil {
									winclip.SetImageAsync(ti, true, onCopied)
								} else {
									winclip.SetTextAsync(t, winclip.WriteOptions{}, onCopied)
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
				}
			case host.EventKeyDown:
				if ev.VK == 0x1B {
					win.FadeClose(curTh.ReducedMotion, nil)
				}
			}
		},
		OnDestroy: func() {
			speaker.Stop()
			mu.Lock()
			transGen++
			editGen++
			if transCancel != nil {
				transCancel()
				transCancel = nil
			}
			if editTimer != nil {
				editTimer.Stop()
				editTimer = nil
			}
			mu.Unlock()
			blockEd.Close()
			customLangEd.Close()
			saveWindowSize("translate", win)
			cmp.Close()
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

func OpenTableWindow(img *image.NRGBA, client *ai.Client, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		mu        sync.Mutex
		win       *host.Window
		topMost   = false
		tb        = newRecogTitleBar(i18n.Tr("SnipGlyph 表格识别与编辑"), icons.Table, &win, &topMost)
		model     = NewTableModel(ai.TableResult{})
		loading   = true
		ring      widget.ProgressRing
		status    = i18n.Tr("正在识别表格结构...")
		selR      = 0
		selC      = 0
		scrollRow = 0
		scrollCol = 0
		sortAsc   = true
		hits      []hitBtn
		hot       string
		cellEd    = text.New(text.Config{Placeholder: i18n.Tr("点击单元格并在此直接修改内容...")})
		syncingEd = false
	)

	syncCellEditor := func() {
		syncingEd = true
		mu.Lock()
		val := ""
		if selR >= 0 && selR < model.NumRows() && selC >= 0 && selC < model.NumCols() {
			val = model.Cells[selR][selC]
		}
		mu.Unlock()
		cellEd.SetText(val)
		syncingEd = false
	}

	wDIP, hDIP := rememberedSize("table", 940, 600)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("SnipGlyph 表格识别与编辑"),
		WidthDIP:     wDIP,
		HeightDIP:    hDIP,
		MinWidthDIP:  780,
		MinHeightDIP: 400,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			tb.Layout(w, win.Maximized())
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, th, now)

			mu.Lock()
			busy := loading
			st := status
			tm := model
			sr, sc := selR, selC
			sRow, sCol := scrollRow, scrollCol
			mu.Unlock()

			barY := tb.Height + 6
			hits = hits[:0]
			addBtn := func(id string, idx int, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, idx: idx, rect: r})
				widget.DrawPillButton(c, th, r, lbl, icons.None, hot == fmt.Sprintf("%s:%d", id, idx), active, primary, false, false)
			}

			x := float32(12)
			addBtn("add_row", 0, gfx.Rect{X: x, Y: barY, W: 64, H: 28}, i18n.Tr("+ 插行"), false, false)
			x += 70
			addBtn("del_row", 0, gfx.Rect{X: x, Y: barY, W: 64, H: 28}, i18n.Tr("- 删行"), false, false)
			x += 70
			addBtn("add_col", 0, gfx.Rect{X: x, Y: barY, W: 64, H: 28}, i18n.Tr("+ 插列"), false, false)
			x += 70
			addBtn("del_col", 0, gfx.Rect{X: x, Y: barY, W: 64, H: 28}, i18n.Tr("- 删列"), false, false)
			x += 70
			addBtn("sort", 0, gfx.Rect{X: x, Y: barY, W: 64, H: 28}, i18n.Tr("列排序"), false, false)
			x += 70
			addBtn("freeze", 0, gfx.Rect{X: x, Y: barY, W: 76, H: 28}, i18n.Tr("冻结首行"), tm.FreezeHeader, false)
			addBtn("exp_csv", 0, gfx.Rect{X: w - 266, Y: barY, W: 78, H: 28}, i18n.Tr("导出 CSV"), false, false)
			addBtn("open_xl", 0, gfx.Rect{X: w - 182, Y: barY, W: 82, H: 28}, i18n.Tr("Excel 打开"), false, false)
			addBtn("exp_xlsx", 0, gfx.Rect{X: w - 94, Y: barY, W: 82, H: 28}, i18n.Tr("导出 XLSX"), false, true)

			// Formula/Cell editor bar (fx: [A1] [editor])
			fxY := barY + 36
			addrR := gfx.Rect{X: 12, Y: fxY, W: 58, H: 30}
			c.FillRoundedRect(addrR, 5, pal.Layer)
			c.StrokeRoundedRect(addrR, 5, pal.Stroke, 1)
			c.DrawText(fmt.Sprintf("%s%d", ColName(sc), sr+1), addrR,
				gfx.TextStyle{Family: th.FontMono, Size: 12, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Accent)
			cellEd.SetBounds(gfx.Rect{X: 76, Y: fxY, W: w - 88, H: 30})
			if cellEd.Draw(c, th, now) {
				anim = true
			}

			gridY := fxY + 38
			gridR := gfx.Rect{X: 12, Y: gridY, W: w - 24, H: max(120, h-gridY-32)}
			c.FillRoundedRect(gridR, 8, pal.Layer)
			c.StrokeRoundedRect(gridR, 8, pal.Stroke, 1)

			if busy {
				if drawBusy(c, th, &ring, gridR, st, now) {
					anim = true
				}
			} else {
				rows, cols := tm.NumRows(), tm.NumCols()
				rowHdrW := float32(40)
				colW := max(84, (gridR.W-rowHdrW-8)/float32(max(1, cols)))
				rowH := float32(28)

				c.PushClip(gfx.Rect{X: gridR.X + 2, Y: gridR.Y + 2, W: gridR.W - 4, H: gridR.H - 4})
				for col := sCol; col < cols; col++ {
					hr := gfx.Rect{X: gridR.X + rowHdrW + float32(col-sCol)*colW, Y: gridR.Y + 4, W: colW, H: 22}
					if hr.X >= gridR.Right()-4 {
						break
					}
					c.FillRect(hr, pal.Control)
					c.StrokeRect(hr, pal.Stroke, 0.8)
					c.DrawText(ColName(col), hr, gfx.TextStyle{Family: th.FontMono, Size: 11, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
				}
				for r := sRow; r < rows; r++ {
					y := gridR.Y + 26 + float32(r-sRow)*rowH
					if y >= gridR.Bottom()-4 {
						break
					}
					nh := gfx.Rect{X: gridR.X + 4, Y: y, W: rowHdrW - 4, H: rowH}
					c.FillRect(nh, pal.Control)
					c.DrawText(fmt.Sprintf("%d", r+1), nh, gfx.TextStyle{Family: th.FontMono, Size: 10.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink2)
					for col := sCol; col < cols; col++ {
						cr := gfx.Rect{X: gridR.X + rowHdrW + float32(col-sCol)*colW, Y: y, W: colW, H: rowH}
						if cr.X >= gridR.Right()-4 {
							break
						}
						hits = append(hits, hitBtn{id: "cell", idx: r*1000 + col, rect: cr})
						if r == sr && col == sc {
							c.FillRect(cr, pal.SelectedBg)
							c.StrokeRect(cr.Inset(0.5, 0.5), pal.Accent, 1.5)
						} else {
							if r == 0 && tm.FreezeHeader {
								c.FillRect(cr, pal.Control)
							}
							c.StrokeRect(cr, pal.Stroke, 0.8)
						}
						c.DrawText(tm.Cells[r][col], gfx.Rect{X: cr.X + 5, Y: cr.Y, W: cr.W - 10, H: cr.H},
							gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
					}
				}
				c.PopClip()
			}

			c.DrawText(st, gfx.Rect{X: 16, Y: h - 26, W: w - 32, H: 20},
				gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
			return anim
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
				inEd := cellEd.Bounds().Contains(ev.X, ev.Y)
				cellEd.Focus(win, inEd, curTh.ReducedMotion)
				if inEd {
					_, _ = cellEd.HandleEvent(win, ev, curTh)
					win.Invalidate()
					return
				}
			}
			beforeTxt := cellEd.Text()
			if c, d := cellEd.HandleEvent(win, ev, curTh); c || d {
				if !syncingEd && cellEd.Text() != beforeTxt {
					mu.Lock()
					model.SetCell(selR, selC, cellEd.Text())
					mu.Unlock()
					d = true
				}
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}

			switch ev.Kind {
			case host.EventMouseWheel:
				mu.Lock()
				rows, cols := model.NumRows(), model.NumCols()
				if ev.Mods.Shift || ev.Horizontal {
					if ev.WheelDelta > 0 {
						scrollCol = max(0, scrollCol-1)
					} else if ev.WheelDelta < 0 {
						scrollCol = min(max(0, cols-1), scrollCol+1)
					}
				} else {
					if ev.WheelDelta > 0 {
						scrollRow = max(0, scrollRow-2)
					} else if ev.WheelDelta < 0 {
						scrollRow = min(max(0, rows-1), scrollRow+2)
					}
				}
				mu.Unlock()
				win.Invalidate()
			case host.EventMouseMove:
				old := hot
				hot = ""
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						hot = fmt.Sprintf("%s:%d", b.id, b.idx)
						break
					}
				}
				if cellEd.Bounds().Contains(ev.X, ev.Y) {
					win.SetCursor(host.CursorIBeam)
				} else if hot != "" {
					win.SetCursor(host.CursorHand)
				} else {
					win.SetCursor(host.CursorArrow)
				}
				if hot != old {
					win.Invalidate()
				}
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
							mu.Unlock()
							syncCellEditor()
							cellEd.Focus(win, true, curTh.ReducedMotion)
							win.Invalidate()
							return
						case "add_row":
							model.InsertRow(selR + 1)
						case "del_row":
							model.DeleteRow(selR)
							if selR >= model.NumRows() {
								selR = max(0, model.NumRows()-1)
							}
						case "add_col":
							model.InsertCol(selC + 1)
						case "del_col":
							model.DeleteCol(selC)
							if selC >= model.NumCols() {
								selC = max(0, model.NumCols()-1)
							}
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
									shellexec.Start(name, "", "")
								}
							}
							return
						case "exp_csv":
							data, conflict := model.ExportCSV()
							if conflict {
								status = i18n.Tr("提示: 存在合并单元格，CSV 格式不包含合并样式")
							}
							mu.Unlock()
							if p, ok, _ := save.ShowClassicSaveDialog("", "table.csv"); ok {
								_ = os.WriteFile(p, data, 0o644)
							}
							win.Invalidate()
							return
						}
						mu.Unlock()
						syncCellEditor()
						win.Invalidate()
						return
					}
				}
			case host.EventKeyDown:
				if ev.VK == 0x1B {
					win.FadeClose(curTh.ReducedMotion, nil)
				} else if ev.Mods.Ctrl && ev.VK == 0xBD {
					mu.Lock()
					model.DeleteRow(selR)
					if selR >= model.NumRows() {
						selR = max(0, model.NumRows()-1)
					}
					mu.Unlock()
					syncCellEditor()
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

	go func() {
		if client == nil {
			mu.Lock()
			loading = false
			status = i18n.Tr("请先在设置 → AI 服务中配置多模态模型")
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
			status = i18n.Tr("识别失败: ") + err.Error()
		} else {
			model = NewTableModel(res)
			status = i18n.Trf("已识别 %d 行 × %d 列 (点击单元格即可编辑，滚轮滚动，Ctrl+- 删行)", model.NumRows(), model.NumCols())
		}
		mu.Unlock()
		host.Post(func() {
			if win != nil && !win.Closed() {
				syncCellEditor()
				win.Invalidate()
			}
		})
	}()
	return win, nil
}

// ---------- 5. Formula Recognition Window (`Shift+F`) ----------

func OpenFormulaWindow(img *image.NRGBA, client *ai.Client, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		mu          sync.Mutex
		win         *host.Window
		topMost     = false
		tb          = newRecogTitleBar(i18n.Tr("SnipGlyph 公式识别与编辑"), icons.Formula, &win, &topMost)
		formulas    []ai.FormulaItem
		activeIdx   = 0
		delim       = DelimDollar
		displayMode = true
		loading     = true
		ring        widget.ProgressRing
		status      = i18n.Tr("正在识别数学公式...")
		parseHint   string
		previewBmp  *com.ID2D1Bitmap1
		lastDark    = th.Dark
		dirty       bool
		syncingEd   bool
		scrollY     float32
		maxScroll   float32
		hits        []hitBtn
		hot         string
	)

	latexEd := text.New(text.Config{
		Placeholder: i18n.Tr("在此编辑或输入 LaTeX 公式代码，上方实时预览渲染…"),
		Multiline:   true,
		Monospace:   true,
		FontSize:    13,
		OnChange: func(val string) {
			if syncingEd {
				return
			}
			mu.Lock()
			if len(formulas) == 0 {
				formulas = []ai.FormulaItem{{LaTeX: val, Display: displayMode}}
				activeIdx = 0
			} else if activeIdx >= 0 && activeIdx < len(formulas) {
				formulas[activeIdx].LaTeX = val
			}
			dirty = true
			mu.Unlock()
			if win != nil && !win.Closed() {
				win.Invalidate()
			}
		},
	})

	syncEditorToActive := func() {
		mu.Lock()
		var cur string
		if activeIdx >= 0 && activeIdx < len(formulas) {
			cur = formulas[activeIdx].LaTeX
		}
		mu.Unlock()
		syncingEd = true
		latexEd.SetText(cur)
		syncingEd = false
	}

	setStatusAsync := func(msg string) {
		host.Post(func() {
			mu.Lock()
			status = msg
			mu.Unlock()
			if win != nil && !win.Closed() {
				win.Invalidate()
			}
		})
	}

	wDIP, hDIP := rememberedSize("formula", 940, 560)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("SnipGlyph 公式识别与编辑"),
		WidthDIP:     wDIP,
		HeightDIP:    hDIP,
		MinWidthDIP:  780,
		MinHeightDIP: 400,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			tb.Layout(w, win.Maximized())
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, th, now)

			mu.Lock()
			if th.Dark != lastDark {
				lastDark = th.Dark
				dirty = true
			}
			busy := loading
			st := status
			pHint := parseHint
			list := append([]ai.FormulaItem(nil), formulas...)
			idx := activeIdx
			dl := delim
			disp := displayMode
			needRender := dirty
			dirty = false
			mu.Unlock()

			var curLatex string
			if idx >= 0 && idx < len(list) {
				curLatex = strings.TrimSpace(list[idx].LaTeX)
			} else {
				curLatex = strings.TrimSpace(latexEd.Text())
			}

			barY := tb.Height + 6
			hits = hits[:0]
			addBtn := func(id string, i int, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, idx: i, rect: r})
				widget.DrawPillButton(c, th, r, lbl, icons.None, hot == fmt.Sprintf("%s:%d", id, i), active, primary, false, false)
			}

			pillW := func(lbl string, minW float32) float32 {
				tw, _ := c.Device().MeasureText(lbl, gfx.TextStyle{
					Family: th.FontSans, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM,
				}, 2048, 28)
				return max(minW, float32(math.Ceil(float64(tw)))+18)
			}
			bx := float32(12)
			place := func(id string, minW float32, lbl string, active, primary bool) {
				bw := pillW(lbl, minW)
				addBtn(id, 0, gfx.Rect{X: bx, Y: barY, W: bw, H: 28}, lbl, active, primary)
				bx += bw + 5
			}
			modeLbl := i18n.Tr("行间")
			if !disp {
				modeLbl = i18n.Tr("行内")
			}
			place("mode", 48, modeLbl, disp, false)
			place("delim", 104, i18n.Tr("定界: ")+DelimiterLabels[dl%7], true, false)
			place("cp_latex", 62, "LaTeX", false, true)
			place("cp_img", 50, i18n.Tr("图像"), false, false)
			place("cp_mml", 62, "MathML", false, false)
			place("cp_omml", 78, "Word OMML", false, false)
			place("cp_typst", 54, "Typst", false, false)
			place("cp_am", 74, "AsciiMath", false, false)
			place("cp_plain", 56, i18n.Tr("纯文本"), false, false)

			rx := w - 12
			placeRight := func(id string, minW float32, lbl string) {
				bw := pillW(lbl, minW)
				if rx-bw < bx+4 {
					return
				}
				rx -= bw
				addBtn(id, 0, gfx.Rect{X: rx, Y: barY, W: bw, H: 28}, lbl, false, false)
				rx -= 5
			}
			placeRight("exp_svg", 64, i18n.Tr("存 SVG"))
			placeRight("exp_docx", 70, i18n.Tr("存 DOCX"))
			if cb.OnPinFormula != nil {
				placeRight("pin_fml", 52, i18n.Tr("贴图"))
			}
			if cb.OnHandoffToWorkspace != nil {
				placeRight("to_ws", 68, i18n.Tr("转工作台"))
			}

			paneY := barY + 36
			paneH := max(150, h-paneY-28)
			listR := gfx.Rect{X: 12, Y: paneY, W: 164, H: paneH}
			prevR := gfx.Rect{X: 186, Y: paneY, W: w - 198, H: (paneH - 10) * 0.48}
			srcR := gfx.Rect{X: 186, Y: prevR.Bottom() + 10, W: w - 198, H: paneH - prevR.H - 10}

			c.FillRoundedRect(listR, 8, pal.Layer)
			c.StrokeRoundedRect(listR, 8, pal.Stroke, 1)
			addBtn("add_fml", 0, gfx.Rect{X: listR.X + 8, Y: listR.Y + 8, W: listR.W - 16, H: 26}, i18n.Tr("+ 新建公式"), false, false)

			listClip := gfx.Rect{X: listR.X + 2, Y: listR.Y + 40, W: listR.W - 4, H: max(24, listR.H-46)}
			maxScroll = max(0, float32(len(list))*32-listClip.H)
			scrollY = clampScroll(scrollY, 0, maxScroll)
			c.PushClip(listClip)
			for i := range list {
				ry := listClip.Y + float32(i)*32 - scrollY
				if ry+28 < listClip.Y || ry > listClip.Bottom() {
					continue
				}
				rr := gfx.Rect{X: listR.X + 8, Y: ry, W: listR.W - 16, H: 28}
				addBtn("sel", i, rr, i18n.Trf("公式 #%d", i+1), i == idx, false)
			}
			c.PopClip()

			c.FillRoundedRect(prevR, 8, pal.Layer)
			c.StrokeRoundedRect(prevR, 8, pal.Stroke, 1)
			if busy {
				if drawBusy(c, th, &ring, prevR, st, now) {
					anim = true
				}
			} else if curLatex == "" {
				com.Release(&previewBmp)
				c.DrawText(i18n.Tr("在下方输入框编辑或粘贴 LaTeX 公式，实时渲染预览"), prevR.Inset(16, 16),
					gfx.TextStyle{Family: th.FontSans, Size: 12.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink3)
			} else if native.Available() {
				if needRender || previewBmp == nil {
					col := uint32(0x111827FF)
					if th.Dark {
						col = 0xF8FAFCFF
					}
					dpiSc := max(float32(1.0), float32(win.DPI())/96.0)
					if bgra, rErr := native.MathToBGRA(curLatex, disp, 36, 1.5*dpiSc, col); rErr == nil && bgra.Width > 0 && bgra.Height > 0 {
						com.Release(&previewBmp)
						if bmp, bErr := win.Surface().NewBitmapFromPremulBGRA(bgra.Width, bgra.Height, bgra.Pix); bErr == nil {
							previewBmp = bmp
						}
						mu.Lock()
						parseHint = ""
						pHint = ""
						mu.Unlock()
					} else if rErr != nil {
						mu.Lock()
						parseHint = i18n.Tr("语法未闭合，暂保留上次有效预览")
						pHint = parseHint
						mu.Unlock()
					}
				}
				if previewBmp != nil {
					dpiSc := max(float32(1.0), float32(win.DPI())/96.0)
					sz := previewBmp.GetPixelSize()
					iw, ih := float32(sz.Width)/dpiSc, float32(sz.Height)/dpiSc
					sc := float32(math.Min(float64(prevR.W-24)/float64(max(1, iw)), float64(prevR.H-24)/float64(max(1, ih))))
					if sc > 1 {
						sc = 1
					}
					dw, dh := iw*sc, ih*sc
					c.DrawBitmap(previewBmp, gfx.Rect{X: prevR.X + (prevR.W-dw)*0.5, Y: prevR.Y + (prevR.H-dh)*0.5, W: dw, H: dh}, 1.0, false)
				}
			}

			// Editable LaTeX code card
			c.FillRoundedRect(srcR, 8, pal.Layer)
			c.StrokeRoundedRect(srcR, 8, pal.Stroke, 1)
			hdrTxt := i18n.Trf("LaTeX 源码编辑  (复制包裹预览: %s)", DelimiterLabels[dl%7])
			c.DrawText(hdrTxt, gfx.Rect{X: srcR.X + 12, Y: srcR.Y + 4, W: srcR.W - 24, H: 20},
				gfx.TextStyle{Family: th.FontSans, Size: 11, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink3)
			latexEd.SetBounds(gfx.Rect{X: srcR.X + 8, Y: srcR.Y + 26, W: max(80, srcR.W-16), H: max(48, srcR.H-34)})
			if latexEd.Draw(c, th, now) {
				anim = true
			}

			footMsg := st
			if pHint != "" {
				footMsg = st + "  ·  " + pHint
			}
			c.DrawText(footMsg, gfx.Rect{X: 16, Y: h - 24, W: w - 32, H: 20},
				gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink2)
			return anim
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft && !latexEd.Bounds().Contains(ev.X, ev.Y) {
				latexEd.Focus(win, false, curTh.ReducedMotion)
			}
			if c, d := latexEd.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}

			switch ev.Kind {
			case host.EventMouseWheel:
				if maxScroll > 0 && ev.X < 180 {
					old := scrollY
					scrollY = clampScroll(scrollY, wheelStepDIP(ev.WheelDelta), maxScroll)
					if scrollY != old {
						win.Invalidate()
					}
				}
			case host.EventMouseMove:
				old := hot
				hot = ""
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						hot = fmt.Sprintf("%s:%d", b.id, b.idx)
						break
					}
				}
				if hot != "" {
					win.SetCursor(host.CursorHand)
				} else if !latexEd.Bounds().Contains(ev.X, ev.Y) {
					win.SetCursor(host.CursorArrow)
				}
				if hot != old {
					win.Invalidate()
				}
			case host.EventMouseDown:
				if ev.Button == host.ButtonLeft {
					for _, b := range hits {
						if !b.rect.Contains(ev.X, ev.Y) {
							continue
						}
						mu.Lock()
						cur := strings.TrimSpace(latexEd.Text())
						if cur == "" && activeIdx >= 0 && activeIdx < len(formulas) {
							cur = strings.TrimSpace(formulas[activeIdx].LaTeX)
						}
						dl := delim
						disp := displayMode
						switch b.id {
						case "add_fml":
							formulas = append(formulas, ai.FormulaItem{LaTeX: "", Display: disp})
							activeIdx = len(formulas) - 1
							dirty = true
							status = i18n.Trf("新建公式 #%d", activeIdx+1)
							mu.Unlock()
							syncEditorToActive()
							latexEd.Focus(win, true, curTh.ReducedMotion)
							win.Invalidate()
							return
						case "sel":
							activeIdx = b.idx
							dirty = true
							parseHint = ""
							mu.Unlock()
							syncEditorToActive()
							win.Invalidate()
							return
						case "mode":
							displayMode = !displayMode
							dirty = true
						case "delim":
							delim = (delim + 1) % 7
						case "cp_latex":
							wrapped := WrapFormula(cur, dl)
							winclip.SetTextAsync(wrapped, winclip.WriteOptions{}, func(err error) {
								if err == nil {
									setStatusAsync(i18n.Tr("已复制 LaTeX"))
								}
							})
						case "cp_plain":
							plain := LaTeXToPlainText(cur)
							winclip.SetTextAsync(plain, winclip.WriteOptions{}, func(err error) {
								if err == nil {
									setStatusAsync(i18n.Tr("已复制纯文本公式"))
								}
							})
						case "cp_img":
							go func() {
								if bgra, err := native.MathToBGRA(cur, disp, 48, 2.0, 0x111111FF); err == nil && bgra.Width > 0 && bgra.Height > 0 {
									pad := 16
									out := image.NewNRGBA(image.Rect(0, 0, bgra.Width+pad*2, bgra.Height+pad*2))
									for i := range out.Pix {
										out.Pix[i] = 255
									}
									blitBGRAOver(out, bgra.Pix, bgra.Width, bgra.Height, pad, pad)
									winclip.SetImageAsync(out, true, func(err error) {
										if err == nil {
											setStatusAsync(i18n.Tr("已复制高清白底公式图片"))
										}
									})
								}
							}()
						case "cp_mml":
							go func() {
								if s, err := native.ConvertMath(cur, native.MathML, disp); err == nil {
									winclip.SetTextAsync(s, winclip.WriteOptions{}, func(err error) {
										if err == nil {
											setStatusAsync(i18n.Tr("已复制 MathML"))
										}
									})
								}
							}()
						case "cp_am":
							go func() {
								if s, err := native.ConvertMath(cur, native.AsciiMath, disp); err == nil {
									winclip.SetTextAsync(s, winclip.WriteOptions{}, func(err error) {
										if err == nil {
											setStatusAsync(i18n.Tr("已复制 AsciiMath"))
										}
									})
								}
							}()
						case "cp_typst":
							go func() {
								if s, err := native.ConvertMath(cur, native.MathTypst, disp); err == nil {
									winclip.SetTextAsync(s, winclip.WriteOptions{}, func(err error) {
										if err == nil {
											setStatusAsync(i18n.Tr("已复制 Typst"))
										}
									})
								}
							}()
						case "cp_omml":
							go func() {
								if s, err := native.ConvertMath(cur, native.MathOMML, disp); err == nil {
									winclip.SetTextAsync(s, winclip.WriteOptions{}, func(err error) {
										if err == nil {
											setStatusAsync(i18n.Tr("已复制 Word OMML"))
										}
									})
								}
							}()
						case "pin_fml":
							mu.Unlock()
							if cur != "" && cb.OnPinFormula != nil {
								cb.OnPinFormula(cur)
								setStatusAsync(i18n.Tr("已将公式贴到屏幕"))
							}
							return
						case "to_ws":
							mu.Unlock()
							if cb.OnHandoffToWorkspace != nil {
								cb.OnHandoffToWorkspace("formula", cur, img)
							}
							return
						case "exp_docx":
							mu.Unlock()
							if omml, err := native.ConvertMath(cur, native.MathOMML, disp); err == nil {
								if docx, err := pin.BuildDOCXWithOMML(omml); err == nil {
									if p, ok, _ := save.ShowClassicSaveDialog("", "formula.docx"); ok {
										_ = os.WriteFile(p, docx, 0o644)
										setStatusAsync(i18n.Tr("已导出 Word (.docx)"))
									}
								}
							}
							return
						case "exp_svg":
							mu.Unlock()
							if svg, err := native.MathToSVG(cur, disp, 36, 0x111111FF); err == nil {
								if p, ok, _ := save.ShowClassicSaveDialog("", "formula.svg"); ok {
									_ = os.WriteFile(p, []byte(svg), 0o644)
									setStatusAsync(i18n.Tr("已导出矢量 SVG"))
								}
							}
							return
						}
						mu.Unlock()
						win.Invalidate()
						return
					}
				}
			case host.EventKeyDown:
				if ev.VK == 0x1B && !latexEd.Focused() {
					win.FadeClose(curTh.ReducedMotion, nil)
				}
			}
		},
		OnDestroy: func() {
			latexEd.Close()
			saveWindowSize("formula", win)
			com.Release(&previewBmp)
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)

	go func() {
		if img == nil {
			mu.Lock()
			loading = false
			formulas = []ai.FormulaItem{{LaTeX: "", Display: true}}
			status = i18n.Tr("可直接输入或粘贴 LaTeX 公式实时编辑")
			mu.Unlock()
			host.Post(func() {
				if win != nil && !win.Closed() {
					latexEd.Focus(win, true, theme.Current().ReducedMotion)
					win.Invalidate()
				}
			})
			return
		}
		if client == nil {
			mu.Lock()
			loading = false
			formulas = []ai.FormulaItem{{LaTeX: "", Display: true}}
			status = i18n.Tr("未配置多模态 AI 服务，可直接在下方手动输入编辑 LaTeX 公式")
			mu.Unlock()
			host.Post(func() {
				if win != nil && !win.Closed() {
					latexEd.Focus(win, true, theme.Current().ReducedMotion)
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
			formulas = []ai.FormulaItem{{LaTeX: "", Display: true}}
			status = i18n.Tr("识别失败 (") + err.Error() + i18n.Tr(")，可在下方手动输入编辑 LaTeX")
		} else {
			if len(list) == 0 {
				list = []ai.FormulaItem{{LaTeX: "", Display: true}}
			}
			formulas = list
			activeIdx = 0
			dirty = true
			status = i18n.Trf("识别到 %d 个公式 · 可直接在下方修改 LaTeX 实时重绘", len(list))
		}
		mu.Unlock()
		host.Post(func() {
			if win != nil && !win.Closed() {
				syncEditorToActive()
				latexEd.Focus(win, true, theme.Current().ReducedMotion)
				win.Invalidate()
			}
		})
	}()
	return win, nil
}

// ---------- 6. Document Recognition Window (`Shift+E`) ----------

func OpenDocumentWindow(img *image.NRGBA, client *ai.Client, cb CommonCallbacks) (*host.Window, error) {
	th := theme.Current()
	var (
		mu          sync.Mutex
		win         *host.Window
		topMost     = false
		tb          = newRecogTitleBar(i18n.Tr("SnipGlyph 文档识别"), icons.Document, &win, &topMost)
		markdown    string
		stripSpaces = false
		showPreview = true
		loading     = true
		ring        widget.ProgressRing
		status      = i18n.Tr("正在识别文档结构与公式...")
		blitzBmp    *com.ID2D1Bitmap1
		lastBodyW   int
		dirty       bool
		scrollY     float32
		maxScroll   float32
		hits        []hitBtn
		hot         string
	)
	wDIP, hDIP := rememberedSize("document", 960, 640)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("SnipGlyph 文档识别"),
		WidthDIP:     wDIP,
		HeightDIP:    hDIP,
		MinWidthDIP:  780,
		MinHeightDIP: 400,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			tb.Layout(w, win.Maximized())
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, th, now)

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

			barY := tb.Height + 6
			hits = hits[:0]
			addBtn := func(id string, r gfx.Rect, lbl string, active, primary bool) {
				hits = append(hits, hitBtn{id: id, rect: r})
				widget.DrawPillButton(c, th, r, lbl, icons.None, hot == id, active, primary, false, false)
			}

			addBtn("mode_prev", gfx.Rect{X: 12, Y: barY, W: 76, H: 28}, i18n.Tr("渲染预览"), prevMode, false)
			addBtn("mode_md", gfx.Rect{X: 94, Y: barY, W: 84, H: 28}, "Markdown", !prevMode, false)
			addBtn("strip_sp", gfx.Rect{X: 184, Y: barY, W: 96, H: 28}, i18n.Tr("去公式空格"), stripSpaces, false)
			addBtn("copy_md", gfx.Rect{X: 286, Y: barY, W: 64, H: 28}, i18n.Tr("复制"), false, false)

			addBtn("exp_md", gfx.Rect{X: w - 332, Y: barY, W: 74, H: 28}, i18n.Tr("存 MD"), false, false)
			addBtn("exp_tex", gfx.Rect{X: w - 252, Y: barY, W: 74, H: 28}, i18n.Tr("存 LaTeX"), false, false)
			addBtn("exp_pdf", gfx.Rect{X: w - 172, Y: barY, W: 74, H: 28}, i18n.Tr("存 PDF"), false, false)
			addBtn("exp_docx", gfx.Rect{X: w - 92, Y: barY, W: 80, H: 28}, i18n.Tr("存 Word"), false, true)

			body := gfx.Rect{X: 12, Y: barY + 38, W: w - 24, H: max(140, h-(barY+38)-28)}
			c.FillRoundedRect(body, 8, pal.Layer)
			c.StrokeRoundedRect(body, 8, pal.Stroke, 1)

			if busy {
				if drawBusy(c, th, &ring, body, st, now) {
					anim = true
				}
			} else if prevMode && native.Available() && md != "" {
				dpiSc := max(float32(1.0), float32(win.DPI())/96.0)
				bwPx := max(320, int((body.W-24)*dpiSc))
				if needRender || blitzBmp == nil || absInt(bwPx-lastBodyW) > 16 {
					lastBodyW = bwPx
					ubw := uint32(bwPx)
					if sess, err := native.NewHTMLSession(md, true, ubw, dpiSc, th.Dark); err == nil {
						_, mh, _ := sess.Measure(ubw, dpiSc)
						rh := uint32(min(6144, max(int((body.H-24)*dpiSc), mh+int(24*dpiSc))))
						if bgra, err := sess.RenderBGRA(ubw, rh, 0); err == nil {
							com.Release(&blitzBmp)
							if bmp, err := win.Surface().NewBitmapFromPremulBGRA(bgra.Width, bgra.Height, bgra.Pix); err == nil {
								blitzBmp = bmp
							}
						}
						_ = sess.Close()
					}
				}
				if blitzBmp != nil {
					sz := blitzBmp.GetPixelSize()
					dipW, dipH := float32(sz.Width)/dpiSc, float32(sz.Height)/dpiSc
					maxScroll = max(0, dipH-(body.H-24))
					scrollY = clampScroll(scrollY, 0, maxScroll)
					c.PushClip(gfx.Rect{X: body.X + 8, Y: body.Y + 8, W: body.W - 16, H: body.H - 16})
					c.DrawBitmap(blitzBmp, gfx.Rect{X: body.X + 12, Y: body.Y + 12 - scrollY, W: dipW, H: dipH}, 1.0, false)
					c.PopClip()
				}
			} else {
				lineEst := float32(strings.Count(md, "\n")+6) * 20
				maxScroll = max(0, lineEst-(body.H-24))
				scrollY = clampScroll(scrollY, 0, maxScroll)
				c.PushClip(gfx.Rect{X: body.X + 8, Y: body.Y + 8, W: body.W - 16, H: body.H - 16})
				c.DrawText(md, gfx.Rect{X: body.X + 12, Y: body.Y + 10 - scrollY, W: body.W - 24, H: max(body.H*6, 3600)},
					gfx.TextStyle{Family: th.FontMono, Size: 12, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true}, pal.Ink)
				c.PopClip()
			}

			c.DrawText(st, gfx.Rect{X: 16, Y: h - 22, W: w - 32, H: 18},
				gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
			return anim
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			switch ev.Kind {
			case host.EventMouseWheel:
				if maxScroll > 0 {
					old := scrollY
					scrollY = clampScroll(scrollY, wheelStepDIP(ev.WheelDelta), maxScroll)
					if scrollY != old {
						win.Invalidate()
					}
				}
			case host.EventMouseMove:
				old := hot
				hot = ""
				for _, b := range hits {
					if b.rect.Contains(ev.X, ev.Y) {
						hot = b.id
						break
					}
				}
				if hot != "" {
					win.SetCursor(host.CursorHand)
				} else {
					win.SetCursor(host.CursorArrow)
				}
				if hot != old {
					win.Invalidate()
				}
			case host.EventMouseDown:
				if ev.Button == host.ButtonLeft {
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
								scrollY = 0
							case "mode_md":
								showPreview = false
								scrollY = 0
							case "strip_sp":
								stripSpaces = !stripSpaces
								dirty = true
							case "copy_md":
								winclip.SetTextAsync(md, winclip.WriteOptions{}, nil)
								status = i18n.Tr("已复制 Markdown")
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
				}
			case host.EventKeyDown:
				if ev.VK == 0x1B {
					win.FadeClose(curTh.ReducedMotion, nil)
				}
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
			status = i18n.Tr("请先在设置 → AI 服务中配置多模态模型")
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
			status = i18n.Tr("识别失败: ") + err.Error()
		} else {
			markdown = res.Markdown
			dirty = true
			status = i18n.Tr("文档识别完成 (支持滚轮浏览并导出 Word / PDF / LaTeX / Markdown)")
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
