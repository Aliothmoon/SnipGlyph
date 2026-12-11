//go:build windows

package ui

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/pin"
	"SnipGlyph/internal/recog"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

type formulaHit struct {
	id   string
	idx  int
	rect gfx.Rect
}

type formulaSnippet struct {
	label string
	tex   string
}

var quickFormulaSnippets = []formulaSnippet{
	{"分式", `\frac{a}{b}`},
	{"根式", `\sqrt{x}`},
	{"上下标", `x_{i}^{2}`},
	{"求和", `\sum_{i=1}^{n}`},
	{"积分", `\int_{a}^{b} f(x)\,dx`},
	{"极限", `\lim_{x \to \infty}`},
	{"偏导", `\frac{\partial f}{\partial x}`},
	{"矩阵", "\\begin{bmatrix} a & b \\\\ c & d \\end{bmatrix}"},
	{"方程组", "\\begin{cases} x + y = 1 \\\\ x - y = 0 \\end{cases}"},
	{"希腊字母", `\alpha + \beta = \gamma`},
}

const sampleShowcaseLaTeX = `\int_{-\infty}^{+\infty} e^{-x^{2}}\,dx = \sqrt{\pi}`

// formulaPage implements SnipGlyph's dedicated Sidebar Formula Workbench (#27):
// screenshot/clipboard/file VLM formula recognition, live high-DPI RaTeX vector preview,
// quick mathematical structure templates, multi-formula tabs, editable LaTeX code editor,
// Pin-to-Screen, and 1-click LaTeX / Image / MathML / Word OMML / Typst / AsciiMath / SVG / DOCX export.
type formulaPage struct {
	ws *Workspace

	shotBt  widget.Button
	pasteBt widget.Button
	openBt  widget.Button
	modeBt  widget.Button
	delimBt widget.Button
	clearBt widget.Button
	viewBt  widget.Button
	pinBt   widget.Button
	svgBt   widget.Button
	docxBt  widget.Button

	cpLatexBt widget.Button
	cpImgBt   widget.Button
	cpMMLBt   widget.Button
	cpOMMLBt  widget.Button
	cpTypstBt widget.Button
	cpAMBt    widget.Button
	cpPlainBt widget.Button

	latexEd   *text.Editor
	syncingEd bool

	formulas    []string
	activeIdx   int
	displayMode bool
	delim       recog.DelimiterKind

	loading   bool
	recogSeq  int
	statusMsg string
	statusErr bool
	parseHint string

	previewBmp   *com.ID2D1Bitmap1
	previewEpoch uint64
	previewKey   string
	previewImgR  gfx.Rect
	previewHot   bool

	hits []formulaHit
	hot  string

	topBarR  gfx.Rect
	snipBarR gfx.Rect
	tabsBarR gfx.Rect
	prevCard gfx.Rect
	codeCard gfx.Rect
}

