package stitch

import (
	"strconv"
	"strings"

	"SnipGlyph/internal/i18n"
)

// BBoxPt is an integer pixel coordinate (0 <= X < W, 0 <= Y < H) on the workbench canvas.
type BBoxPt struct {
	X int
	Y int
}

// BBox is an integer bounding box (X, Y, W, H) in canvas pixels.
type BBox struct {
	X int
	Y int
	W int
	H int
}

// BBoxFromPoints spans the box between two corner points, in either order.
func BBoxFromPoints(a, b BBoxPt) BBox {
	left := min(a.X, b.X)
	top := min(a.Y, b.Y)
	right := max(a.X, b.X)
	bottom := max(a.Y, b.Y)
	return BBox{X: left, Y: top, W: right - left, H: bottom - top}
}

// ParseCommaInts parses exactly expected comma-separated integers; both ',' and '，' separate.
func ParseCommaInts(raw, label string, expected int) ([]int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, i18n.Errorf("%s 不能为空", label)
	}
	example := "x, y"
	if expected == 4 {
		example = "x, y, w, h"
	}
	parts := strings.Split(strings.ReplaceAll(s, "，", ","), ",")
	if len(parts) != expected {
		return nil, i18n.Errorf("%s 格式不正确，请用逗号分隔（如 %s）", label, example)
	}
	out := make([]int, expected)
	for i, part := range parts {
		p := strings.TrimSpace(part)
		if p == "" {
			return nil, i18n.Errorf("%s 格式不正确，请用逗号分隔（如 %s）", label, example)
		}
		v, err := strconv.Atoi(p)
		if err != nil {
			return nil, i18n.Errorf("%s 中的每一项都必须是整数", label)
		}
		out[i] = v
	}
	return out, nil
}
