//go:build windows

package ui

import (
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// fileSearchPage is local file search as a workspace page: a file search of its own, separate
// from the standalone window, drawn into the page area. It is made the first time it shows.
type fileSearchPage struct {
	ws     *Workspace
	view   *FileSearchWindow
	bounds gfx.Rect
}

func newFileSearchPage(ws *Workspace) *fileSearchPage {
	return &fileSearchPage{ws: ws}
}

// ensureView makes the search the first time the page shows.
func (p *fileSearchPage) ensureView() *FileSearchWindow {
	if p.view == nil && p.ws.win != nil {
		p.view = NewFileSearchPane(p.ws.opts.FileSearch, p.ws.win, &p.ws.tooltip, p.ws.Hide, p.ws.menuClosed)
		p.view.embed.rect = p.bounds
	}
	return p.view
}

func (p *fileSearchPage) activate() {
	if v := p.ensureView(); v != nil {
		v.activate()
	}
}

func (p *fileSearchPage) resume() {
	if v := p.ensureView(); v != nil {
		v.resumeEmbedded()
	}
}

func (p *fileSearchPage) imeComposing() bool {
	return p.view != nil && p.view.imeComposing()
}

func (p *fileSearchPage) deactivate() {
	if p.view != nil {
		p.view.deactivate()
	}
}

func (p *fileSearchPage) close() {
	if p.view != nil {
		p.view.Dispose()
		p.view = nil
	}
}

// reloadLabels follows a change of language.
func (p *fileSearchPage) reloadLabels() {
	if p.view != nil {
		p.view.refreshLabels()
	}
}

func (p *fileSearchPage) layout(r gfx.Rect) {
	p.bounds = r
	if p.view != nil {
		p.view.embed.rect = r
	}
}

func (p *fileSearchPage) handleEvent(ev host.Event, _ *theme.Theme) (bool, bool) {
	if p.view == nil {
		return false, false
	}
	p.view.handleEmbeddedEvent(ev) // it repaints the window itself
	return false, false
}

func (p *fileSearchPage) draw(c *gfx.Canvas, _ *theme.Theme, now time.Time) bool {
	if p.view == nil {
		return false
	}
	return p.view.drawEmbedded(c, p.bounds, now)
}

// drawOverlay draws the page's tooltip above everything else in the window.
func (p *fileSearchPage) drawOverlay(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if p.view == nil {
		return false
	}
	return p.view.drawEmbeddedOverlay(c, th, now)
}

// statusSummary leaves the window's status bar empty: the search has a footer of its own.
func (p *fileSearchPage) statusSummary() (hint, count string, isErr bool) {
	return "", "", false
}