func newFormulaPage(ws *Workspace) *formulaPage {
	p := &formulaPage{
		ws:          ws,
		formulas:    []string{""},
		activeIdx:   0,
		displayMode: true,
		delim:       recog.DelimDollar,
		statusMsg:   i18n.Tr("输入或粘贴 LaTeX 公式实时渲染，也可截图或粘贴公式图片识别"),
	}

	p.shotBt = widget.Button{
		Kind:    widget.ButtonPrimary,
		Icon:    icons.Camera,
		Text:    i18n.Tr("截图识公式"),
		Tooltip: i18n.Tr("隐藏当前窗口并框选屏幕公式识别"),
		OnClick: func() {
			if ws.opts.TriggerScreenshotFormula != nil {
				ws.HideImmediate()
				ws.opts.TriggerScreenshotFormula()
			}
		},
	}
	p.pasteBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Icon:    icons.Clipboard,
		Text:    i18n.Tr("粘贴识别/代码"),
		Tooltip: i18n.Tr("粘贴剪贴板中的公式图片自动识别，或直接粘贴 LaTeX 代码"),
		OnClick: p.pasteImageOrLaTeX,
	}
	p.openBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Icon:    icons.Folder,
		Text:    i18n.Tr("打开图片"),
		Tooltip: i18n.Tr("打开本地图片识别其中的数学公式"),
		OnClick: p.openImageForRecognition,
	}
	// Like the delimiter button beside it, this cycles a setting and names the current one,
	// so it isn't drawn selected: that would put a second accent next to the primary button.
	p.modeBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Text:    i18n.Tr("行间公式"),
		Tooltip: i18n.Tr("切换行间 (Display) / 行内 (Inline) 排版模式"),
		OnClick: func() {
			p.displayMode = !p.displayMode
			if p.displayMode {
				p.modeBt.Text = i18n.Tr("行间公式")
			} else {
				p.modeBt.Text = i18n.Tr("行内公式")
			}
			p.previewKey = ""
			ws.invalidate()
		},
	}
	p.delimBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Text:    i18n.Tr("定界: ") + recog.DelimiterLabels[p.delim],
		Tooltip: i18n.Tr("切换复制 LaTeX 时的包裹定界符"),
		OnClick: func() {
			p.delim = (p.delim + 1) % 7
			p.delimBt.Text = i18n.Tr("定界: ") + recog.DelimiterLabels[p.delim]
			ws.invalidate()
		},
	}
	p.clearBt = widget.Button{
		Kind:    widget.ButtonIcon,
		Icon:    icons.Broom,
		Tooltip: i18n.Tr("清空当前公式"),
		OnClick: func() {
			p.setActiveLaTeX("")
			p.parseHint = ""
			p.setStatus(i18n.Tr("已清空公式内容"), false)
		},
	}

	p.viewBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Eye,
		Text:    i18n.Tr("看大图"),
		Tooltip: i18n.Tr("在内置看图器中查看超清公式图像"),
		OnClick: p.openPreviewInViewer,
	}
	p.pinBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Pin,
		Text:    i18n.Tr("贴到屏幕"),
		Tooltip: i18n.Tr("生成可无损矢量缩放的公式贴图窗口"),
		OnClick: func() {
			tex := p.effectiveLaTeX()
			if tex == "" || ws.opts.OnPinFormula == nil {
				return
			}
			ws.opts.OnPinFormula(tex)
			p.setStatus(i18n.Tr("已将公式贴到屏幕"), false)
		},
	}
	p.svgBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Save,
		Text:    i18n.Tr("存 SVG"),
		Tooltip: i18n.Tr("导出为纯路径矢量 SVG 文件"),
		OnClick: p.exportSVG,
	}
	p.docxBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Document,
		Text:    i18n.Tr("存 DOCX"),
		Tooltip: i18n.Tr("导出为含原生可编辑公式的 Word (.docx) 文档"),
		OnClick: p.exportDOCX,
	}

	p.cpLatexBt = widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Copy, Text: i18n.Tr("复制 LaTeX"), OnClick: func() { p.copyFormat("latex") }}
	p.cpImgBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Image, Text: i18n.Tr("复制图片"), OnClick: func() { p.copyFormat("img") }}
	p.cpMMLBt = widget.Button{Kind: widget.ButtonStandard, Text: "MathML", OnClick: func() { p.copyFormat("mml") }}
	p.cpOMMLBt = widget.Button{Kind: widget.ButtonStandard, Text: "Word OMML", OnClick: func() { p.copyFormat("omml") }}
	p.cpTypstBt = widget.Button{Kind: widget.ButtonStandard, Text: "Typst", OnClick: func() { p.copyFormat("typst") }}
	p.cpAMBt = widget.Button{Kind: widget.ButtonStandard, Text: "AsciiMath", OnClick: func() { p.copyFormat("am") }}
	p.cpPlainBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("纯文本"), OnClick: func() { p.copyFormat("plain") }}

	p.latexEd = text.New(text.Config{
		Placeholder: i18n.Tr(`输入或编辑 LaTeX 公式（如 \frac{-b \pm \sqrt{b^2 - 4ac}}{2a}），支持上方快捷符号与截图识公式…`),
		Multiline:   true,
		Monospace:   true,
		Borderless:  true,
		FontSize:    13.5,
		OnChange: func(val string) {
			if p.syncingEd {
				return
			}
			if len(p.formulas) == 0 {
				p.formulas = []string{val}
				p.activeIdx = 0
			} else if p.activeIdx >= 0 && p.activeIdx < len(p.formulas) {
				p.formulas[p.activeIdx] = val
			}
			ws.invalidate()
		},
	})
	return p
}

func (p *formulaPage) releaseGPUBitmaps() {
	com.Release(&p.previewBmp)
	p.previewEpoch = 0
}

func (p *formulaPage) close() {
	p.latexEd.Close()
	com.Release(&p.previewBmp)
}

func (p *formulaPage) setStatus(msg string, isErr bool) {
	p.statusMsg = msg
	p.statusErr = isErr
	p.ws.invalidate()
}

func (p *formulaPage) currentLaTeX() string {
	return strings.TrimSpace(p.latexEd.Text())
}

func (p *formulaPage) effectiveLaTeX() string {
	if s := p.currentLaTeX(); s != "" {
		return s
	}
	return sampleShowcaseLaTeX
}

