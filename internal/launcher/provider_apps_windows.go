//go:build windows

package launcher

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

var (
	procSHGetKnownFolderItem = winapi.Shell32.NewProc("SHGetKnownFolderItem")
	procCoTaskMemFree        = modShellOle32.NewProc("CoTaskMemFree")

	folderIDAppsFolder = windows.GUID{
		Data1: 0x1e87508d, Data2: 0x89c2, Data3: 0x42f0,
		Data4: [8]byte{0x8a, 0x7e, 0x64, 0x5a, 0x0f, 0x50, 0xca, 0x58},
	}
	iidIShellItem = windows.GUID{
		Data1: 0x43826d1e, Data2: 0xe718, Data3: 0x42ee,
		Data4: [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe},
	}
	bhidEnumItems = windows.GUID{
		Data1: 0x94f60519, Data2: 0x2850, Data3: 0x4924,
		Data4: [8]byte{0xaa, 0x5a, 0xd1, 0x5e, 0x84, 0x86, 0x80, 0x39},
	}
	iidIEnumShellItems = windows.GUID{
		Data1: 0x70629033, Data2: 0xe363, Data3: 0x4a28,
		Data4: [8]byte{0xa5, 0x67, 0x0d, 0xb7, 0x80, 0x06, 0xe6, 0xd7},
	}
)

type appEntry struct {
	key        string
	name       string
	subtitle   string
	aliases    []string
	target     string
	iconPath   string
	isURL      bool
	isSettings bool
}

// AppsProvider discovers Start Menu shortcuts, Desktop shortcuts, Registry App Paths,
// UWP / Microsoft Store apps (via FOLDERID_AppsFolder), and curated Windows 11 Settings pages,
// supporting Chinese Pinyin and CamelCase matching.
type AppsProvider struct {
	mu          sync.RWMutex
	entries     []appEntry
	loaded      bool
	lastRefresh time.Time
	refreshing  atomic.Bool
}

func NewAppsProvider() *AppsProvider {
	return &AppsProvider{}
}

func (p *AppsProvider) ID() string { return ProviderApps }

func (p *AppsProvider) StartAsync() {
	if p.refreshing.CompareAndSwap(false, true) {
		go func() {
			defer p.refreshing.Store(false)
			p.Refresh()
		}()
	}
}

// RefreshIfStale triggers an asynchronous app rescan when the cached list is older than maxAge.
func (p *AppsProvider) RefreshIfStale(maxAge time.Duration) {
	p.mu.RLock()
	last := p.lastRefresh
	p.mu.RUnlock()
	if !last.IsZero() && time.Since(last) < maxAge {
		return
	}
	p.StartAsync()
}

func isNoisyFolderAlias(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", ".", "programs", "desktop", "start menu", "startup", "common programs",
		"programdata", "public", "microsoft", "windows", "程序", "桌面", "开始菜单":
		return true
	}
	return false
}

