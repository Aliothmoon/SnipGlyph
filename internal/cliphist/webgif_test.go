package cliphist

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/winclip"
)

func sampleSingleFrameGIF(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.RGBA{255, 0, 0, 255}}
	f := image.NewPaletted(image.Rect(0, 0, 16, 16), pal)
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{
		Image: []*image.Paletted{f},
		Delay: []int{0},
	}); err != nil {
		t.Fatalf("encode 1-frame gif: %v", err)
	}
	return buf.Bytes()
}

func TestExtractWebGIFCandidateURL(t *testing.T) {
	cases := []struct {
		name         string
		html         string
		wantOK       bool
		wantURL      string
		wantFallback string
		wantReferer  string
	}{
		{
			name: "chrome copy gif with escaped query",
			html: "Version:0.9\r\nSourceURL:https://discord.com/channels/1/2\r\n<html><body><!--StartFragment--><img data-src=\"https://ignored.example/x.png\" src=\"https://cdn.discordapp.com/attachments/1/2/cat.gif?ex=1&amp;is=2\" alt=\"cat\"/><!--EndFragment--></body></html>",
			wantOK:       true,
			wantURL:      "https://cdn.discordapp.com/attachments/1/2/cat.gif?ex=1&is=2",
			wantReferer:  "https://discord.com/channels/1/2",
		},
		{
			name: "relative gif resolved against SourceURL",
			html: "Version:0.9\r\nSourceURL:https://example.com/posts/42\r\n<!--StartFragment--><img src=\"/media/dance.gif\"><!--EndFragment-->",
			wantOK:      true,
			wantURL:     "https://example.com/media/dance.gif",
			wantReferer: "https://example.com/posts/42",
		},
		{
			name: "protocol-relative gif",
			html: "Version:0.9\r\nSourceURL:https://www.bilibili.com/opus/123\r\n<!--StartFragment--><img src=\"//i0.hdslb.com/bfs/new_dyn/demo.gif@300w.webp\"><!--EndFragment-->",
			wantOK:       true,
			wantURL:      "https://i0.hdslb.com/bfs/new_dyn/demo.gif@300w.webp",
			wantFallback: "https://i0.hdslb.com/bfs/new_dyn/demo.gif",
			wantReferer:  "https://www.bilibili.com/opus/123",
		},
		{
			name: "wechat mmbiz_gif without .gif ext",
			html: "<!--StartFragment--><img src='https://mmbiz.qpic.cn/mmbiz_gif/abc/640?wx_fmt=gif'><!--EndFragment-->",
			wantOK:  true,
			wantURL: "https://mmbiz.qpic.cn/mmbiz_gif/abc/640?wx_fmt=gif",
		},
		{
			name: "extensionless endpoint allowed for header sniff",
			html: "<!--StartFragment--><img src=\"https://github.com/user-attachments/assets/abc-123\"><!--EndFragment-->",
			wantOK:  true,
			wantURL: "https://github.com/user-attachments/assets/abc-123",
		},
		{
			name:    "tieba jpg url allowed for 32-byte range sniff",
			html:    "<!--StartFragment--><img src=\"https://tiebapic.baidu.com/forum/pic/item/abc.jpg?tbpicau=1\"/><!--EndFragment-->",
			wantOK:  true,
			wantURL: "https://tiebapic.baidu.com/forum/pic/item/abc.jpg?tbpicau=1",
		},
		{
			name:   "svg skipped without network",
			html:   "<!--StartFragment--><img src=\"https://cdn.example.com/icon.svg\"><!--EndFragment-->",
			wantOK: false,
		},
		{
			name:   "ico skipped without network",
			html:   "<!--StartFragment--><img src=\"https://cdn.example.com/favicon.ico\"><!--EndFragment-->",
			wantOK: false,
		},
		{
			name:   "multiple images skipped",
			html:   "<!--StartFragment--><img src=\"https://a.example/1.gif\"><img src=\"https://a.example/2.gif\"><!--EndFragment-->",
			wantOK: false,
		},
		{
			name:   "blob and data URIs skipped",
			html:   "<!--StartFragment--><img src=\"blob:https://example.com/1234\"><!--EndFragment-->",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, fb, ref, ok := ExtractWebGIFCandidateURL([]byte(tc.html))
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (url=%q fb=%q)", ok, tc.wantOK, u, fb)
			}
			if !tc.wantOK {
				return
			}
			if u != tc.wantURL || fb != tc.wantFallback || ref != tc.wantReferer {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)", u, fb, ref, tc.wantURL, tc.wantFallback, tc.wantReferer)
			}
		})
	}
}