func stripOuterMathDelimiters(raw string) string {
	s := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(s, "$$") && strings.HasSuffix(s, "$$") && len(s) >= 4:
		return strings.TrimSpace(s[2 : len(s)-2])
	case strings.HasPrefix(s, `\[`) && strings.HasSuffix(s, `\]`) && len(s) >= 4:
		return strings.TrimSpace(s[2 : len(s)-2])
	case strings.HasPrefix(s, `\(`) && strings.HasSuffix(s, `\)`) && len(s) >= 4:
		return strings.TrimSpace(s[2 : len(s)-2])
	case strings.HasPrefix(s, "$") && strings.HasSuffix(s, "$") && len(s) >= 2 && !strings.Contains(s[1:len(s)-1], "$"):
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	for _, env := range []string{"equation*", "equation", "align*", "align"} {
		beg := `\begin{` + env + `}`
		end := `\end{` + env + `}`
		if strings.HasPrefix(s, beg) && strings.HasSuffix(s, end) && len(s) >= len(beg)+len(end) {
			return strings.TrimSpace(s[len(beg) : len(s)-len(end)])
		}
	}
	return s
}

func (p *formulaPage) setActiveLaTeX(tex string) {
	clean := stripOuterMathDelimiters(tex)
	if len(p.formulas) == 0 {
		p.formulas = []string{clean}
		p.activeIdx = 0
	} else {
		if p.activeIdx < 0 || p.activeIdx >= len(p.formulas) {
			p.activeIdx = 0
		}
		p.formulas[p.activeIdx] = clean
	}
	p.syncingEd = true
	p.latexEd.SetText(clean)
	p.syncingEd = false
	p.previewKey = ""
	p.ws.invalidate()
}

// LoadFormulas populates the workbench with one or more LaTeX formulas and focuses the editor.
func (p *formulaPage) LoadFormulas(items []string) {
	p.loading = false
	cleaned := make([]string, 0, len(items))
	for _, it := range items {
		if s := stripOuterMathDelimiters(it); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	if len(cleaned) == 0 {
		cleaned = []string{""}
	}
	p.formulas = cleaned
	p.activeIdx = 0
	p.syncingEd = true
	p.latexEd.SetText(cleaned[0])
	p.syncingEd = false
	p.parseHint = ""
	p.previewKey = ""
	if p.ws.win != nil {
		p.latexEd.Focus(p.ws.win, true, theme.Current().ReducedMotion)
	}
	p.ws.invalidate()
}

func (p *formulaPage) switchFormulaTab(idx int) {
	if idx < 0 || idx >= len(p.formulas) {
		return
	}
	if p.activeIdx >= 0 && p.activeIdx < len(p.formulas) {
		p.formulas[p.activeIdx] = p.latexEd.Text()
	}
	p.activeIdx = idx
	p.syncingEd = true
	p.latexEd.SetText(p.formulas[idx])
	p.syncingEd = false
	p.parseHint = ""
	p.previewKey = ""
	if p.ws.win != nil {
		p.latexEd.Focus(p.ws.win, true, theme.Current().ReducedMotion)
	}
	p.ws.invalidate()
}

func (p *formulaPage) insertSnippet(snip string) {
	cur := p.latexEd.Text()
	if strings.TrimSpace(cur) == "" {
		p.setActiveLaTeX(snip)
	} else {
		sep := " "
		if strings.HasSuffix(cur, " ") || strings.HasSuffix(cur, "\n") {
			sep = ""
		}
		p.setActiveLaTeX(cur + sep + snip)
	}
	if p.ws.win != nil {
		p.latexEd.Focus(p.ws.win, true, theme.Current().ReducedMotion)
	}
}

// RecognizeImage runs VLM formula extraction asynchronously and loads results into the editor.
func (p *formulaPage) RecognizeImage(img *image.NRGBA, sourceLabel string) {
	if img == nil {
		return
	}
	if p.ws.opts.RecognizeFormulaImage == nil {
		p.setStatus(i18n.Tr("未连接公式识别服务，可在下方直接输入编辑 LaTeX"), true)
		return
	}
	p.recogSeq++
	seq := p.recogSeq
	p.loading = true
	p.setStatus(i18n.Tr("正在识别数学公式 (")+sourceLabel+")…", false)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		list, err := p.ws.opts.RecognizeFormulaImage(ctx, img)
		Post(func() {
			if p.ws.disposed || seq != p.recogSeq {
				return
			}
			p.loading = false
			if err != nil {
				p.setStatus(i18n.Tr("识别失败: ")+err.Error(), true)
				return
			}
			if len(list) == 0 {
				p.setStatus(i18n.Tr("未检测到数学公式，可直接在下方输入 LaTeX"), true)
				return
			}
			p.LoadFormulas(list)
			p.setStatus(i18n.Trf("已识别 %d 个公式 · 可直接编辑实时预览", len(list)), false)
		})
	}()
}

