package launcher

import (
	"context"
	"strings"
)

// SnipGlyphCmd exposes a built-in SnipGlyph capability as a first-class launcher command.
type SnipGlyphCmd struct {
	ID       string
	Title    string
	Subtitle string
	Aliases  []string
	Run      func()
}

// SnipGlyphProvider lets users trigger SnipGlyph's screenshot, OCR, translation,
// pin, color picker, compression, formula, and workspace commands right from Alt+Space.
type SnipGlyphProvider struct {
	cmds []SnipGlyphCmd
}

func NewSnipGlyphProvider(cmds []SnipGlyphCmd) *SnipGlyphProvider {
	return &SnipGlyphProvider{cmds: append([]SnipGlyphCmd(nil), cmds...)}
}

func (p *SnipGlyphProvider) ID() string { return "snipglyph" }

func (p *SnipGlyphProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll {
		return nil
	}
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil
	}
	var items []Item
	for _, c := range p.cmds {
		ok, sc, idx := MatchAny(q, c.Title, c.Aliases...)
		if !ok {
			continue
		}
		items = append(items, p.toItem(c, sc+60, idx))
	}
	return items
}

func (p *SnipGlyphProvider) QuickItems(limit int) []Item {
	n := min(limit, len(p.cmds))
	out := make([]Item, 0, n)
	for i := range n {
		out = append(out, p.toItem(p.cmds[i], 900-i*5, nil))
	}
	return out
}

func (p *SnipGlyphProvider) toItem(c SnipGlyphCmd, score int, idx []int) Item {
	cmd := c
	return Item{
		Key:          "snip:" + cmd.ID,
		ProviderID:   "snipglyph",
		Title:        cmd.Title,
		Subtitle:     cmd.Subtitle,
		Badge:        "SnipGlyph",
		IconKind:     IconSnip,
		MatchIndices: idx,
		Score:        score,
		Primary: func() ActionResult {
			if cmd.Run != nil {
				cmd.Run()
			}
			return ActionResult{Hide: true}
		},
	}
}
