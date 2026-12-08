//go:build windows

package hook

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

const (
	viewerAppRegName     = "SnipGlyph"
	viewerCapSubKey      = `Software\SnipGlyph\Capabilities`
	viewerAppExeSubKey   = `Software\Classes\Applications\snipglyph.exe`
	viewerImgCtxSubKey   = `Software\Classes\SystemFileAssociations\image\shell\SnipGlyphView`
	registeredAppsSubKey = `Software\RegisteredApplications`

	shcneAssocChanged = 0x08000000
	shcnfIDList       = 0x0000
)

// Exact CLSID/IID for IApplicationAssociationRegistration verified against shobjidl.h.
var (
	clsidAppAssocReg = com.GUID{Data1: 0x591209c7, Data2: 0x767b, Data3: 0x42b2, Data4: [8]byte{0x9f, 0xba, 0x44, 0xee, 0x46, 0x15, 0xf2, 0xc7}}
	iidAppAssocReg   = com.GUID{Data1: 0x4e530b0a, Data2: 0xe611, Data3: 0x4c77, Data4: [8]byte{0xa3, 0xac, 0x90, 0x31, 0xd0, 0x22, 0x28, 0x1b}}
)

// ViewerProgID returns the canonical per-extension ProgID (e.g. ".png" -> "SnipGlyph.Image.png").
func ViewerProgID(ext string) string {
	clean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if clean == "" {
		return "SnipGlyph.Image"
	}
	return "SnipGlyph.Image." + clean
}

// BuildViewerCommand builds an injection-safe command line `"<absExe>" --view "%1"` for HKCU file associations.
func BuildViewerCommand(exePath string) (string, error) {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return "", fmt.Errorf("empty exe path")
	}
	absExe, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(absExe, "\"\x00\r\n") {
		return "", fmt.Errorf("invalid executable path characters")
	}
	return fmt.Sprintf(`"%s" --view "%%1"`, absExe), nil
}

