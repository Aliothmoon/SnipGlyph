//go:build windows

package ui

import (
	"image"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/stitch"
)

// stitchPage embeds stitch.WorkbenchView directly as a native page inside SnipGlyph's unified Workspace.
type stitchPage struct {
	ws     *Workspace
	view   *stitch.WorkbenchView
	bounds gfx.Rect
}

func newStitchPage(ws *Workspace) *stitchPage {
	p := &stitchPage{ws: ws}
	p.view = stitch.NewWorkbenchView(stitch.WorkbenchOptions{
		RecoveryDir: ws.opts.StitchRecoveryDir,
		OnEditImage: ws.opts.OnStitchEdit,
		OnPinImage:  ws.opts.OnStitchPin,
		OnSaveImage: ws.opts.OnStitchSave,
		OnViewImage: func(img *image.NRGBA) {
			ws.OpenImageViewer(img, i18n.Tr("图片工作台"), nil, 0)
		},
		OnToast: ws.opts.OnToast,
	}, ws.invalidate)
	return p
}

func (p *stitchPage) releaseGPUBitmaps() {
	if p.view != nil {
		p.view.ReleaseGPUBitmaps()
	}
}

func (p *stitchPage) close() {
	if p.view != nil {
		p.view.Release()
	}
}

func (p *stitchPage) layout(r gfx.Rect) {
	p.bounds = r
}

func (p *stitchPage) handleEvent(ev host.Event, _ *theme.Theme) (bool, bool) {
	if p.view == nil {
		return false, false
	}
	return p.view.HandleEventWithWin(p.ws.win, ev, p.bounds)
}

func (p *stitchPage) draw(c *gfx.Canvas, _ *theme.Theme, now time.Time) bool {
	if p.view == nil || p.ws.win == nil {
		return false
	}
	return p.view.Render(c, p.ws.win.Surface(), p.bounds, now)
}

func (p *stitchPage) statusSummary() (hint, count string, isErr bool) {
	if p.view == nil {
		return "", "", false
	}
	caps := p.view.Document().Capabilities()
	if caps.Width == 0 {
		return i18n.Tr("Ctrl+V 粘贴或拖入图片"), i18n.Tr("0 张"), false
	}
	// The status bar is the canvas's one readout of its size, annotations and limits.
	hint = i18n.Trf("画布 %d × %d px", caps.Width, caps.Height)
	if ann := p.view.AnnotDocument(); ann != nil && len(ann.Items) > 0 {
		hint += i18n.Trf(" · %d 处标注", len(ann.Items))
	}
	if !caps.CanCopyEdit {
		hint += i18n.Tr(" (超 29,000 px 仅支持保存)")
	}
	return hint, i18n.Trf("%d 张", len(p.view.Document().Items)), false
}
