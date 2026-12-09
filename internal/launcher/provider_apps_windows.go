//go:build windows

package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type appEntry struct {
	key      string
	name     string
	subtitle string
	aliases  []string
	target   string
	iconPath string
	isURL    bool
}

// AppsProvider discovers Start Menu shortcuts, Desktop shortcuts, Registry App Paths,
// and curated Windows 11 Settings pages, supporting Chinese Pinyin and CamelCase matching.
type AppsProvider struct {
	mu      sync.RWMutex
	entries []appEntry
	loaded  bool
}

func NewAppsProvider() *AppsProvider {
	return &AppsProvider{}
}

func (p *AppsProvider) ID() string { return "apps" }

func (p *AppsProvider) StartAsync() {
	go p.Refresh()
}

func (p *AppsProvider) Refresh() {
	seen := make(map[string]struct{}, 256)
	var list []appEntry

	addEntry := func(e appEntry) {
		k := strings.ToLower(e.name)
		if k == "" {
			return
		}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		list = append(list, e)
	}

	// 1. Curated Windows 11 Settings & System Tools (bilingual Chinese + English)
	for _, s := range curatedSettings {
		addEntry(s)
	}

	// 2. Start Menu (User + All Users) and Desktop .lnk / .url shortcuts
	dirs := startMenuDirs()
	for _, root := range dirs {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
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
			addEntry(appEntry{
				key:      "app:" + strings.ToLower(name),
				name:     name,
				subtitle: sub,
				aliases:  []string{filepath.Base(filepath.Dir(path))},
				target:   path,
				iconPath: path,
			})
			return nil
		})
	}

	// 3. Registry App Paths (HKLM & HKCU)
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
	p.mu.Unlock()
}

func startMenuDirs() []string {
	var dirs []string
	for _, id := range []*windows.KNOWNFOLDERID{
		windows.FOLDERID_Programs,
		windows.FOLDERID_CommonPrograms,
		windows.FOLDERID_Desktop,
	} {
		if d, err := windows.KnownFolderPath(id, 0); err == nil && d != "" {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

var curatedSettings = []appEntry{
	{key: "set:display", name: "显示设置", subtitle: "ms-settings:display · 分辨率 / 缩放 / 夜间模式", aliases: []string{"Display Settings", "screen", "dpi"}, target: "ms-settings:display", isURL: true},
	{key: "set:sound", name: "声音设置", subtitle: "ms-settings:sound · 输出设备 / 音量", aliases: []string{"Sound Settings", "audio"}, target: "ms-settings:sound", isURL: true},
	{key: "set:network", name: "网络和 Internet", subtitle: "ms-settings:network · Wi-Fi / 代理 / 以太网", aliases: []string{"Network", "wifi", "proxy"}, target: "ms-settings:network", isURL: true},
	{key: "set:bluetooth", name: "蓝牙和其他设备", subtitle: "ms-settings:bluetooth", aliases: []string{"Bluetooth", "devices"}, target: "ms-settings:bluetooth", isURL: true},
	{key: "set:apps", name: "已安装的应用", subtitle: "ms-settings:appsfeatures · 卸载程序", aliases: []string{"Installed Apps", "uninstall"}, target: "ms-settings:appsfeatures", isURL: true},
	{key: "set:startup", name: "启动应用", subtitle: "ms-settings:startupapps · 开机自启动管理", aliases: []string{"Startup Apps", "autostart"}, target: "ms-settings:startupapps", isURL: true},
	{key: "set:power", name: "电源和睡眠", subtitle: "ms-settings:powersleep", aliases: []string{"Power Sleep", "battery"}, target: "ms-settings:powersleep", isURL: true},
	{key: "set:storage", name: "存储空间", subtitle: "ms-settings:storagesense", aliases: []string{"Storage", "disk"}, target: "ms-settings:storagesense", isURL: true},
	{key: "set:update", name: "Windows 更新", subtitle: "ms-settings:windowsupdate", aliases: []string{"Windows Update"}, target: "ms-settings:windowsupdate", isURL: true},
	{key: "set:personalize", name: "个性化", subtitle: "ms-settings:personalization · 主题 / 壁纸 / 颜色", aliases: []string{"Personalization", "theme", "wallpaper"}, target: "ms-settings:personalization", isURL: true},
	{key: "set:privacy", name: "隐私和安全性", subtitle: "ms-settings:privacy", aliases: []string{"Privacy Security"}, target: "ms-settings:privacy", isURL: true},
	{key: "set:defaultapps", name: "默认应用", subtitle: "ms-settings:defaultapps", aliases: []string{"Default Apps"}, target: "ms-settings:defaultapps", isURL: true},
	{key: "set:about", name: "系统信息", subtitle: "ms-settings:about · 硬件规格 / Windows 版本", aliases: []string{"About PC", "system"}, target: "ms-settings:about", isURL: true},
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
		ok, sc, idx := MatchAny(q, e.name, e.aliases...)
		if !ok {
			continue
		}
		entry := e
		badge := "应用"
		kind := IconApp
		if entry.isURL {
			badge = "系统设置"
			kind = IconSystem
		}
		it := Item{
			Key:          entry.key,
			ProviderID:   "apps",
			Title:        entry.name,
			Subtitle:     entry.subtitle,
			Badge:        badge,
			IconKind:     kind,
			IconPath:     entry.iconPath,
			MatchIndices: idx,
			Score:        sc + 40, // slight preference for apps over random files
			LaunchTarget: entry.target,
			CopyText:     entry.target,
			Primary: func() ActionResult {
				if entry.isURL {
					ShellOpenURL(entry.target)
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
			it.Actions = []Action{
				{ID: "open", Label: "打开设置", Shortcut: "Enter", Run: it.Primary},
				{ID: "register_shortcut", Label: "注册为快捷启动项…", Run: func() ActionResult {
					return ActionResult{OpenShortcutReg: &ShortcutDraft{Name: entry.name, Target: entry.target}}
				}},
			}
		}
		items = append(items, it)
	}
	return items
}