func (p *AppsProvider) Refresh() {
	seenTarget := make(map[string]struct{}, 384)
	nameIdx := make(map[string]int, 384)
	var list []appEntry

	addEntry := func(e appEntry) {
		nameLower := strings.ToLower(strings.TrimSpace(e.name))
		if nameLower == "" {
			return
		}
		targetKey := strings.ToLower(strings.TrimSpace(e.target))
		if targetKey != "" {
			if _, dup := seenTarget[targetKey]; dup {
				return
			}
			seenTarget[targetKey] = struct{}{}
		}
		if prevIdx, dupName := nameIdx[nameLower]; dupName {
			prev := list[prevIdx]
			if prev.isURL != e.isURL || strings.HasPrefix(e.key, "app:reg:") || strings.HasPrefix(e.key, "app:uwp:") {
				return
			}
			parent := filepath.Base(filepath.Dir(e.target))
			if isNoisyFolderAlias(parent) {
				return
			}
			e.name = e.name + " (" + parent + ")"
			e.key = e.key + ":" + strings.ToLower(parent)
			nameLower = strings.ToLower(e.name)
			if _, stillDup := nameIdx[nameLower]; stillDup {
				return
			}
		}
		nameIdx[nameLower] = len(list)
		list = append(list, e)
	}

	// 1. Curated Windows 11 Settings & System Tools (bilingual Chinese + English)
	for _, s := range curatedSettings {
		addEntry(s)
	}

	// 2. Start Menu (User + All Users) and Desktop (User + Public) .lnk / .url shortcuts
	dirs := startMenuDirs()
	for _, root := range dirs {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			if ext != ".lnk" && ext != ".url" {
				return nil
			}
			name := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
			nl := strings.ToLower(name)
			if strings.Contains(nl, "uninstall") || strings.Contains(name, "卸载") || strings.HasPrefix(nl, "readme") {
				return nil
			}
			rel, _ := filepath.Rel(root, filepath.Dir(path))
			sub := "应用程序"
			if rel != "" && rel != "." {
				sub = "开始菜单 · " + rel
			}
			parentDir := filepath.Base(filepath.Dir(path))
			var aliases []string
			if !isNoisyFolderAlias(parentDir) {
				aliases = []string{parentDir}
			}
			addEntry(appEntry{
				key:      "app:" + strings.ToLower(name),
				name:     name,
				subtitle: sub,
				aliases:  aliases,
				target:   path,
				iconPath: path,
			})
			return nil
		})
	}

	// 3. UWP / Microsoft Store apps via pure-Win32 FOLDERID_AppsFolder enumeration (zero PowerShell)
	for _, uwp := range discoverUWPApps() {
		addEntry(uwp)
	}

	// 4. Registry App Paths (HKLM & HKCU)
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		k, err := registry.OpenKey(root, `Software\Microsoft\Windows\CurrentVersion\App Paths`, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			continue
		}
		subs, _ := k.ReadSubKeyNames(-1)
		_ = k.Close()
		for _, subName := range subs {
			sk, err := registry.OpenKey(root, `Software\Microsoft\Windows\CurrentVersion\App Paths\`+subName, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			exePath, _, err := sk.GetStringValue("")
			_ = sk.Close()
			if err != nil || exePath == "" {
				continue
			}
			exePath = strings.Trim(strings.TrimSpace(exePath), `"`)
			exePath = expandWinEnv(exePath)
			if !isSafeLocalPath(exePath) {
				continue
			}
			if _, statErr := os.Stat(exePath); statErr != nil {
				continue
			}
			base := strings.TrimSuffix(subName, filepath.Ext(subName))
			addEntry(appEntry{
				key:      "app:reg:" + strings.ToLower(base),
				name:     base,
				subtitle: exePath,
				aliases:  []string{subName},
				target:   exePath,
				iconPath: exePath,
			})
		}
	}

	p.mu.Lock()
	p.entries = list
	p.loaded = true
	p.lastRefresh = time.Now()
	p.mu.Unlock()
}

func startMenuDirs() []string {
	var dirs []string
	seen := make(map[string]struct{}, 4)
	for _, id := range []*windows.KNOWNFOLDERID{
		windows.FOLDERID_Programs,
		windows.FOLDERID_CommonPrograms,
		windows.FOLDERID_Desktop,
		windows.FOLDERID_PublicDesktop,
	} {
		if d, err := windows.KnownFolderPath(id, 0); err == nil && d != "" {
			dl := strings.ToLower(d)
			if _, dup := seen[dl]; !dup {
				seen[dl] = struct{}{}
				dirs = append(dirs, d)
			}
		}
	}
	return dirs
}



func getShellItemDisplayName(item unsafe.Pointer, sigdn uint32) string {
	var ptr *uint16
	hr := com.Call(item, 5, uintptr(sigdn), uintptr(unsafe.Pointer(&ptr)))
	if int32(hr) < 0 || ptr == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(ptr)))
	return windows.UTF16PtrToString(ptr)
}

