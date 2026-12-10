//go:build windows

package ui

import (
	"time"

	"SnipGlyph/internal/export"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// compressPage embeds export.BatchView directly as a native page inside SnipGlyph's unified Workspace.
type compressPage struct {
	ws     *Workspace
	view   *export.BatchView
	bounds gfx.Rect
}

func newCompressPage(ws *Workspace) *compressPage {
	p := &compressPage{ws: ws}
	p.view = export.NewBatchView(export.BatchViewOptions{
		OnToast: ws.opts.OnToast,
	}, ws.invalidate)
	return p
}

func (p *compressPage) AddPaths(paths []string) int {
	if p.view == nil {
		return 0
	}
	return p.view.AddPaths(paths)
}

func (p *compressPage) releaseGPUBitmaps() {
	if p.view != nil {
		p.view.ReleaseGPUBitmaps()
	}
}

func (p *compressPage) close() {
	if p.view != nil {
		p.view.Release()
	}
}

func (p *compressPage) layout(r gfx.Rect) {
	p.bounds = r
}

func (p *compressPage) handleEvent(ev host.Event, _ *theme.Theme) (bool, bool) {
	if p.view == nil {
		return false, false
	}
	c, d := p.view.HandleEvent(p.ws.win, ev, p.bounds)
	if ev.Kind == host.EventMouseMove {
		if tip, r, ok := p.view.HoveredTip(ev.X, ev.Y); ok {
			p.ws.tooltip.SetTarget(tip, r, time.Now())
		}
	}
	return c, d
}

func (p *compressPage) draw(c *gfx.Canvas, _ *theme.Theme, now time.Time) bool {
	if p.view == nil || p.ws.win == nil {
		return false
	}
	return p.view.Render(c, p.ws.win.Surface(), p.bounds, now)
}

func (p *compressPage) statusSummary() (hint, count string, isErr bool) {
	if p.view == nil {
		return "", "", false
	}
	return p.view.StatusSummary()
}
