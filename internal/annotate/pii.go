package annotate

import (
	"fmt"
	"image"
	"math"
	"net/netip"
	"regexp"
	"strings"
)

// TextBox represents a single OCR word/line bounding box for Auto-Mosaic PII scanning.
type TextBox struct {
	Text string
	Rect RectF
}

// CodeBox represents a detected QR or barcode bounding box.
type CodeBox struct {
	Text string
	Rect RectF
}

var (
	reCNPhone = regexp.MustCompile(`(?:\+?86[-\s]?)?1[3-9]\d[-\s]?\d{4}[-\s]?\d{4}`)
	rePhone   = regexp.MustCompile(`(?:\+\d{1,3}[-\s]?)?\(?\d{3}\)?[-\s.]\d{3,4}[-\s.]\d{4}`)
	reEmail   = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	reURL     = regexp.MustCompile(`(?i)(?:https?://|www\.)[^\s<>"{}|\\^` + "`" + `\[\]]+`)
	reIPv4    = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	reHandle  = regexp.MustCompile(`@[A-Za-z0-9_\p{Han}]{2,24}`)
)

// DetectPIITargets scans OCR text boxes and QR/barcode boxes to produce // Auto-Mosaic targets (7 categories: phone, email, IP, URL, nickname, avatar, QR code;
// plain text/numbers are still clickable targets but not auto-masked).
func DetectPIITargets(ocrBoxes []TextBox, codeBoxes []CodeBox, autoMaskPrivacy bool) []AutoMosaicTarget {
	out := make([]AutoMosaicTarget, 0, len(codeBoxes)+len(ocrBoxes))

	// 1. QR / Barcodes -> always privacy-masked when autoMaskPrivacy is ON.
	for _, cb := range codeBoxes {
		key := "qr:" + strings.TrimSpace(cb.Text)
		out = append(out, AutoMosaicTarget{
			Rect:       cb.Rect.Normalized(),
			Category:   PIIQRCode,
			ContentKey: key,
			Masked:     autoMaskPrivacy,
		})
	}

	// 2. OCR boxes -> classify PII category and normalize ContentKey for 同步操作.
	for _, tb := range ocrBoxes {
		txt := strings.TrimSpace(tb.Text)
		if txt == "" || tb.Rect.W < 4 || tb.Rect.H < 4 {
			continue
		}
		cat, isPII := classifyPII(txt)
		out = append(out, AutoMosaicTarget{
			Rect:       tb.Rect.Normalized(),
			Category:   cat,
			ContentKey: strings.ToLower(txt),
			Masked:     isPII && autoMaskPrivacy,
		})
	}
	return out
}

func classifyPII(text string) (PIICategory, bool) {
	hasAt := strings.IndexByte(text, '@') >= 0
	if hasAt && reEmail.MatchString(text) {
		return PIIEmail, true
	}
	hasDot := strings.IndexByte(text, '.') >= 0
	if (hasDot || strings.IndexByte(text, ':') >= 0) && reURL.MatchString(text) {
		return PIIURL, true
	}
	digits := 0
	for i := 0; i < len(text); i++ {
		if text[i] >= '0' && text[i] <= '9' {
			digits++
		}
	}
	if digits >= 4 && hasDot {
		if m := reIPv4.FindString(text); m != "" {
			if _, err := netip.ParseAddr(m); err == nil {
				return PIIIP, true
			}
		}
	}
	if digits >= 7 && (reCNPhone.MatchString(text) || rePhone.MatchString(text)) {
		return PIIPhone, true
	}
	if hasAt && reHandle.MatchString(text) {
		return PIINickname, true
	}
	return PIIPlainText, false
}