func TestFetchAnimatedGIF(t *testing.T) {
	animGIF := sampleAnimatedGIF(t)
	staticGIF := sampleSingleFrameGIF(t)
	var seenReferer string
	var jpgProbeRanges []string
	var pngBodyRequests int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenReferer = r.Header.Get("Referer")
		switch r.URL.Path {
		case "/anim.gif":
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(animGIF)
		case "/tieba-disguised.jpg":
			jpgProbeRanges = append(jpgProbeRanges, r.Header.Get("Range"))
			w.Header().Set("Content-Type", "image/gif")
			if r.Header.Get("Range") == "bytes=0-31" {
				w.Header().Set("Content-Range", "bytes 0-31/2048")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(animGIF[:min(32, len(animGIF))])
				return
			}
			_, _ = w.Write(animGIF)
		case "/real-photo.png":
			pngBodyRequests++
			w.Header().Set("Content-Type", "image/png")
			if r.Header.Get("Range") == "bytes=0-31" {
				w.Header().Set("Content-Range", "bytes 0-31/5000000")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n012345678901234567890123"))
				return
			}
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfull-body-should-not-be-fetched"))
		case "/anim.gif@300w.webp":
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write([]byte("RIFF\x00\x00\x00\x00WEBP"))
		case "/static.gif":
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(staticGIF)
		case "/actually-png":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfake"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Animated GIF succeeds and passes Referer header.
	got, err := FetchAnimatedGIF(ctx, srv.Client(), srv.URL+"/anim.gif", "", "https://example.com/post")
	if err != nil {
		t.Fatalf("FetchAnimatedGIF anim: %v", err)
	}
	if !bytes.Equal(got, animGIF) {
		t.Fatalf("fetched bytes mismatch: got %d, want %d", len(got), len(animGIF))
	}
	if seenReferer != "https://example.com/post" {
		t.Fatalf("Referer = %q, want https://example.com/post", seenReferer)
	}

	// 2. Tieba-style .jpg URL serving GIF89a probes 32 bytes via Range then fetches full GIF.
	gotTieba, err := FetchAnimatedGIF(ctx, srv.Client(), srv.URL+"/tieba-disguised.jpg", "", "")
	if err != nil || !bytes.Equal(gotTieba, animGIF) {
		t.Fatalf("disguised .jpg GIF failed: err=%v len=%d", err, len(gotTieba))
	}
	if len(jpgProbeRanges) != 2 || jpgProbeRanges[0] != "bytes=0-31" || jpgProbeRanges[1] != "" {
		t.Fatalf("unexpected Range sequence for .jpg GIF: %v", jpgProbeRanges)
	}

	// 3. Static .png stops after 1 32-byte Range probe (never fetches full body).
	if _, err := FetchAnimatedGIF(ctx, srv.Client(), srv.URL+"/real-photo.png", "", ""); err == nil {
		t.Fatalf("expected static .png to be rejected")
	}
	if pngBodyRequests != 1 {
		t.Fatalf("static .png issued %d requests, want 1 (probe only)", pngBodyRequests)
	}

	// 4. CDN webp transform falls back cleanly to original .gif URL.
	got2, err := FetchAnimatedGIF(ctx, srv.Client(), srv.URL+"/anim.gif@300w.webp", srv.URL+"/anim.gif", "")
	if err != nil || !bytes.Equal(got2, animGIF) {
		t.Fatalf("CDN fallback failed: err=%v len=%d", err, len(got2))
	}

	// 5. Single-frame static GIF is rejected (no false animation upgrade).
	if _, err := FetchAnimatedGIF(ctx, srv.Client(), srv.URL+"/static.gif", "", ""); err == nil {
		t.Fatalf("expected single-frame GIF to be rejected")
	}

	// 6. Non-GIF magic bytes rejected after 6-byte peek.
	if _, err := FetchAnimatedGIF(ctx, srv.Client(), srv.URL+"/actually-png", "", ""); err == nil {
		t.Fatalf("expected non-GIF payload to be rejected")
	}
}

func TestStoreUpgradeToGIFAndDeduplicate(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "clip.db"), 100)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	animGIF := sampleAnimatedGIF(t)
	firstFrame, err := imgio.Decode(animGIF)
	if err != nil {
		t.Fatalf("Decode first frame: %v", err)
	}
	staticPNG, err := imgio.EncodePNG(firstFrame, imgio.Fast)
	if err != nil {
		t.Fatalf("EncodePNG: %v", err)
	}

	// Simulate initial browser copy recorded as static PNG + CF_HTML.
	snap := Snapshot{
		PNG:    staticPNG,
		HTML:   []byte("<!--StartFragment--><img src=\"https://example.com/cat.gif\"><!--EndFragment-->"),
		Source: "chrome.exe",
	}
	it, err := snap.Item()
	if err != nil {
		t.Fatalf("snap.Item: %v", err)
	}
	id1, err := st.Record(ctx, it)
	if err != nil {
		t.Fatalf("Record 1: %v", err)
	}
	if err := st.UpdateOCRText(ctx, id1, "cat caption"); err != nil {
		t.Fatalf("UpdateOCRText: %v", err)
	}

	// Upgrade in-place to animated GIF: preserves OCR text and marks Animated=true.
	finalID, err := st.UpgradeToGIF(ctx, id1, animGIF)
	if err != nil || finalID != id1 {
		t.Fatalf("UpgradeToGIF = (%d, %v), want (%d, nil)", finalID, err, id1)
	}
	got, err := st.Get(ctx, id1)
	if err != nil {
		t.Fatalf("Get upgraded: %v", err)
	}
	if !winclip.IsGIFBytes(got.PNG) || !bytes.Equal(got.PNG, animGIF) {
		t.Fatalf("upgraded item does not hold raw GIF bytes")
	}
	if got.Text != "cat caption" {
		t.Fatalf("OCR text lost during upgrade: got %q", got.Text)
	}
	sums, err := st.List(ctx, DefaultTab, "", 10)
	if err != nil || len(sums) != 1 || !sums[0].Animated {
		t.Fatalf("List after upgrade = %+v, err=%v", sums, err)
	}

	// Copying the same GIF again from browser creates a transient static row, then UpgradeToGIF
	// deduplicates it cleanly back into id1 instead of leaving two identical GIF rows.
	id2, err := st.Record(ctx, it)
	if err != nil || id2 == id1 {
		t.Fatalf("Record 2 = (%d, %v), expected distinct static row", id2, err)
	}
	mergedID, err := st.UpgradeToGIF(ctx, id2, animGIF)
	if err != nil || mergedID != id1 {
		t.Fatalf("deduplicated UpgradeToGIF = (%d, %v), want (%d, nil)", mergedID, err, id1)
	}
	sums2, err := st.List(ctx, DefaultTab, "", 10)
	if err != nil || len(sums2) != 1 || sums2[0].ID != id1 || !sums2[0].Animated {
		t.Fatalf("List after dedup = %+v, err=%v", sums2, err)
	}
}