func (p *formulaPage) pasteImageOrLaTeX() {
	go func() {
		rc, err := winclip.ReadRich(context.Background())
		if err != nil {
			return
		}
		if rc.Image != nil {
			im := imageToNRGBA(rc.Image)
			Post(func() {
				if !p.ws.disposed {
					p.RecognizeImage(im, i18n.Tr("剪贴板图片"))
				}
			})
			return
		}
		if len(rc.Files) > 0 && IsImageFilePath(rc.Files[0]) {
			fp := rc.Files[0]
			if im, decErr := DecodeImageFile(fp); decErr == nil && im != nil {
				Post(func() {
					if !p.ws.disposed {
						p.RecognizeImage(im, filepath.Base(fp))
					}
				})
				return
			}
		}
		if txt := strings.TrimSpace(rc.Text); txt != "" {
			Post(func() {
				if !p.ws.disposed {
					p.setActiveLaTeX(txt)
					p.setStatus(i18n.Tr("已从剪贴板载入 LaTeX 代码"), false)
				}
			})
		}
	}()
}

func (p *formulaPage) openImageForRecognition() {
	if fp, ok, _ := save.ShowOpenFileDialog("", i18n.Tr("选择包含数学公式的图片"), i18n.Tr("图片文件 (*.png;*.jpg;*.jpeg;*.bmp;*.webp;*.gif)"), "*.png;*.jpg;*.jpeg;*.bmp;*.webp;*.gif"); ok && fp != "" {
		go func() {
			im, err := DecodeImageFile(fp)
			if err != nil || im == nil {
				Post(func() {
					if !p.ws.disposed {
						p.setStatus(i18n.Tr("读取图片失败: ")+filepath.Base(fp), true)
					}
				})
				return
			}
			Post(func() {
				if !p.ws.disposed {
					p.RecognizeImage(im, filepath.Base(fp))
				}
			})
		}()
	}
}

func renderFormulaWhiteCard(latex string, display bool, fontPx uint32, scale float32) (*image.NRGBA, error) {
	bgra, err := native.MathToBGRA(latex, display, fontPx, scale, 0x111827FF)
	if err != nil || bgra.Width <= 0 || bgra.Height <= 0 {
		if err == nil {
			err = fmt.Errorf("empty formula render")
		}
		return nil, err
	}
	pad := 20
	out := image.NewNRGBA(image.Rect(0, 0, bgra.Width+pad*2, bgra.Height+pad*2))
	for i := range out.Pix {
		out.Pix[i] = 255
	}
	for y := 0; y < bgra.Height; y++ {
		for x := 0; x < bgra.Width; x++ {
			so := (y*bgra.Width + x) * 4
			a := bgra.Pix[so+3]
			if a == 0 {
				continue
			}
			sa := float64(a) / 255.0
			inv := 1.0 - sa
			do := (y+pad)*out.Stride + (x+pad)*4
			out.Pix[do] = uint8(min(255.0, float64(bgra.Pix[so+2])+255.0*inv))
			out.Pix[do+1] = uint8(min(255.0, float64(bgra.Pix[so+1])+255.0*inv))
			out.Pix[do+2] = uint8(min(255.0, float64(bgra.Pix[so])+255.0*inv))
			out.Pix[do+3] = 255
		}
	}
	return out, nil
}

func (p *formulaPage) openPreviewInViewer() {
	tex := p.effectiveLaTeX()
	if tex == "" || !native.Available() {
		return
	}
	disp := p.displayMode
	go func() {
		im, err := renderFormulaWhiteCard(tex, disp, 48, 3.0)
		if err != nil || im == nil {
			return
		}
		Post(func() {
			if !p.ws.disposed {
				p.ws.OpenImageViewer(im, i18n.Tr("公式高清预览"), nil, 0)
			}
		})
	}()
}

func (p *formulaPage) copyFormat(kind string) {
	tex := p.effectiveLaTeX()
	if tex == "" {
		return
	}
	disp := p.displayMode
	dl := p.delim
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), winclip.DefaultWriteTimeout)
		defer cancel()
		var err error
		var label string
		switch kind {
		case "latex":
			err = winclip.SetText(ctx, recog.WrapFormula(tex, dl), winclip.WriteOptions{})
			label = "LaTeX (" + recog.DelimiterLabels[dl] + ")"
		case "plain":
			err = winclip.SetText(ctx, recog.LaTeXToPlainText(tex), winclip.WriteOptions{})
			label = i18n.Tr("纯文本公式")
		case "img":
			var im *image.NRGBA
			im, err = renderFormulaWhiteCard(tex, disp, 48, 2.5)
			if err == nil {
				err = winclip.SetImage(ctx, im, true)
			}
			label = i18n.Tr("高清白底公式图片")
		case "mml":
			var s string
			s, err = native.ConvertMath(tex, native.MathML, disp)
			if err == nil {
				err = winclip.SetText(ctx, s, winclip.WriteOptions{})
			}
			label = "MathML"
		case "omml":
			var s string
			s, err = native.ConvertMath(tex, native.MathOMML, disp)
			if err == nil {
				err = winclip.SetText(ctx, s, winclip.WriteOptions{})
			}
			label = "Word OMML"
		case "typst":
			var s string
			s, err = native.ConvertMath(tex, native.MathTypst, disp)
			if err == nil {
				err = winclip.SetText(ctx, s, winclip.WriteOptions{})
			}
			label = "Typst"
		case "am":
			var s string
			s, err = native.ConvertMath(tex, native.AsciiMath, disp)
			if err == nil {
				err = winclip.SetText(ctx, s, winclip.WriteOptions{})
			}
			label = "AsciiMath"
		}
		Post(func() {
			if p.ws.disposed {
				return
			}
			if err != nil {
				p.setStatus(i18n.Tr("导出失败: ")+err.Error(), true)
			} else {
				p.setStatus(i18n.Tr("已复制 ")+label, false)
			}
		})
	}()
}

