package cliphist

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/winclip"
)

// Registered formats, looked up once.
var (
	cfHTML          = winclip.RegisterFormat("HTML Format")
	cfRTF           = winclip.RegisterFormat("Rich Text Format")
	cfPNG           = winclip.RegisterFormat("PNG")
	cfGIF           = winclip.RegisterFormat("GIF")
	cfMimeGIF       = winclip.RegisterFormat("image/gif")
	cfDropEffect    = winclip.RegisterFormat("Preferred DropEffect")
	cfExclude       = winclip.RegisterFormat("ExcludeClipboardContentFromMonitorProcessing")
	cfViewerIgnore  = winclip.RegisterFormat("Clipboard Viewer Ignore")
	cfCanInclude    = winclip.RegisterFormat("CanIncludeInClipboardHistory")
	procGetWindowTP = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindowThreadProcessId")
)

// Read takes a snapshot of the clipboard. Pictures are only read when
// there is no text, so a copy from Excel does not drag a bitmap along.
func Read(ctx context.Context) (Snapshot, error) {
	c, err := winclip.Open(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	defer c.Close()
	has := map[uint32]bool{}
	for _, f := range c.Formats() {
		has[f] = true
	}
	var s Snapshot
	if has[cfExclude] || has[cfViewerIgnore] {
		s.Private = true
	} else if has[cfCanInclude] {
		if v, _ := c.Data(cfCanInclude); len(v) >= 4 && binary.LittleEndian.Uint32(v) == 0 {
			s.Private = true
		}
	}
	if s.Private {
		return s, nil
	}
	s.Source = ownerProgram(c.Owner())
	if has[winclip.CFUnicodeText] {
		if s.Text, err = c.Text(); err != nil {
			return s, err
		}
	}
	if has[cfHTML] {
		s.HTML, _ = c.Data(cfHTML)
	}
	if has[cfRTF] {
		s.RTF, _ = c.Data(cfRTF)
	}
	if has[winclip.CFHDrop] {
		if data, _ := c.Data(winclip.CFHDrop); data != nil {
			s.Files, _ = winclip.DecodeDrop(data)
		}
	}
	if s.Text == "" {
		switch {
		case cfGIF != 0 && has[cfGIF]:
			s.GIF, _ = c.Data(cfGIF)
		case cfMimeGIF != 0 && has[cfMimeGIF]:
			s.GIF, _ = c.Data(cfMimeGIF)
		}
		if !winclip.IsGIFBytes(s.GIF) {
			s.GIF = nil
		}
		switch {
		case has[cfPNG]:
			s.PNG, err = c.Data(cfPNG)
		case has[winclip.CFDIBV5]:
			s.DIB, err = c.Data(winclip.CFDIBV5)
		case has[winclip.CFDIB]:
			s.DIB, err = c.Data(winclip.CFDIB)
		}
		// Chat/pin apps (WeChat, QQ, Telegram, Feishu, SnipGlyph Dynamic Pin) place CF_HDROP
		// pointing to a .gif file—often alongside a 1-frame static preview bitmap or inside a temp folder.
		// Capture the complete animated GIF bytes so history preserves animation and survives temp cleanup.
		if len(s.GIF) == 0 && len(s.Files) == 1 && strings.EqualFold(filepath.Ext(s.Files[0]), ".gif") {
			hasBitmap := len(s.PNG) > 0 || len(s.DIB) > 0
			fromNonExplorerApp := s.Source != "" && !strings.EqualFold(s.Source, "explorer.exe")
			if hasBitmap || fromNonExplorerApp || isTempClipFilePath(s.Files[0]) {
				if raw := readGIFFileLimited(s.Files[0], maxGIFFileBytes); len(raw) > 0 {
					s.GIF = raw
				}
			}
		}
		if len(s.GIF) == 0 && len(s.HTML) > 0 {
			if raw := extractInlineDataURIGIF(s.HTML); len(raw) > 0 {
				s.GIF = raw
			}
		}
	}
	return s, err
}

func isTempClipFilePath(p string) bool {
	clean := strings.ToLower(filepath.Clean(p))
	tmp := strings.ToLower(filepath.Clean(os.TempDir()))
	if tmp != "" && strings.HasPrefix(clean, tmp) {
		return true
	}
	return strings.Contains(clean, `\temp\`) || strings.Contains(clean, `\imagetemp\`) || strings.Contains(clean, `\customemotionstemp\`)
}

func extractInlineDataURIGIF(htmlBytes []byte) []byte {
	const marker = "data:image/gif;base64,"
	lower := strings.ToLower(string(htmlBytes))
	idx := strings.Index(lower, marker)
	if idx < 0 {
		return nil
	}
	rest := string(htmlBytes)[idx+len(marker):]
	end := strings.IndexAny(rest, "\"' >\r\n\t")
	if end > 0 {
		rest = rest[:end]
	}
	if len(rest) == 0 || len(rest) > maxGIFFileBytes*2 {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	if err != nil || !winclip.IsGIFBytes(raw) {
		return nil
	}
	return raw
}

// ownerProgram names the executable that owns the clipboard window.
func ownerProgram(hwnd windows.HWND) string {
	if hwnd == 0 {
		return ""
	}
	var pid uint32
	procGetWindowTP.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:n]))
}

// Formats returns the clipboard formats that put it back. Plain leaves out
// HTML and RTF (and converts file copies to plain path text).
func Formats(it Item, plain bool) ([]winclip.Item, error) {
	var out []winclip.Item
	add := func(f uint32, data []byte) {
		if len(data) > 0 && f != 0 {
			out = append(out, winclip.Item{Format: f, Data: data})
		}
	}
	switch it.Kind {
	case Text:
		add(winclip.CFUnicodeText, winclip.UTF16(it.Text))
		if !plain {
			add(cfHTML, it.HTML)
			add(cfRTF, it.RTF)
		}
	case Image:
		if winclip.IsGIFBytes(it.PNG) {
			gifItems, err := winclip.GIFClipboardItems(it.PNG, "")
			if err != nil {
				return nil, err
			}
			out = append(out, gifItems...)
			if !plain {
				add(cfHTML, it.HTML)
			}
			return out, nil
		}
		img, err := png.Decode(bytes.NewReader(it.PNG))
		if err != nil {
			return nil, err
		}
		// PNG for programs that understand transparency; CF_DIB for the
		// rest, from which Windows also makes the other bitmap formats.
		add(cfPNG, it.PNG)
		add(winclip.CFDIB, winclip.EncodeDIB(img))
		if !plain {
			add(cfHTML, it.HTML)
		}
	case Files:
		paths := it.Paths()
		if plain {
			add(winclip.CFUnicodeText, winclip.UTF16(strings.Join(paths, "\r\n")))
			return out, nil
		}
		if len(paths) == 1 && strings.EqualFold(filepath.Ext(paths[0]), ".gif") {
			if raw := readGIFFileLimited(paths[0], maxGIFFileBytes); len(raw) > 0 {
				if gifItems, err := winclip.GIFClipboardItems(raw, paths[0]); err == nil {
					return gifItems, nil
				}
			}
		}
		add(winclip.CFHDrop, winclip.EncodeDrop(paths))
		add(cfDropEffect, []byte{1, 0, 0, 0}) // DROPEFFECT_COPY
	}
	return out, nil
}