// discoverUWPApps enumerates Windows Store / UWP apps via FOLDERID_AppsFolder on a dedicated STA thread.
func discoverUWPApps() []appEntry {
	var out []appEntry
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		const coinitSTA = 0x2
		hr, _, _ := procShellCoInitEx.Call(0, coinitSTA)
		if int32(hr) >= 0 {
			defer procShellCoUninit.Call()
		}

		var appsFolder unsafe.Pointer
		hr, _, _ = procSHGetKnownFolderItem.Call(
			uintptr(unsafe.Pointer(&folderIDAppsFolder)),
			0,
			0,
			uintptr(unsafe.Pointer(&iidIShellItem)),
			uintptr(unsafe.Pointer(&appsFolder)),
		)
		if int32(hr) < 0 || appsFolder == nil {
			return
		}
		defer com.Call(appsFolder, 2) // Release

		var enumItems unsafe.Pointer
		hr = com.Call(
			appsFolder,
			3, // BindToHandler
			0,
			uintptr(unsafe.Pointer(&bhidEnumItems)),
			uintptr(unsafe.Pointer(&iidIEnumShellItems)),
			uintptr(unsafe.Pointer(&enumItems)),
		)
		if int32(hr) < 0 || enumItems == nil {
			return
		}
		defer com.Call(enumItems, 2) // Release

		const (
			sigdnNormalDisplay         uint32 = 0
			sigdnParentRelativeParsing uint32 = 0x80018001
		)
		for range 512 {
			var item unsafe.Pointer
			var fetched uint32
			hr = com.Call(enumItems, 3, 1, uintptr(unsafe.Pointer(&item)), uintptr(unsafe.Pointer(&fetched)))
			if int32(hr) < 0 || fetched == 0 || item == nil {
				break
			}
			name := strings.TrimSpace(getShellItemDisplayName(item, sigdnNormalDisplay))
			aumid := strings.TrimSpace(getShellItemDisplayName(item, sigdnParentRelativeParsing))
			com.Call(item, 2) // Release
			if name == "" || aumid == "" || !strings.Contains(aumid, "!") {
				continue
			}
			nl := strings.ToLower(name)
			if strings.Contains(nl, "uninstall") || strings.Contains(name, "卸载") {
				continue
			}
			var aliases []string
			if pkg, _, ok := strings.Cut(aumid, "_"); ok {
				if dot := strings.LastIndexByte(pkg, '.'); dot >= 0 && dot+1 < len(pkg) {
					aliases = append(aliases, pkg[dot+1:])
				} else if pkg != "" {
					aliases = append(aliases, pkg)
				}
			}
			out = append(out, appEntry{
				key:      "app:uwp:" + strings.ToLower(aumid),
				name:     name,
				subtitle: "Microsoft Store 应用",
				aliases:  aliases,
				target:   appsFolderPrefix + aumid,
				iconPath: appsFolderPrefix + aumid, // the shell draws the app's logo
				isURL:    true,
			})
		}
	}()
	<-done
	return out
}

var curatedSettings = []appEntry{
	{key: "set:display", name: "显示设置", subtitle: "ms-settings:display", aliases: []string{"Display Settings", "screen", "dpi"}, target: "ms-settings:display", isURL: true, isSettings: true},
	{key: "set:sound", name: "声音设置", subtitle: "ms-settings:sound", aliases: []string{"Sound Settings", "audio"}, target: "ms-settings:sound", isURL: true, isSettings: true},
	{key: "set:network", name: "网络和 Internet", subtitle: "ms-settings:network", aliases: []string{"Network", "wifi", "proxy"}, target: "ms-settings:network", isURL: true, isSettings: true},
	{key: "set:bluetooth", name: "蓝牙和其他设备", subtitle: "ms-settings:bluetooth", aliases: []string{"Bluetooth", "devices"}, target: "ms-settings:bluetooth", isURL: true, isSettings: true},
	{key: "set:apps", name: "已安装的应用", subtitle: "ms-settings:appsfeatures", aliases: []string{"Installed Apps", "uninstall"}, target: "ms-settings:appsfeatures", isURL: true, isSettings: true},
	{key: "set:startup", name: "启动应用", subtitle: "ms-settings:startupapps", aliases: []string{"Startup Apps", "autostart"}, target: "ms-settings:startupapps", isURL: true, isSettings: true},
	{key: "set:power", name: "电源和睡眠", subtitle: "ms-settings:powersleep", aliases: []string{"Power Sleep", "battery"}, target: "ms-settings:powersleep", isURL: true, isSettings: true},
	{key: "set:storage", name: "存储空间", subtitle: "ms-settings:storagesense", aliases: []string{"Storage", "disk"}, target: "ms-settings:storagesense", isURL: true, isSettings: true},
	{key: "set:update", name: "Windows 更新", subtitle: "ms-settings:windowsupdate", aliases: []string{"Windows Update"}, target: "ms-settings:windowsupdate", isURL: true, isSettings: true},
	{key: "set:personalize", name: "个性化", subtitle: "ms-settings:personalization", aliases: []string{"Personalization", "theme", "wallpaper"}, target: "ms-settings:personalization", isURL: true, isSettings: true},
	{key: "set:privacy", name: "隐私和安全性", subtitle: "ms-settings:privacy", aliases: []string{"Privacy Security"}, target: "ms-settings:privacy", isURL: true, isSettings: true},
	{key: "set:defaultapps", name: "默认应用", subtitle: "ms-settings:defaultapps", aliases: []string{"Default Apps"}, target: "ms-settings:defaultapps", isURL: true, isSettings: true},
	{key: "set:about", name: "系统信息", subtitle: "ms-settings:about", aliases: []string{"About PC", "system"}, target: "ms-settings:about", isURL: true, isSettings: true},
}

