//go:build windows

package hook

import (
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

var procAssocQueryStringW = winapi.Shlwapi.NewProc("AssocQueryStringW")

const (
	assocfInitIgnoreUnknown = 0x400
	assocstrFriendlyAppName = 4
)

// ImageAssociation is how Windows opens one image format for the current user.
type ImageAssociation struct {
	Ext        string // ".png"
	Associated bool   // SnipGlyph is registered for it, so "Open with" and Default apps offer it
	IsDefault  bool   // SnipGlyph is what opens it now
	DefaultApp string // the program that opens it now; "" when there is none
}

func normExt(raw string) string {
	ext := strings.ToLower(strings.TrimSpace(raw))
	if ext != "" && !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return ext
}

// AssociatedImageExtensions lists the extensions SnipGlyph is registered for, lower case.
func AssociatedImageExtensions() []string {
	k, err := registry.OpenKey(registry.CURRENT_USER, viewerCapSubKey+`\FileAssociations`, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	names, _ := k.ReadValueNames(-1)
	out := make([]string, 0, len(names))
	for _, n := range names {
		if ext := normExt(n); ext != "" {
			out = append(out, ext)
		}
	}
	return out
}

// QueryImageAssociations reports, for each extension, whether SnipGlyph is registered for it
// and which program opens it now.
func QueryImageAssociations(exts []string) []ImageAssociation {
	assoc := map[string]bool{}
	if IsImageViewerRegistered() {
		for _, e := range AssociatedImageExtensions() {
			assoc[e] = true
		}
	}
	out := make([]ImageAssociation, len(exts))
	for i, raw := range exts {
		ext := normExt(raw)
		out[i] = ImageAssociation{Ext: ext, Associated: assoc[ext]}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if hr, _, _ := winapi.CoInitializeEx.Call(0, 2); int32(hr) >= 0 { // COINIT_APARTMENTTHREADED
			defer winapi.CoUninitialize.Call()
		}
		var reg uintptr
		r1, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidAppAssocReg)), 0, 1, // CLSCTX_INPROC_SERVER
			uintptr(unsafe.Pointer(&iidAppAssocReg)), uintptr(unsafe.Pointer(&reg)))
		if com.HRESULT(r1).Failed() {
			reg = 0
		}
		if reg != 0 {
			defer com.Call(unsafe.Add(unsafe.Pointer(nil), reg), 2)
		}
		for i := range out {
			wExt, err := windows.UTF16PtrFromString(out[i].Ext)
			if err != nil {
				continue
			}
			if reg != 0 {
				var prog *uint16
				// IApplicationAssociationRegistration::QueryCurrentDefault (slot 3), AT_FILEEXTENSION, AL_EFFECTIVE.
				hr := com.CallHR(unsafe.Add(unsafe.Pointer(nil), reg), 3, uintptr(unsafe.Pointer(wExt)), 0, 2, uintptr(unsafe.Pointer(&prog)))
				if !hr.Failed() && prog != nil {
					id := windows.UTF16PtrToString(prog)
					windows.CoTaskMemFree(unsafe.Pointer(prog))
					out[i].IsDefault = strings.HasPrefix(strings.ToLower(id), "snipglyph.image.")
				}
			}
			out[i].DefaultApp = assocFriendlyAppName(wExt)
			if out[i].IsDefault {
				out[i].DefaultApp = "SnipGlyph"
			}
		}
	}()
	<-done
	return out
}

// assocFriendlyAppName is the display name of the program that opens ext, or "".
func assocFriendlyAppName(ext *uint16) string {
	buf := make([]uint16, 260)
	n := uint32(len(buf))
	hr, _, _ := procAssocQueryStringW.Call(assocfInitIgnoreUnknown, assocstrFriendlyAppName,
		uintptr(unsafe.Pointer(ext)), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if int32(hr) < 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

// SetImageAssociations registers SnipGlyph for the extensions (on) or takes it off them; with
// no extension left, the whole viewer registration goes too.
func SetImageAssociations(exePath string, exts []string, on bool) error {
	if on {
		return RegisterImageViewerAssociations(exePath, exts)
	}
	capKey, capErr := registry.OpenKey(registry.CURRENT_USER, viewerCapSubKey+`\FileAssociations`, registry.SET_VALUE)
	suppKey, suppErr := registry.OpenKey(registry.CURRENT_USER, viewerAppExeSubKey+`\SupportedTypes`, registry.SET_VALUE)
	for _, raw := range exts {
		ext := normExt(raw)
		if ext == "" {
			continue
		}
		progID := ViewerProgID(ext)
		if owk, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes\`+ext+`\OpenWithProgids`, registry.SET_VALUE); err == nil {
			_ = owk.DeleteValue(progID)
			owk.Close()
		}
		deleteRegistryTree(registry.CURRENT_USER, `Software\Classes\`+progID)
		if capErr == nil {
			_ = capKey.DeleteValue(ext)
		}
		if suppErr == nil {
			_ = suppKey.DeleteValue(ext)
		}
	}
	if capErr == nil {
		capKey.Close()
	}
	if suppErr == nil {
		suppKey.Close()
	}
	if len(AssociatedImageExtensions()) == 0 {
		return UnregisterImageViewerAssociations(nil)
	}
	notifyShellAssocChanged()
	return nil
}
