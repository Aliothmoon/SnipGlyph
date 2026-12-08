//go:build windows

package ui

import (
	"fmt"
	"image"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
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
			ws.OpenImageViewer(img, "图片工作台", nil, 0)
		},
		OnToast:     ws.opts.OnToast,
	}, ws.invalidate)
	return p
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
		return "Ctrl+V 粘贴或拖入图片", "0 张", false
	}
	return fmt.Sprintf("画布 %d × %d px", caps.Width, caps.Height),
		fmt.Sprintf("%d 张", len(p.view.Document().Items)), false
}
