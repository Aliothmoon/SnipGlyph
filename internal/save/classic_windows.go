//go:build windows

package save

import (
	"fmt"
	"image"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/shellexec"
	"SnipGlyph/internal/winapi"
	"golang.org/x/sys/windows"
)

var (
	comdlg32            = windows.NewLazySystemDLL("comdlg32.dll")
	procGetSaveFileName = comdlg32.NewProc("GetSaveFileNameW")
	procGetOpenFileName = comdlg32.NewProc("GetOpenFileNameW")
)

type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        unsafe.Pointer
	dwReserved        uint32
	flagsEx           uint32
}

// ShowOpenFileDialog opens the native Windows GetOpenFileNameW file picker.
func ShowOpenFileDialog(initialDir, title, filterLabel, filterPattern string) (string, bool, error) {
	buf := make([]uint16, 4096)
	if filterLabel == "" {
		filterLabel = i18n.Tr("所有文件 (*.*)")
		filterPattern = "*.*"
	}
	var filter []uint16
	for _, p := range []string{filterLabel, filterPattern, i18n.Tr("所有文件 (*.*)"), "*.*"} {
		u, _ := windows.UTF16FromString(p)
		filter = append(filter, u...)
	}
	filter = append(filter, 0)
	var dirPtr *uint16
	if initialDir != "" {
		dirPtr, _ = windows.UTF16PtrFromString(initialDir)
	}
	if title == "" {
		title = i18n.Tr("选择文件")
	}
	titlePtr, _ := windows.UTF16PtrFromString(title)
	const ofnFileMustExist = 0x00001000
	const ofnPathMustExist = 0x00000800
	const ofnNoChangeDir = 0x00000008
	ofn := openFileNameW{
		lStructSize:     uint32(unsafe.Sizeof(openFileNameW{})),
		lpstrFilter:     &filter[0],
		nFilterIndex:    1,
		lpstrFile:       &buf[0],
		nMaxFile:        uint32(len(buf)),
		lpstrInitialDir: dirPtr,
		lpstrTitle:      titlePtr,
		flags:           ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir,
	}
	r, _, _ := procGetOpenFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return "", false, nil
	}
	return syscall.UTF16ToString(buf), true, nil
}

// ShowClassicSaveDialog opens the native Windows GetSaveFileNameW file picker.
func ShowClassicSaveDialog(initialDir, defaultFile string) (string, bool, error) {
	return ShowMediaSaveDialog(0, initialDir, defaultFile, i18n.Tr("保存图像"), "png", i18n.Tr("PNG 图像 (*.png)"), "*.png", i18n.Tr("JPEG 图像 (*.jpg;*.jpeg)"), "*.jpg;*.jpeg", i18n.Tr("WebP 图像 (*.webp)"), "*.webp", i18n.Tr("TIFF 无损图像 (*.tif;*.tiff)"), "*.tif;*.tiff", i18n.Tr("BMP 位图 (*.bmp)"), "*.bmp", i18n.Tr("PDF 文档 (*.pdf)"), "*.pdf", i18n.Tr("所有文件 (*.*)"), "*.*")
}

// ShowMediaSaveDialog opens GetSaveFileNameW with explicit owner HWND, custom title,
// default extension, and alternating (label, pattern) filter pairs.
func ShowMediaSaveDialog(hwndOwner uintptr, initialDir, defaultFile, title, defaultExt string, filterParts ...string) (string, bool, error) {
	buf := make([]uint16, 4096)
	if defaultFile != "" {
		u16, _ := windows.UTF16FromString(defaultFile)
		copy(buf, u16)
	}
	if len(filterParts) < 2 {
		filterParts = []string{i18n.Tr("所有文件 (*.*)"), "*.*"}
	}
	var filter []uint16
	for _, p := range filterParts {
		u, _ := windows.UTF16FromString(p)
		filter = append(filter, u...)
	}
	filter = append(filter, 0)

	var dirPtr *uint16
	if initialDir != "" {
		dirPtr, _ = windows.UTF16PtrFromString(initialDir)
	}
	if title == "" {
		title = i18n.Tr("保存文件")
	}
	titlePtr, _ := windows.UTF16PtrFromString(title)
	var defExtPtr *uint16
	defaultExt = strings.TrimPrefix(strings.TrimSpace(defaultExt), ".")
	if defaultExt != "" {
		defExtPtr, _ = windows.UTF16PtrFromString(defaultExt)
	}

	const ofnOverwritePrompt = 0x00000002
	const ofnPathMustExist = 0x00000800
	const ofnNoChangeDir = 0x00000008

	ofn := openFileNameW{
		lStructSize:     uint32(unsafe.Sizeof(openFileNameW{})),
		hwndOwner:       hwndOwner,
		lpstrFilter:     &filter[0],
		nFilterIndex:    1,
		lpstrFile:       &buf[0],
		nMaxFile:        uint32(len(buf)),
		lpstrInitialDir: dirPtr,
		lpstrTitle:      titlePtr,
		flags:           ofnOverwritePrompt | ofnPathMustExist | ofnNoChangeDir,
		lpstrDefExt:     defExtPtr,
	}
	r, _, _ := procGetSaveFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return "", false, nil
	}
	return syscall.UTF16ToString(buf), true, nil
}

// ParseFileURL parses a pasted `file://...` URI into (dir, filename, ok).
func ParseFileURL(raw string) (dir, file string, ok bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(s), "file://") {
		return "", "", false
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", "", false
	}
	p := u.Path
	// Strip leading slash on Windows drive paths like /C:/Users/...
	if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	p = filepath.FromSlash(p)
	if p == "" {
		return "", "", false
	}
	return filepath.Dir(p), filepath.Base(p), true
}

// PrintImage prints img via Windows Shell print verb using a temporary PNG file (`Ctrl+P`).
func PrintImage(img *image.NRGBA) error {
	if img == nil {
		return fmt.Errorf("nil image")
	}
	data, err := Encode(img, FormatPNG, EncodeOptions{Quality: 100})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "snipglyph-print-*.png")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	_ = tmp.Close()

	verb, _ := windows.UTF16PtrFromString("print")
	file, _ := windows.UTF16PtrFromString(tmpPath)
	r, _, _ := winapi.ShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0, 1)
	if r <= 32 {
		// Fallback: open with default Photos/viewer app.
		openVerb, _ := windows.UTF16PtrFromString("open")
		winapi.ShellExecuteW.
			Call(0, uintptr(unsafe.Pointer(openVerb)), uintptr(unsafe.Pointer(file)), 0, 0, 1)
	}
	return nil
}

// RevealInExplorer opens File Explorer selecting path.
func RevealInExplorer(path string) {
	if path == "" {
		return
	}
	shellexec.Start("explorer.exe", `/select,"`+filepath.Clean(path)+`"`, "")
}
