//go:build windows

package ui

import (
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"SnipGlyph/internal/winapi"
)

func TestIconCacheKeysShellItemsByPath(t *testing.T) {
	const p = `shell:AppsFolder\Microsoft.WindowsNotepad_8wekyb3d8bbwe!App`
	key, byExt := iconCacheKeyDPI(p, false, false)
	if byExt || key != `path:shell:appsfolder\microsoft.windowsnotepad_8wekyb3d8bbwe!app` {
		t.Fatalf("key %q byExt %v; want the item's own path key", key, byExt)
	}
}

// TestStoreAppIcon takes a Store app's logo from the shell, as the launcher does for
// shell:AppsFolder items. It needs an installed Store app: Notepad on Windows 11, else Calculator.
func TestStoreAppIcon(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if hr, _, _ := winapi.CoInitializeEx.Call(0, 2); int32(hr) >= 0 {
		defer winapi.CoUninitialize.Call()
	}
	var path string
	var pix []byte
	var w, h int
	for _, aumid := range []string{"Microsoft.WindowsNotepad_8wekyb3d8bbwe!App", "Microsoft.WindowsCalculator_8wekyb3d8bbwe!App"} {
		path = `shell:AppsFolder\` + aumid
		if pix, w, h = shellItemIconBGRA(path, 96); pix != nil {
			break
		}
	}
	if pix == nil {
		t.Skip("no Store app found")
	}
	var opaque, partial, overAlpha int
	for i := 0; i < len(pix); i += 4 {
		a := pix[i+3]
		switch {
		case a == 255:
			opaque++
		case a > 0:
			partial++
		}
		if max(pix[i], pix[i+1], pix[i+2]) > a {
			overAlpha++
		}
	}
	// The shell gives straight alpha: semi-transparent edge pixels carry full color.
	t.Logf("%s: %dx%d, %d opaque, %d partly transparent, %d with a channel above alpha", path, w, h, opaque, partial, overAlpha)
	if opaque == 0 {
		t.Fatal("icon has no opaque pixel")
	}
	if dir := os.Getenv("SNAP_DIR"); dir != "" {
		f, err := os.Create(filepath.Join(dir, "store_app_icon.png"))
		if err == nil {
			_ = png.Encode(f, bgraToNRGBA(pix, w, h))
			_ = f.Close()
		}
	}
}