func (p *AppsProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll {
		return nil
	}
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil
	}
	p.mu.RLock()
	entries := p.entries
	p.mu.RUnlock()

	var items []Item
	for _, e := range entries {
		m, ok := MatchAny(q, e.name, e.aliases...)
		if !ok {
			continue
		}
		entry := e
		badge := "应用"
		kind := IconApp
		if entry.isSettings {
			badge = "系统设置"
			kind = IconSystem
		}
		it := Item{
			Key:          entry.key,
			ProviderID:   ProviderApps,
			Title:        entry.name,
			Subtitle:     entry.subtitle,
			Badge:        badge,
			IconKind:     kind,
			IconPath:     entry.iconPath,
			MatchIndices: m.Indices,
			Score:        m.Score + 40, // slight preference for apps over random files
			Quality:      m.Quality,
			LaunchTarget: entry.target,
			CopyText:     entry.target,
			Primary: func() ActionResult {
				if entry.isURL {
					ShellOpenTarget(entry.target, "", "")
				} else {
					ShellOpenPath(entry.target)
				}
				return ActionResult{Hide: true}
			},
		}
		if !entry.isURL {
			it.Secondary = func() ActionResult {
				ShellOpenAdmin(entry.target)
				return ActionResult{Hide: true}
			}
			it.Actions = []Action{
				{ID: "open", Label: "打开应用", Shortcut: "Enter", Run: it.Primary},
				{ID: "admin", Label: "以管理员身份运行", Shortcut: "Ctrl+Enter", Run: it.Secondary},
				{ID: "reveal", Label: "打开文件位置", Run: func() ActionResult { ShellRevealInExplorer(entry.target); return ActionResult{Hide: true} }},
				{ID: "copy", Label: "复制路径", Shortcut: "Ctrl+C", Run: func() ActionResult { return ActionResult{Hide: true, CopyText: entry.target, Toast: "已复制路径"} }},
				{ID: "register_shortcut", Label: "注册为快捷启动项…", Run: func() ActionResult {
					return ActionResult{OpenShortcutReg: &ShortcutDraft{Name: entry.name, Target: entry.target, IconPath: entry.iconPath}}
				}},
			}
		} else {
			openLbl := "打开应用"
			if entry.isSettings {
				openLbl = "打开设置"
			}
			it.Actions = []Action{
				{ID: "open", Label: openLbl, Shortcut: "Enter", Run: it.Primary},
				{ID: "register_shortcut", Label: "注册为快捷启动项…", Run: func() ActionResult {
					return ActionResult{OpenShortcutReg: &ShortcutDraft{Name: entry.name, Target: entry.target}}
				}},
			}
		}
		items = append(items, it)
	}
	return items
}