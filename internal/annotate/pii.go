package annotate

import (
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