func (p *formulaPage) exportSVG() {
	tex := p.effectiveLaTeX()
	if tex == "" || !native.Available() {
		return
	}
	svg, err := native.MathToSVG(tex, p.displayMode, 36, 0x111827FF)
	if err != nil {
		p.setStatus(i18n.Tr("生成 SVG 失败: ")+err.Error(), true)
		return
	}
	if fp, ok, _ := save.ShowClassicSaveDialog("", "formula.svg"); ok && fp != "" {
		if err := os.WriteFile(fp, []byte(svg), 0o644); err == nil {
			p.setStatus(i18n.Tr("已保存矢量 SVG: ")+filepath.Base(fp), false)
		}
	}
}

func (p *formulaPage) exportDOCX() {
	tex := p.effectiveLaTeX()
	if tex == "" || !native.Available() {
		return
	}
	omml, err := native.ConvertMath(tex, native.MathOMML, p.displayMode)
	if err != nil {
		p.setStatus(i18n.Tr("转换 Word OMML 失败: ")+err.Error(), true)
		return
	}
	docx, err := pin.BuildDOCXWithOMML(omml)
	if err != nil {
		p.setStatus(i18n.Tr("生成 DOCX 失败: ")+err.Error(), true)
		return
	}
	if fp, ok, _ := save.ShowClassicSaveDialog("", "formula.docx"); ok && fp != "" {
		if err := os.WriteFile(fp, docx, 0o644); err == nil {
			p.setStatus(i18n.Tr("已保存 Word 公式文档: ")+filepath.Base(fp), false)
		}
	}
}

func (p *formulaPage) allButtons() []*widget.Button {
	return []*widget.Button{
		&p.shotBt, &p.pasteBt, &p.openBt, &p.modeBt, &p.delimBt, &p.clearBt,
		&p.viewBt, &p.pinBt, &p.svgBt, &p.docxBt,
		&p.cpLatexBt, &p.cpImgBt, &p.cpMMLBt, &p.cpOMMLBt, &p.cpTypstBt, &p.cpAMBt, &p.cpPlainBt,
	}
}

// uiBtnWidth computes a comfortable, never-truncating DIP width for a Fluent widget.Button
// using DirectWrite text measurement when the GPU device is initialized.
func uiBtnWidth(b *widget.Button) float32 {
	if b == nil {
		return 0
	}
	if b.Text == "" {
		return 30
	}
	th := theme.Current()
	weight := uint32(com.DWRITE_FONT_WEIGHT_REGULAR)
	if b.Kind == widget.ButtonPrimary || b.Kind == widget.ButtonDanger {
		weight = com.DWRITE_FONT_WEIGHT_MEDIUM
	} else if b.Kind == widget.ButtonLink {
		weight = com.DWRITE_FONT_WEIGHT_MEDIUM
	}
	var tw float32
	if dev := host.Device(); dev != nil {
		tw, _ = dev.MeasureText(b.Text, gfx.TextStyle{
			Family: th.FontSans,
			Size:   theme.BaseFontSize,
			Weight: weight,
		}, 4096, 32)
	} else {
		for _, r := range b.Text {
			if r > 127 {
				tw += 14
			} else {
				tw += 8.2
			}
		}
	}
	w := float32(math.Ceil(float64(tw))) + 20
	if b.Icon != icons.None {
		w += 20
	}
	return max(48, w)
}

// uiLinkBtnWidth measures the exact tight pill width for a compact header ButtonLink
// (7 DIP horizontal padding on each side, plus 14 DIP icon + 6 DIP gap when b.Icon != icons.None)
// so neighboring header link buttons maintain identical visual spacing regardless of label length.
func uiLinkBtnWidth(b *widget.Button) float32 {
	if b == nil || b.Text == "" {
		return 0
	}
	th := theme.Current()
	var tw float32
	if dev := host.Device(); dev != nil {
		tw, _ = dev.MeasureText(b.Text, gfx.TextStyle{
			Family: th.FontSans,
			Size:   theme.BaseFontSize,
			Weight: com.DWRITE_FONT_WEIGHT_MEDIUM,
		}, 4096, 28)
	} else {
		for _, r := range b.Text {
			if r > 127 {
				tw += 13
			} else {
				tw += 7.5
			}
		}
	}
	w := float32(math.Ceil(float64(tw))) + 14
	if b.Icon != icons.None {
		w += 20
	}
	return w
}

