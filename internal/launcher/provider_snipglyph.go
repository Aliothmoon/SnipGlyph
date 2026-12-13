package launcher

import (
	"context"
	"strings"
	"sync"
)

// SnipGlyphCmd exposes a built-in SnipGlyph capability as a first-class launcher command.
type SnipGlyphCmd struct {
	ID       string
	Title    string
	Subtitle string
	Icon     IconKind
	Aliases  []string
	Run      func()
	// Action, when set, replaces Run and decides the launcher's response itself.
	Action func() ActionResult
}

// SnipGlyphProvider lets users trigger SnipGlyph's screenshot, OCR, translation,
// pin, color picker, compression, formula, and workspace commands right from Alt+Space.
type SnipGlyphProvider struct {
	mu   sync.RWMutex
	cmds []SnipGlyphCmd
}

func (p *SnipGlyphProvider) SetCmds(cmds []SnipGlyphCmd) {
	p.mu.Lock()
	p.cmds = append([]SnipGlyphCmd(nil), cmds...)
	p.mu.Unlock()
}

func NewSnipGlyphProvider(cmds []SnipGlyphCmd) *SnipGlyphProvider {
	return &SnipGlyphProvider{cmds: append([]SnipGlyphCmd(nil), cmds...)}
}

func (p *SnipGlyphProvider) ID() string { return ProviderSnipGlyph }

func (p *SnipGlyphProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll {
		return nil
	}
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil
	}
	p.mu.RLock()
	cmds := p.cmds
	p.mu.RUnlock()
	var items []Item
	for _, c := range cmds {
		m, ok := MatchAny(q, c.Title, c.Aliases...)
		if !ok {
			continue
		}
		it := p.toItem(c, m.Score+60, m.Indices)
		it.Quality = m.Quality
		items = append(items, it)
	}
	return items
}

func (p *SnipGlyphProvider) FindByID(id string) (Item, bool) {
	p.mu.RLock()
	cmds := p.cmds
	p.mu.RUnlock()
	for _, c := range cmds {
		if c.ID == id {
			return p.toItem(c, 900, nil), true
		}
	}
	return Item{}, false
}

func (p *SnipGlyphProvider) QuickItems(limit int) []Item {
	p.mu.RLock()
	cmds := p.cmds
	p.mu.RUnlock()
	n := min(limit, len(cmds))
	out := make([]Item, 0, n)
	for i := range n {
		out = append(out, p.toItem(cmds[i], 900-i*5, nil))
	}
	return out
}

func (p *SnipGlyphProvider) toItem(c SnipGlyphCmd, score int, idx []int) Item {
	cmd := c
	icon := cmd.Icon
	if icon == 0 {
		icon = IconSnip
	}
	return Item{
		Key:          "snip:" + cmd.ID,
		ProviderID:   ProviderSnipGlyph,
		Title:        cmd.Title,
		Subtitle:     cmd.Subtitle,
		Badge:        "SnipGlyph",
		IconKind:     icon,
		MatchIndices: idx,
		Score:        score,
		Primary: func() ActionResult {
			if cmd.Action != nil {
				return cmd.Action()
			}
			if cmd.Run != nil {
				cmd.Run()
			}
			return ActionResult{Hide: true}
		},
	}
}
