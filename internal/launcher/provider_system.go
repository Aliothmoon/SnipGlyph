//go:build windows

package launcher

import (
	"context"
	"net/url"
	"strings"
	"sync"
)

// WebEngine defines a shortcut prefix -> URL template (`%s` replaced by URL-escaped query).
type WebEngine struct {
	Keyword string
	Name    string
	URL     string
}

func DefaultWebEngines() []WebEngine {
	return []WebEngine{
		{Keyword: "g", Name: "Google 搜索", URL: "https://www.google.com/search?q=%s"},
		{Keyword: "gh", Name: "GitHub 搜索", URL: "https://github.com/search?q=%s"},
		{Keyword: "bd", Name: "百度搜索", URL: "https://www.baidu.com/s?wd=%s"},
		{Keyword: "b", Name: "哔哩哔哩搜索", URL: "https://search.bilibili.com/all?keyword=%s"},
		{Keyword: "zh", Name: "知乎搜索", URL: "https://www.zhihu.com/search?type=content&q=%s"},
		{Keyword: "bing", Name: "Bing 搜索", URL: "https://www.bing.com/search?q=%s"},
	}
}

type sysCmd struct {
	key      string
	title    string
	subtitle string
	aliases  []string
	run      func()
}

var builtinSysCmds = []sysCmd{
	{key: "sys:lock", title: "锁定屏幕", subtitle: "立即锁定当前 Windows 会话", aliases: []string{"lock", "suoping"}, run: LockWorkstation},
	{key: "sys:sleep", title: "睡眠", subtitle: "让计算机进入低功耗睡眠状态", aliases: []string{"sleep", "shuimian"}, run: SleepComputer},
	{key: "sys:recycle", title: "清空回收站", subtitle: "永久清空回收站内所有文件", aliases: []string{"empty recycle bin", "qingkong", "huishouzhan"}, run: EmptyRecycleBin},
	{key: "sys:explorer", title: "重启资源管理器", subtitle: "重启 explorer.exe 刷新任务栏与桌面", aliases: []string{"restart explorer", "chongqi"}, run: RestartExplorer},
	{key: "sys:taskmgr", title: "任务管理器", subtitle: "打开 Windows 任务管理器 (taskmgr)", aliases: []string{"taskmgr", "task manager", "renwu"}, run: func() { ShellOpenPath("taskmgr.exe") }},
	{key: "sys:regedit", title: "注册表编辑器", subtitle: "打开 regedit.exe", aliases: []string{"regedit", "zhucebiao"}, run: func() { ShellOpenAdmin("regedit.exe") }},
	{key: "sys:control", title: "控制面板", subtitle: "打开传统 Windows 控制面板", aliases: []string{"control panel", "kongzhimianban"}, run: func() { ShellOpenPath("control.exe") }},
	{key: "sys:terminal", title: "打开终端", subtitle: "启动 Windows Terminal / PowerShell", aliases: []string{"wt", "terminal", "powershell", "cmd", "zhongduan"}, run: func() { ShellOpenTerminalAt("") }},
	{key: "sys:env", title: "编辑系统环境变量", subtitle: "打开系统属性环境变量窗口", aliases: []string{"env", "environment", "huanjingbianliang"}, run: func() { ShellOpenPath("rundll32.exe") }},
}

// SystemProvider serves OS power/utility commands and shortcut web search engines.
type SystemProvider struct {
	mu      sync.RWMutex
	engines []WebEngine
}

func NewSystemProvider(engines []WebEngine) *SystemProvider {
	if len(engines) == 0 {
		engines = DefaultWebEngines()
	}
	return &SystemProvider{engines: append([]WebEngine(nil), engines...)}
}

func (p *SystemProvider) SetWebEngines(engines []WebEngine) {
	p.mu.Lock()
	if len(engines) == 0 {
		p.engines = DefaultWebEngines()
	} else {
		p.engines = append([]WebEngine(nil), engines...)
	}
	p.mu.Unlock()
}

func (p *SystemProvider) ID() string { return "system" }

func (p *SystemProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll {
		return nil
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}

	// 1. Check explicit web search prefix (`g golang`, `gh snipglyph`, `bd 天气`)
	if kw, rest, hasSpace := strings.Cut(s, " "); hasSpace {
		kwLower := strings.ToLower(strings.TrimSpace(kw))
		term := strings.TrimSpace(rest)
		if term != "" {
			p.mu.RLock()
			engines := p.engines
			p.mu.RUnlock()
			for _, eng := range engines {
				if strings.EqualFold(eng.Keyword, kwLower) {
					target := strings.ReplaceAll(eng.URL, "%s", url.QueryEscape(term))
					return []Item{{
						Key:        "web:" + eng.Keyword,
						ProviderID: "web",
						Title:      eng.Name + ": " + term,
						Subtitle:   target,
						Badge:      "网页",
						IconKind:   IconWeb,
						Score:      1150,
						CopyText:   target,
						Primary: func() ActionResult {
							ShellOpenURL(target)
							return ActionResult{Hide: true}
						},
					}}
				}
			}
		}
	}

	// 2. Built-in OS commands
	var items []Item
	for _, c := range builtinSysCmds {
		ok, sc, idx := MatchAny(s, c.title, c.aliases...)
		if !ok {
			continue
		}
		cmd := c
		items = append(items, Item{
			Key:          cmd.key,
			ProviderID:   "system",
			Title:        cmd.title,
			Subtitle:     cmd.subtitle,
			Badge:        "系统",
			IconKind:     IconSystem,
			MatchIndices: idx,
			Score:        sc,
			Primary: func() ActionResult {
				if cmd.key == "sys:env" {
					shellExecVerb("open", "rundll32.exe", "sysdm.cpl,EditEnvironmentVariables", "", 1)
				} else if cmd.run != nil {
					cmd.run()
				}
				return ActionResult{Hide: true}
			},
		})
	}
	return items
}

func (p *SystemProvider) FallbackWebItem(query string) Item {
	p.mu.RLock()
	eng := DefaultWebEngines()[0]
	if len(p.engines) > 0 {
		eng = p.engines[0]
	}
	p.mu.RUnlock()
	target := strings.ReplaceAll(eng.URL, "%s", url.QueryEscape(query))
	return Item{
		Key:        "web:fallback",
		ProviderID: "web",
		Title:      "使用 " + eng.Name + "「" + query + "」",
		Subtitle:   "未命中本地项 · 回车在浏览器搜索",
		Badge:      "网页",
		IconKind:   IconWeb,
		Score:      100,
		CopyText:   target,
		Primary: func() ActionResult {
			ShellOpenURL(target)
			return ActionResult{Hide: true}
		},
	}
}
