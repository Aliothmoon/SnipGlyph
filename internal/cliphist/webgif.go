package cliphist

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/winclip"
)

const webGIFUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// ExtractWebGIFCandidateURL inspects a Windows CF_HTML clipboard payload produced by browsers
// (Chrome, Edge, Firefox, Electron) on "Copy image" and returns the remote image URL and Referer
// when the fragment holds a single <img> that could serve an animated GIF.
//
// Static-extension URLs (.png/.jpg/.jpeg/.webp/.svg/...) that do not reference GIF are rejected
// immediately so ordinary web photos never trigger network requests. When a CDN image-processing
// suffix transforms a .gif source (e.g. ".../foo.gif@300w.webp"), fallbackURL holds the stripped
// original .gif URL.
func ExtractWebGIFCandidateURL(htmlBytes []byte) (imgURL, fallbackURL, referer string, ok bool) {
	if len(htmlBytes) == 0 {
		return "", "", "", false
	}
	raw := string(htmlBytes)
	sourceURL := extractCFHTMLHeader(raw, "SourceURL:")
	frag := extractCFHTMLBodyFragment(raw)
	src, count := extractSingleImgSrc(frag)
	if count != 1 || src == "" {
		return "", "", "", false
	}
	src = strings.TrimSpace(html.UnescapeString(src))
	if src == "" {
		return "", "", "", false
	}
	lowerSrc := strings.ToLower(src)
	if strings.HasPrefix(lowerSrc, "data:") || strings.HasPrefix(lowerSrc, "file:") || strings.HasPrefix(lowerSrc, "blob:") {
		return "", "", "", false
	}

	var base *url.URL
	if sourceURL != "" {
		if u, err := url.Parse(sourceURL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			base = u
			referer = u.String()
		}
	}

	if strings.HasPrefix(src, "//") {
		if base != nil {
			src = base.Scheme + ":" + src
		} else {
			src = "https:" + src
		}
	}
	u, err := url.Parse(src)
	if err != nil {
		return "", "", "", false
	}
	if !u.IsAbs() {
		if base == nil {
			return "", "", "", false
		}
		u = base.ResolveReference(u)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", "", false
	}
	if !isWebGIFCandidateURL(u) {
		return "", "", "", false
	}
	imgURL = u.String()
	fallbackURL = stripCDNTransformAfterGIF(u)
	return imgURL, fallbackURL, referer, true
}

func extractCFHTMLHeader(raw, prefix string) string {
	lowerPrefix := strings.ToLower(prefix)
	// Headers sit before the first '<'.
	head := raw
	if idx := strings.IndexByte(raw, '<'); idx >= 0 {
		head = raw[:idx]
	}
	for line := range strings.Lines(head) {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= len(prefix) && strings.ToLower(trimmed[:len(prefix)]) == lowerPrefix {
			return strings.TrimSpace(trimmed[len(prefix):])
		}
	}
	return ""
}

func extractCFHTMLBodyFragment(raw string) string {
	const startMark = "<!--StartFragment-->"
	const endMark = "<!--EndFragment-->"
	if s := strings.Index(raw, startMark); s >= 0 {
		rest := raw[s+len(startMark):]
		if e := strings.Index(rest, endMark); e >= 0 {
			return rest[:e]
		}
		return rest
	}
	return raw
}

// extractSingleImgSrc finds <img> tags in frag and returns the src attribute if and only if
// exactly one <img> tag is present.
func extractSingleImgSrc(frag string) (string, int) {
	lower := strings.ToLower(frag)
	count := 0
	src := ""
	pos := 0
	for pos < len(lower) {
		idx := strings.Index(lower[pos:], "<img")
		if idx < 0 {
			break
		}
		tagStart := pos + idx
		afterName := tagStart + 4
		if afterName < len(lower) {
			ch := lower[afterName]
			if ch != ' ' && ch != '\t' && ch != '\r' && ch != '\n' && ch != '/' && ch != '>' {
				pos = afterName
				continue
			}
		}
		tagEnd := findHTMLTagEnd(frag, afterName)
		if tagEnd < 0 {
			break
		}
		count++
		if count > 1 {
			return "", count
		}
		src = extractImgAttr(frag[afterName:tagEnd], "src")
		pos = tagEnd + 1
	}
	return src, count
}

func findHTMLTagEnd(s string, from int) int {
	var quote byte
	for i := from; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
		} else if c == '>' {
			return i
		}
	}
	return -1
}