// DetectAvatarTargets scans for square/rounded-square high-color-variance avatar blocks
// (24..108 px) adjacent to OCR text lines (e.g., chat or feed profile avatars).
func DetectAvatarTargets(img *image.NRGBA, ocrBoxes []TextBox, autoMaskPrivacy bool) []AutoMosaicTarget {
	if img == nil || len(ocrBoxes) == 0 {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 48 || h < 48 {
		return nil
	}

	overlapsAny := func(r RectF, boxes []TextBox) bool {
		for _, tb := range boxes {
			if rectsIntersect(r, tb.Rect.Normalized()) {
				return true
			}
		}
		return false
	}

	var found []AutoMosaicTarget
	seen := make([]RectF, 0, 8)
	for _, tb := range ocrBoxes {
		tr := tb.Rect.Normalized()
		if tr.H < 10 || tr.H > 64 {
			continue
		}
		sizes := []int{
			clampI(int(math.Round(float64(tr.H*1.8))), 28, 72),
			clampI(int(math.Round(float64(tr.H*2.4))), 36, 96),
		}
		for _, sz := range sizes {
			cx := int(math.Round(float64(tr.X))) - 12 - sz
			cy := int(math.Round(float64(tr.Y+tr.H*0.5))) - sz/2
			if cx < b.Min.X || cy < b.Min.Y || cx+sz > b.Max.X || cy+sz > b.Max.Y {
				continue
			}
			cand := RectF{X: float32(cx - b.Min.X), Y: float32(cy - b.Min.Y), W: float32(sz), H: float32(sz)}
			if overlapsAny(cand, ocrBoxes) {
				continue
			}
			dup := false
			for _, prev := range seen {
				if rectsIntersect(cand, prev) {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			if patchColorVariance(img, cx, cy, sz, sz) >= 24.0 {
				seen = append(seen, cand)
				found = append(found, AutoMosaicTarget{
					Rect:       cand,
					Category:   PIIAvatar,
					ContentKey: fmt.Sprintf("avatar:%d,%d", cx/16, cy/16),
					Masked:     autoMaskPrivacy,
				})
				break
			}
		}
	}
	return found
}

// DetectAllPIITargets combines OCR PII, QR/barcode, and heuristic avatar detection.
func DetectAllPIITargets(img *image.NRGBA, ocrBoxes []TextBox, codeBoxes []CodeBox, autoMaskPrivacy bool) []AutoMosaicTarget {
	out := DetectPIITargets(ocrBoxes, codeBoxes, autoMaskPrivacy)
	avatars := DetectAvatarTargets(img, ocrBoxes, autoMaskPrivacy)
	return append(out, avatars...)
}

func patchColorVariance(img *image.NRGBA, x0, y0, w, h int) float64 {
	b := img.Bounds()
	var sumR, sumG, sumB, sumSat float64
	var cnt float64
	step := max(1, min(w, h)/12)
	for y := y0 + 2; y < y0+h-2; y += step {
		for x := x0 + 2; x < x0+w-2; x += step {
			off := (y-b.Min.Y)*img.Stride + (x-b.Min.X)*4
			r, g, bl := float64(img.Pix[off]), float64(img.Pix[off+1]), float64(img.Pix[off+2])
			sumR += r
			sumG += g
			sumB += bl
			mx := math.Max(r, math.Max(g, bl))
			mn := math.Min(r, math.Min(g, bl))
			sumSat += mx - mn
			cnt++
		}
	}
	if cnt < 4 {
		return 0
	}
	meanR, meanG, meanB := sumR/cnt, sumG/cnt, sumB/cnt
	var sq float64
	for y := y0 + 2; y < y0+h-2; y += step {
		for x := x0 + 2; x < x0+w-2; x += step {
			off := (y-b.Min.Y)*img.Stride + (x-b.Min.X)*4
			dr := float64(img.Pix[off]) - meanR
			dg := float64(img.Pix[off+1]) - meanG
			db := float64(img.Pix[off+2]) - meanB
			sq += (dr*dr + dg*dg + db*db) / 3.0
		}
	}
	stdDev := math.Sqrt(sq / cnt)
	meanSat := sumSat / cnt
	return stdDev + meanSat*0.35
}