func (p *formulaPage) layout(area gfx.Rect) {
	y := area.Y
	p.topBarR = gfx.Rect{X: area.X, Y: y, W: area.W, H: 32}

	x := area.X
	placeTop := func(b *widget.Button) {
		bw := uiBtnWidth(b)
		if x+bw > area.Right() {
			b.Bounds = gfx.Rect{}
			return
		}
		b.Bounds = gfx.Rect{X: x, Y: y, W: bw, H: 30}
		x += bw + 6
	}
	placeTop(&p.shotBt)
	placeTop(&p.pasteBt)
	placeTop(&p.openBt)
	placeTop(&p.modeBt)
	placeTop(&p.delimBt)
	if x+30 <= area.Right() {
		p.clearBt.Bounds = gfx.Rect{X: x, Y: y + 1, W: 30, H: 28}
	} else {
		p.clearBt.Bounds = gfx.Rect{}
	}
	y += 38

	p.snipBarR = gfx.Rect{X: area.X, Y: y, W: area.W, H: 28}
	y += 34

	if len(p.formulas) > 1 {
		p.tabsBarR = gfx.Rect{X: area.X, Y: y, W: area.W, H: 28}
		y += 34
	} else {
		p.tabsBarR = gfx.Rect{}
	}

	remH := max(180, area.Bottom()-y)
	prevH := max(110, (remH-10)*0.48)
	p.prevCard = gfx.Rect{X: area.X, Y: y, W: area.W, H: prevH}
	p.codeCard = gfx.Rect{X: area.X, Y: p.prevCard.Bottom() + 10, W: area.W, H: max(110, area.Bottom()-(p.prevCard.Bottom()+10))}

	// Preview card top-right action buttons (auto-sized so labels never truncate)
	rx := p.prevCard.Right() - 10
	hy := p.prevCard.Y + 6
	placePrevRight := func(b *widget.Button, show bool) {
		bw := uiBtnWidth(b)
		if !show || rx-bw < p.prevCard.X+120 {
			b.Bounds = gfx.Rect{}
			return
		}
		rx -= bw
		b.Bounds = gfx.Rect{X: rx, Y: hy, W: bw, H: 26}
		rx -= 6
	}
	placePrevRight(&p.docxBt, true)
	placePrevRight(&p.svgBt, true)
	placePrevRight(&p.pinBt, p.ws.opts.OnPinFormula != nil)
	placePrevRight(&p.viewBt, true)

	// Code card multiline LaTeX editor + bottom multi-format copy bar
	p.latexEd.SetBounds(gfx.Rect{
		X: p.codeCard.X + 12,
		Y: p.codeCard.Y + 34,
		W: max(80, p.codeCard.W-14),
		H: max(44, p.codeCard.H-82),
	})

	fy := p.codeCard.Bottom() - 38
	fx := p.codeCard.X + 12
	placeCopy := func(b *widget.Button) {
		bw := uiBtnWidth(b)
		if fx+bw > p.codeCard.Right()-10 {
			b.Bounds = gfx.Rect{}
			return
		}
		b.Bounds = gfx.Rect{X: fx, Y: fy, W: bw, H: 28}
		fx += bw + 6
	}
	placeCopy(&p.cpLatexBt)
	placeCopy(&p.cpImgBt)
	placeCopy(&p.cpMMLBt)
	placeCopy(&p.cpOMMLBt)
	placeCopy(&p.cpTypstBt)
	placeCopy(&p.cpAMBt)
	placeCopy(&p.cpPlainBt)
}

