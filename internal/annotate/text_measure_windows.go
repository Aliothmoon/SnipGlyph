//go:build windows

package annotate

import (
	"math"
	"sync"
	"unicode/utf16"

	"SnipGlyph/internal/gfx/com"
)

type dwFmtKey struct {
	fontName string
	sizeHalf int
	bold     bool
	italic   bool
}

type dwWidthKey struct {
	fmt  dwFmtKey
	line string
}

var (
	dwMu       sync.Mutex
	dwInitDone bool
	dwFactory  *com.IDWriteFactory
	dwFormats  = make(map[dwFmtKey]*com.IDWriteTextFormat, 16)
	dwWidths   = make(map[dwWidthKey]float32, 512)
)

func init() {
	customMeasureLineWidth = measureLineDirectWrite
}

func measureLineDirectWrite(line, fontName string, fontSize float32, bold, italic bool) (float32, bool) {
	if line == "" {
		return 0, true
	}
	if fontName == "" {
		fontName = "Microsoft YaHei UI"
	}
	if fontSize < 6 {
		fontSize = 6
	}
	sizeHalf := int(math.Round(float64(fontSize * 2)))
	fk := dwFmtKey{fontName: fontName, sizeHalf: sizeHalf, bold: bold, italic: italic}

	dwMu.Lock()
	defer dwMu.Unlock()

	if len(line) <= 256 {
		if w, ok := dwWidths[dwWidthKey{fmt: fk, line: line}]; ok {
			return w, true
		}
	}
	if !dwInitDone {
		dwInitDone = true
		dwFactory, _ = com.DWriteCreateFactory(com.DWRITE_FACTORY_TYPE_SHARED)
	}
	if dwFactory == nil {
		return 0, false
	}

	tf, ok := dwFormats[fk]
	if !ok {
		weight := com.DWRITE_FONT_WEIGHT_REGULAR
		if bold {
			weight = com.DWRITE_FONT_WEIGHT_BOLD
		}
		style := com.DWRITE_FONT_STYLE_NORMAL
		if italic {
			style = com.DWRITE_FONT_STYLE_ITALIC
		}
		var err error
		tf, err = dwFactory.CreateTextFormat(fontName, weight, style, com.DWRITE_FONT_STRETCH_NORMAL, float32(sizeHalf)*0.5, "zh-CN")
		if err != nil || tf == nil {
			return 0, false
		}
		tf.SetWordWrapping(com.DWRITE_WORD_WRAPPING_NO_WRAP)
		dwFormats[fk] = tf
	}

	u16 := utf16.Encode([]rune(line))
	tl, err := dwFactory.CreateTextLayoutUTF16(u16, tf, 32768, 4096)
	if err != nil || tl == nil {
		return 0, false
	}
	defer com.Release(&tl)

	m, err := tl.GetMetrics()
	if err != nil {
		return 0, false
	}
	w := max(m.Width, m.WidthIncludingTrailingWhitespace)
	if len(line) <= 256 {
		if len(dwWidths) >= 1024 {
			clear(dwWidths)
		}
		dwWidths[dwWidthKey{fmt: fk, line: line}] = w
	}
	return w, true
}