// extractImgAttr extracts a standalone HTML attribute value (e.g. "src", never "data-src" or "srcset").
func extractImgAttr(attrs, name string) string {
	n := len(attrs)
	i := 0
	for i < n {
		for i < n && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n' || attrs[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		kStart := i
		for i < n && attrs[i] != '=' && attrs[i] != ' ' && attrs[i] != '\t' && attrs[i] != '\r' && attrs[i] != '\n' && attrs[i] != '/' {
			i++
		}
		key := attrs[kStart:i]
		for i < n && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n') {
			i++
		}
		val := ""
		if i < n && attrs[i] == '=' {
			i++
			for i < n && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n') {
				i++
			}
			if i < n && (attrs[i] == '"' || attrs[i] == '\'') {
				q := attrs[i]
				i++
				vStart := i
				for i < n && attrs[i] != q {
					i++
				}
				val = attrs[vStart:i]
				if i < n {
					i++
				}
			} else {
				vStart := i
				for i < n && attrs[i] != ' ' && attrs[i] != '\t' && attrs[i] != '\r' && attrs[i] != '\n' {
					i++
				}
				val = attrs[vStart:i]
			}
		}
		if strings.EqualFold(key, name) {
			return val
		}
	}
	return ""
}

func isWebGIFCandidateURL(u *url.URL) bool {
	lowerPath := strings.ToLower(u.Path)
	if strings.HasSuffix(lowerPath, ".gif") {
		return true
	}
	lowerURI := strings.ToLower(u.RequestURI())
	for _, hint := range []string{".gif", "fmt=gif", "format=gif", "type=gif", "mmbiz_gif", "image/gif"} {
		if strings.Contains(lowerURI, hint) {
			return true
		}
	}
	switch strings.ToLower(path.Ext(lowerPath)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".svg", ".ico", ".bmp", ".tif", ".tiff", ".avif", ".heic", ".heif", ".jfif":
		return false
	default:
		// Extensionless endpoints (CDNs, attachment proxies) may serve GIF89a;
		// FetchAnimatedGIF checks Content-Type and peeks only the first 6 bytes.
		return true
	}
}

// stripCDNTransformAfterGIF recovers the raw .gif URL when a CDN appends a resize/transcode
// suffix after .gif (such as Bilibili/OSS ".../abc.gif@300w.webp" or COS ".../abc.gif!thumb").
func stripCDNTransformAfterGIF(u *url.URL) string {
	lowerPath := strings.ToLower(u.Path)
	idx := strings.Index(lowerPath, ".gif")
	if idx < 0 {
		return ""
	}
	end := idx + 4
	if end >= len(u.Path) {
		return ""
	}
	sep := u.Path[end]
	if sep != '@' && sep != '!' {
		return ""
	}
	cp := *u
	cp.Path = u.Path[:end]
	cp.RawPath = ""
	return cp.String()
}

// FetchAnimatedGIF downloads a remote GIF candidate URL, aborting immediately if the server
// returns a non-GIF Content-Type or if the first 6 bytes are not GIF87a/GIF89a, and returns the
// raw GIF bytes only when the stream is a valid multi-frame animation within maxGIFFileBytes.
func FetchAnimatedGIF(ctx context.Context, client *http.Client, imgURL, fallbackURL, referer string) ([]byte, error) {
	if client == nil {
		return nil, errors.New("nil http client")
	}
	raw, err := fetchOneAnimatedGIF(ctx, client, imgURL, referer)
	if err == nil {
		return raw, nil
	}
	if fallbackURL != "" && fallbackURL != imgURL {
		if raw2, err2 := fetchOneAnimatedGIF(ctx, client, fallbackURL, referer); err2 == nil {
			return raw2, nil
		}
	}
	return nil, err
}

func fetchOneAnimatedGIF(ctx context.Context, client *http.Client, rawURL, referer string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", webGIFUserAgent)
	req.Header.Set("Accept", "image/gif,image/*;q=0.8,*/*;q=0.5")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("unexpected http status")
	}
	if ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type"))); ct != "" {
		if idx := strings.IndexByte(ct, ';'); idx >= 0 {
			ct = strings.TrimSpace(ct[:idx])
		}
		if ct != "image/gif" && ct != "application/octet-stream" && ct != "binary/octet-stream" {
			return nil, errors.New("non-gif content type")
		}
	}
	if resp.ContentLength > maxGIFFileBytes {
		return nil, errors.New("gif exceeds size limit")
	}

	var hdr [6]byte
	if _, err := io.ReadFull(resp.Body, hdr[:]); err != nil {
		return nil, err
	}
	if !winclip.IsGIFBytes(hdr[:]) {
		return nil, errors.New("not a gif stream")
	}
	rest, err := io.ReadAll(io.LimitReader(resp.Body, maxGIFFileBytes-int64(len(hdr))+1))
	if err != nil {
		return nil, err
	}
	if len(hdr)+len(rest) > maxGIFFileBytes {
		return nil, errors.New("gif exceeds size limit")
	}
	raw := make([]byte, len(hdr)+len(rest))
	copy(raw, hdr[:])
	copy(raw[len(hdr):], rest)

	g, err := imgio.OpenGIF(raw)
	if err != nil {
		return nil, err
	}
	frames := g.Frames
	g.Close()
	if frames <= 1 {
		return nil, errors.New("static single-frame gif")
	}
	return raw, nil
}