func (p *formulaPage) handleEvent(ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	win := p.ws.win
	now := time.Now()

	for _, bt := range p.allButtons() {
		if bt.Bounds.Empty() {
			continue
		}
		c, d := bt.HandleEvent(win, ev, th)
		p.ws.buttonTip(bt, ev, now)
		if c {
			return true, true
		} else if d {
			dirty = true
		}
	}

	switch ev.Kind {
	case host.EventMouseMove:
		oldHot := p.hot
		p.hot = ""
		for _, h := range p.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				p.hot = fmt.Sprintf("%s:%d", h.id, h.idx)
				win.SetCursor(host.CursorHand)
				break
			}
		}
		hotPrev := !p.previewImgR.Empty() && p.previewImgR.Contains(ev.X, ev.Y)
		if hotPrev && p.hot == "" {
			win.SetCursor(host.CursorHand)
		}
		if p.hot != oldHot || hotPrev != p.previewHot {
			p.previewHot = hotPrev
			dirty = true
		}

	case host.EventMouseLeave:
		if p.hot != "" || p.previewHot {
			p.hot = ""
			p.previewHot = false
			dirty = true
		}

	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft {
			for _, h := range p.hits {
				if h.rect.Contains(ev.X, ev.Y) {
					switch h.id {
					case "snip":
						if h.idx >= 0 && h.idx < len(quickFormulaSnippets) {
							p.insertSnippet(quickFormulaSnippets[h.idx].tex)
						}
					case "ftab":
						p.switchFormulaTab(h.idx)
					case "fadd":
						if p.activeIdx >= 0 && p.activeIdx < len(p.formulas) {
							p.formulas[p.activeIdx] = p.latexEd.Text()
						}
						p.formulas = append(p.formulas, "")
						p.switchFormulaTab(len(p.formulas) - 1)
					}
					return true, true
				}
			}
			if !p.previewImgR.Empty() && p.previewImgR.Contains(ev.X, ev.Y) {
				p.openPreviewInViewer()
				return true, true
			}
			if !p.latexEd.Bounds().Contains(ev.X, ev.Y) {
				p.latexEd.Focus(win, false, th.ReducedMotion)
			}
		}

	case host.EventKeyDown:
		if ev.Mods.Ctrl && ev.VK == 'V' && !p.latexEd.Focused() {
			p.pasteImageOrLaTeX()
			return true, true
		}
	}

	if c, d := p.latexEd.HandleEvent(win, ev, th); c {
		return true, true
	} else if d {
		dirty = true
	}
	return false, dirty
}