// RegisterImageViewerAssociations registers SnipGlyph as a Windows 10/11 Default Photo Viewer candidate
// strictly under HKCU (zero UAC admin elevation required; never tampers with protected UserChoice/UCPD):
//   1. HKCU\Software\Classes\SnipGlyph.Image.<ext> (ProgID + DefaultIcon + shell\open\command)
//   2. HKCU\Software\Classes\Applications\snipglyph.exe (Open With candidate + SupportedTypes)
//   3. HKCU\Software\SnipGlyph\Capabilities\FileAssociations + HKCU\Software\RegisteredApplications\SnipGlyph
//   4. HKCU\Software\Classes\.<ext>\OpenWithProgids
//   5. HKCU\Software\Classes\SystemFileAssociations\image\shell\SnipGlyphView (image-only Explorer context menu)
func RegisterImageViewerAssociations(exePath string, exts []string) error {
	cmd, err := BuildViewerCommand(exePath)
	if err != nil {
		return err
	}
	absExe, err := filepath.Abs(strings.TrimSpace(exePath))
	if err != nil {
		return err
	}
	iconVal := absExe + ",0"

	// 1. Register Applications\snipglyph.exe
	if k, _, err := registry.CreateKey(registry.CURRENT_USER, viewerAppExeSubKey, registry.SET_VALUE); err == nil {
		_ = k.SetStringValue("FriendlyAppName", "SnipGlyph")
		k.Close()
	}
	if k, _, err := registry.CreateKey(registry.CURRENT_USER, viewerAppExeSubKey+`\DefaultIcon`, registry.SET_VALUE); err == nil {
		_ = k.SetStringValue("", iconVal)
		k.Close()
	}
	if k, _, err := registry.CreateKey(registry.CURRENT_USER, viewerAppExeSubKey+`\shell\open\command`, registry.SET_VALUE); err == nil {
		_ = k.SetStringValue("", cmd)
		k.Close()
	}
	suppKey, _, err := registry.CreateKey(registry.CURRENT_USER, viewerAppExeSubKey+`\SupportedTypes`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer suppKey.Close()

	// 2. Register Capabilities + FileAssociations
	capKey, _, err := registry.CreateKey(registry.CURRENT_USER, viewerCapSubKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	_ = capKey.SetStringValue("ApplicationName", "SnipGlyph")
	_ = capKey.SetStringValue("ApplicationDescription", "GPU-accelerated image viewer and screenshot suite")
	capKey.Close()

	assocKey, _, err := registry.CreateKey(registry.CURRENT_USER, viewerCapSubKey+`\FileAssociations`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer assocKey.Close()

	for _, rawExt := range exts {
		ext := strings.ToLower(strings.TrimSpace(rawExt))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		progID := ViewerProgID(ext)
		label := strings.ToUpper(strings.TrimPrefix(ext, ".")) + " Image (SnipGlyph)"

		// ProgID root
		pk, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Classes\`+progID, registry.SET_VALUE)
		if err != nil {
			return err
		}
		_ = pk.SetStringValue("", label)
		_ = pk.SetStringValue("FriendlyTypeName", label)
		pk.Close()

		if ik, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Classes\`+progID+`\DefaultIcon`, registry.SET_VALUE); err == nil {
			_ = ik.SetStringValue("", iconVal)
			ik.Close()
		}
		if ck, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Classes\`+progID+`\shell\open\command`, registry.SET_VALUE); err == nil {
			_ = ck.SetStringValue("", cmd)
			ck.Close()
		}

		// Capabilities\FileAssociations & Applications\SupportedTypes & .ext\OpenWithProgids
		_ = assocKey.SetStringValue(ext, progID)
		_ = suppKey.SetStringValue(ext, "")
		if owk, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Classes\`+ext+`\OpenWithProgids`, registry.SET_VALUE); err == nil {
			_ = owk.SetBinaryValue(progID, []byte{})
			owk.Close()
		}
	}

	// 3. Point HKCU\Software\RegisteredApplications -> Capabilities (required by Win11 Default Apps!)
	if rk, _, err := registry.CreateKey(registry.CURRENT_USER, registeredAppsSubKey, registry.SET_VALUE); err == nil {
		_ = rk.SetStringValue(viewerAppRegName, viewerCapSubKey)
		rk.Close()
	} else {
		return err
	}

	// 4. Clean image-only Explorer right-click menu ("使用 SnipGlyph 看图")
	if ck, _, err := registry.CreateKey(registry.CURRENT_USER, viewerImgCtxSubKey, registry.SET_VALUE); err == nil {
		_ = ck.SetStringValue("", "使用 SnipGlyph 看图")
		_ = ck.SetStringValue("Icon", iconVal)
		ck.Close()
	}
	if ckc, _, err := registry.CreateKey(registry.CURRENT_USER, viewerImgCtxSubKey+`\command`, registry.SET_VALUE); err == nil {
		_ = ckc.SetStringValue("", cmd)
		ckc.Close()
	}

	notifyShellAssocChanged()
	return nil
}

// UnregisterImageViewerAssociations removes all HKCU image viewer registrations cleanly.
func UnregisterImageViewerAssociations(exts []string) error {
	if rk, err := registry.OpenKey(registry.CURRENT_USER, registeredAppsSubKey, registry.SET_VALUE); err == nil {
		_ = rk.DeleteValue(viewerAppRegName)
		rk.Close()
	}
	for _, rawExt := range exts {
		ext := strings.ToLower(strings.TrimSpace(rawExt))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		progID := ViewerProgID(ext)
		if owk, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes\`+ext+`\OpenWithProgids`, registry.SET_VALUE); err == nil {
			_ = owk.DeleteValue(progID)
			owk.Close()
		}
		deleteRegistryTree(registry.CURRENT_USER, `Software\Classes\`+progID)
	}
	deleteRegistryTree(registry.CURRENT_USER, viewerCapSubKey)
	deleteRegistryTree(registry.CURRENT_USER, viewerAppExeSubKey)
	deleteRegistryTree(registry.CURRENT_USER, viewerImgCtxSubKey)
	notifyShellAssocChanged()
	return nil
}

func deleteRegistryTree(root registry.Key, subKey string) {
	k, err := registry.OpenKey(root, subKey, registry.READ|registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return
	}
	subs, _ := k.ReadSubKeyNames(-1)
	k.Close()
	for _, s := range subs {
		deleteRegistryTree(root, subKey+`\`+s)
	}
	_ = registry.DeleteKey(root, subKey)
}

// IsImageViewerRegistered reports whether SnipGlyph is currently registered in HKCU RegisteredApplications.
func IsImageViewerRegistered() bool {
	rk, err := registry.OpenKey(registry.CURRENT_USER, registeredAppsSubKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer rk.Close()
	v, _, err := rk.GetStringValue(viewerAppRegName)
	return err == nil && strings.EqualFold(v, viewerCapSubKey)
}

// QueryDefaultAssociationCount queries Windows' IApplicationAssociationRegistration::QueryCurrentDefault
// to report how many of exts currently have SnipGlyph as the active default handler.
func QueryDefaultAssociationCount(exts []string) (owned int, total int) {
	total = len(exts)
	if total == 0 {
		return 0, 0
	}
	done := make(chan int, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		hr, _, _ := winapi.CoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
		if int32(hr) >= 0 {
			defer winapi.CoUninitialize.Call()
		}
		var regPtr uintptr
		r1, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidAppAssocReg)),
			0,
			1, // CLSCTX_INPROC_SERVER
			uintptr(unsafe.Pointer(&iidAppAssocReg)),
			uintptr(unsafe.Pointer(&regPtr)),
		)
		if com.HRESULT(r1).Failed() || regPtr == 0 {
			done <- 0
			return
		}
		defer com.Call(unsafe.Add(unsafe.Pointer(nil), regPtr), 2)

		count := 0
		for _, rawExt := range exts {
			ext := strings.ToLower(strings.TrimSpace(rawExt))
			if !strings.HasPrefix(ext, ".") {
				ext = "." + ext
			}
			wExt, err := windows.UTF16PtrFromString(ext)
			if err != nil {
				continue
			}
			var outStr *uint16
			// IApplicationAssociationRegistration::QueryCurrentDefault (slot 3):
			// (pszQuery, atQueryType=AT_FILEEXTENSION(0), alQueryLevel=AL_EFFECTIVE(2), ppszAssociation)
			qhr := com.CallHR(
				unsafe.Add(unsafe.Pointer(nil), regPtr), 3,
				uintptr(unsafe.Pointer(wExt)),
				0, // AT_FILEEXTENSION
				2, // AL_EFFECTIVE
				uintptr(unsafe.Pointer(&outStr)),
			)
			if !qhr.Failed() && outStr != nil {
				prog := windows.UTF16PtrToString(outStr)
				windows.CoTaskMemFree(unsafe.Pointer(outStr))
				if strings.HasPrefix(strings.ToLower(prog), "snipglyph.image.") {
					count++
				}
			}
		}
		done <- count
	}()
	return <-done, total
}

// OpenDefaultAppsSettings deep-links directly to SnipGlyph's file association page in Windows 11 Settings
// (falling back to the main Default Apps page on Windows 10).
func OpenDefaultAppsSettings() error {
	target := "ms-settings:defaultapps"
	_, _, build := windows.RtlGetNtVersionNumbers()
	if build >= 22000 {
		target = "ms-settings:defaultapps?registeredAppUser=" + viewerAppRegName
	}
	verb, _ := windows.UTF16PtrFromString("open")
	uri, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	r1, _, _ := winapi.ShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(uri)), 0, 0, 1)
	if r1 <= 32 {
		return fmt.Errorf("ShellExecuteW(%s) failed: %d", target, r1)
	}
	return nil
}

func notifyShellAssocChanged() {
	winapi.SHChangeNotify.Call(shcneAssocChanged, shcnfIDList, 0, 0)
}