func (p *formulaPage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	keep := false
	p.hits = p.hits[:0]

	for _, bt := range []*widget.Button{&p.shotBt, &p.pasteBt, &p.openBt, &p.modeBt, &p.delimBt, &p.clearBt} {
		if !bt.Bounds.Empty() && bt.Draw(c, th, now) {
			keep = true
		}
	}

	// Quick LaTeX structure & symbol insertion strip
	sx := p.snipBarR.X
	sy := p.snipBarR.Y + 1
	c.DrawText(i18n.Tr("快捷插入:"), gfx.Rect{X: sx, Y: sy, W: 58, H: 26}, gfx.TextStyle{
		Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter,
	}, pal.Ink3)
	sx += 62
	pillSt := gfx.TextStyle{Family: th.FontSans, Size: 11.5}
	for i, sn := range quickFormulaSnippets {
		lbl := i18n.Tr(sn.label)
		tw, _ := c.Device().MeasureText(lbl, pillSt, 400, 25)
		bw := max(44, float32(math.Ceil(float64(tw)))+20)
		if sx+bw > p.snipBarR.Right() {
			break
		}
		r := gfx.Rect{X: sx, Y: sy, W: bw, H: 25}
		p.hits = append(p.hits, formulaHit{id: "snip", idx: i, rect: r})
		isHot := p.hot == fmt.Sprintf("snip:%d", i)
		widget.DrawPillButton(c, th, r, lbl, icons.None, isHot, false, false, false, false)
		sx += bw + 5
	}

	// Multi-formula selector bar (when an image contains multiple formulas)
	if !p.tabsBarR.Empty() {
		tx := p.tabsBarR.X
		ty := p.tabsBarR.Y + 1
		for i := range p.formulas {
			r := gfx.Rect{X: tx, Y: ty, W: 70, H: 25}
			if r.Right() > p.tabsBarR.Right()-80 {
				break
			}
			p.hits = append(p.hits, formulaHit{id: "ftab", idx: i, rect: r})
			widget.DrawPillButton(c, th, r, i18n.Trf("公式 #%d", i+1), icons.None, p.hot == fmt.Sprintf("ftab:%d", i), i == p.activeIdx, false, false, false)
			tx += 75
		}
		addR := gfx.Rect{X: tx, Y: ty, W: 64, H: 25}
		p.hits = append(p.hits, formulaHit{id: "fadd", idx: 0, rect: addR})
		widget.DrawPillButton(c, th, addR, i18n.Tr("+ 新公式"), icons.None, p.hot == "fadd:0", false, false, false, false)
	}

	// Upper Card: Live High-DPI RaTeX Vector Preview
	c.DrawFluentSurface(p.prevCard, theme.RadiusCard, pal.LayerStrong, pal.Stroke, pal.Bevel, th.Dark)
	isEmptyInput := p.currentLaTeX() == ""
	prevTitle := i18n.Tr("实时公式排版预览 (点击公式查看大图)")
	if isEmptyInput {
		prevTitle = i18n.Tr("实时公式排版预览 · 示例 (在下方输入或粘贴 LaTeX 立即替换)")
	}
	hdrRight := p.prevCard.Right() - 14
	for _, bt := range []*widget.Button{&p.viewBt, &p.pinBt, &p.svgBt, &p.docxBt} {
		if !bt.Bounds.Empty() {
			if bt.Bounds.X-8 < hdrRight {
				hdrRight = bt.Bounds.X - 8
			}
			if bt.Draw(c, th, now) {
				keep = true
			}
		}
	}
	c.DrawText(prevTitle, gfx.Rect{X: p.prevCard.X + 14, Y: p.prevCard.Y + 8, W: max(40, hdrRight-(p.prevCard.X+14)), H: 22}, gfx.TextStyle{
		Family: th.FontSans, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, pal.Ink2)

	stageR := gfx.Rect{X: p.prevCard.X + 12, Y: p.prevCard.Y + 36, W: max(60, p.prevCard.W-24), H: max(48, p.prevCard.H-46)}
	p.previewImgR = gfx.Rect{}
	if p.loading {
		c.DrawText(p.statusMsg, stageR, gfx.TextStyle{
			Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
	} else if native.Available() && p.ws.win != nil && p.ws.win.Surface() != nil {
		tex := p.effectiveLaTeX()
		dpiSc := max(float32(1.0), float32(p.ws.win.DPI())/96.0)
		curEpoch := host.Device().Epoch()
		reqKey := fmt.Sprintf("%t|%t|%.2f|%s", th.Dark, p.displayMode, dpiSc, tex)
		if reqKey != p.previewKey || p.previewBmp == nil || p.previewEpoch != curEpoch {
			col := uint32(0x111827FF)
			if th.Dark {
				col = 0xF8FAFCFF
			}
			if bgra, rErr := native.MathToBGRA(tex, p.displayMode, 38, 1.6*dpiSc, col); rErr == nil && bgra.Width > 0 && bgra.Height > 0 {
				com.Release(&p.previewBmp)
				if bmp, bErr := p.ws.win.Surface().NewBitmapFromPremulBGRA(bgra.Width, bgra.Height, bgra.Pix); bErr == nil {
					p.previewBmp = bmp
					p.previewEpoch = curEpoch
					p.previewKey = reqKey
					p.parseHint = ""
				}
			} else if rErr != nil {
				p.previewKey = reqKey
				p.parseHint = i18n.Tr("LaTeX 语法未闭合，暂保留上次有效预览")
			}
		}
		if p.previewBmp != nil {
			sz := p.previewBmp.GetPixelSize()
			iw := float32(sz.Width) / (1.6 * dpiSc)
			ih := float32(sz.Height) / (1.6 * dpiSc)
			sc := float32(math.Min(float64(stageR.W-24)/float64(max(1, iw)), float64(stageR.H-16)/float64(max(1, ih))))
			if sc > 1.25 {
				sc = 1.25
			}
			dw, dh := max(1, iw*sc), max(1, ih*sc)
			dst := gfx.Rect{X: stageR.X + (stageR.W-dw)*0.5, Y: stageR.Y + (stageR.H-dh)*0.5, W: dw, H: dh}
			p.previewImgR = dst.Inset(-8, -6)
			if p.previewHot {
				c.FillRoundedRect(p.previewImgR, 6, pal.Hover)
			}
			alpha := float32(1.0)
			if isEmptyInput {
				alpha = 0.72
			}
			c.DrawBitmap(p.previewBmp, dst, alpha, false)
		}
	}

	// Lower Card: Editable LaTeX Source + 7-Format Copy Bar
	c.DrawFluentSurface(p.codeCard, theme.RadiusCard, pal.Layer, pal.Stroke, gfx.Color{}, th.Dark)
	codeHdr := i18n.Trf("LaTeX 公式编辑  ·  定界符: %s", recog.DelimiterLabels[p.delim])
	if p.parseHint != "" {
		codeHdr += "  ·  " + p.parseHint
	}
	c.DrawText(codeHdr, gfx.Rect{X: p.codeCard.X + 14, Y: p.codeCard.Y + 7, W: p.codeCard.W - 28, H: 22}, gfx.TextStyle{
		Family: th.FontSans, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, pal.Ink2)

	if p.latexEd.Draw(c, th, now) {
		keep = true
	}

	divY := p.codeCard.Bottom() - 44
	c.Line(p.codeCard.X+1, divY, p.codeCard.Right()-1, divY, pal.Stroke, 1, false)
	for _, bt := range []*widget.Button{&p.cpLatexBt, &p.cpImgBt, &p.cpMMLBt, &p.cpOMMLBt, &p.cpTypstBt, &p.cpAMBt, &p.cpPlainBt} {
		if !bt.Bounds.Empty() && bt.Draw(c, th, now) {
			keep = true
		}
	}
	return keep
}

func (p *formulaPage) statusSummary() (hint, count string, isErr bool) {
	hint = p.statusMsg
	if p.parseHint != "" && !p.statusErr {
		hint = p.parseHint
	}
	if n := len([]rune(p.currentLaTeX())); n > 0 {
		count = i18n.Trf("%d 字符", n)
	} else {
		count = i18n.Tr("示例预览")
	}
	return hint, count, p.statusErr
}
