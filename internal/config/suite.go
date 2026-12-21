package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/bind"
	"SnipGlyph/internal/capture/shotbar"
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/hook"
	"SnipGlyph/internal/selbar"
)

// CustomAction defines a user-authored JS action bindable to a global hotkey and/or tray menu.
type CustomAction struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Hotkey     string `json:"hotkey"`
	Script     string `json:"script"`
	ShowInTray bool   `json:"show_in_tray"`
}

// BuiltInShortcut represents one of the 98 rebindable built-in shortcuts across 8 tabs.
type BuiltInShortcut struct {
	ID      string `json:"id"`
	Tab     string `json:"tab"` // One of the 8 tabs below
	Label   string `json:"label"`
	Binding string `json:"binding"`
}

// ShortcutConflict reports two built-in shortcuts sharing the same key binding within conflicting scopes.
type ShortcutConflict struct {
	Binding string
	Items   []BuiltInShortcut
}

// PinMouseBinding configures one of the 18 customizable Pin Window mouse gestures.
type PinMouseBinding struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Gesture string `json:"gesture"` // e.g., "Wheel", "Ctrl+Wheel", "DoubleLeft", "Middle", "Alt+RightDrag"
}

// CaptureSettings configures two-phase UIA interactive capture & color picker preferences.
type CaptureSettings struct {
	ElementMarginPx        int    `json:"element_margin_px"`
	DefaultRoundRadius     int    `json:"default_round_radius"`
	DefaultEffect          string `json:"default_effect"` // "none", "shadow", "border"
	IncludeCursor          bool   `json:"capture_include_cursor"`
	DirectCopyOCR          bool   `json:"direct_copy_ocr"`
	DirectCopySelectedOCR  bool   `json:"direct_copy_selected_ocr"`
	RememberAnnotTool      bool   `json:"remember_annot_tool"`
	ClampAnnotToSelection  bool   `json:"clamp_annot_to_selection"`
	QuickAnnotPaddingPx    int    `json:"quick_annot_padding_px"`
	DisableWheelToolResize bool   `json:"disable_wheel_tool_resize"`
	ColorFormatIndex       int    `json:"color_format_index"`
	WatermarkText          string `json:"watermark_text"`
	// Toolbar places the screenshot toolbar's buttons: on it, in its More menu, or hidden.
	Toolbar []shotbar.Item `json:"toolbar,omitempty"`
}

// PinSettings configures the 7-type Pin Window engine & SQLite groups.
type PinSettings struct {
	RestoreOnStartup     bool              `json:"restore_on_startup"`
	MaxClosedPerGroup    int               `json:"max_closed_per_group"` // 0..99999, default 100
	RestoreOrder         string            `json:"restore_order"`        // "closed" (default) or "created"
	UnpinnedShowsTaskbar bool              `json:"unpinned_shows_taskbar"`
	HideSourceOnWinPin   bool              `json:"hide_source_on_win_pin"`
	AutoShrinkOversized  bool              `json:"auto_shrink_oversized"`
	OCRSelectMode        string            `json:"ocr_select_mode,omitempty"` // "always" (default) or "off"
	ZoomAnchor           string            `json:"zoom_anchor,omitempty"`     // "cursor" (default), "center", or "topleft"
	MouseBindings        []PinMouseBinding `json:"mouse_bindings"`
}

// SaveSettings configures modern save, quick save, naming template, and auto-save.
type SaveSettings struct {
	DefaultDir      string `json:"default_dir"`
	QuickSaveDir    string `json:"quick_save_dir"`
	NameTemplate    string `json:"name_template"`
	DefaultFormat   string `json:"default_format"` // png, jpg, bmp, tiff, webp, pdf
	Quality         int    `json:"quality"`
	WriteEXIF       bool   `json:"write_exif"`
	AutoSaveEnabled bool   `json:"auto_save_enabled"`
	AutoSaveDir     string `json:"auto_save_dir"`
	AutoSaveDays    int    `json:"auto_save_days"`
}

// LongShotSettings configures scrolling long-screenshot behavior.
type LongShotSettings struct {
	EntryBehavior      string `json:"entry_behavior"` // vertical, horizontal, manual, buttons
	AutoTrim           bool   `json:"auto_trim"`
	SingleKeyShortcuts bool   `json:"single_key_shortcuts"`
	ExcludeToolbarWDA  bool   `json:"exclude_toolbar_wda"`
}

// RecorderSettings configures dual-mode screen recording & Media Foundation MP4 export.
type RecorderSettings struct {
	Mode              string `json:"mode"` // normal, quick_mp4
	FPS               int    `json:"fps"`  // 5, 16, 24, 30, 60
	DelaySec          int    `json:"delay_sec"`
	Quality           string `json:"quality"` // light, standard, original
	RecordSystemAudio bool   `json:"record_system_audio"`
	RecordMic         bool   `json:"record_mic"`
	RecordInputEvents bool   `json:"record_input_events"`
	UseHardwareAccel  bool   `json:"use_hardware_accel"`
	ToolbarOverlap    string `json:"toolbar_overlap"` // ask, always_show, always_hide
}

// AISettings configures pluggable zero-paywall multimodal VLM / translation providers.
type AISettings struct {
	Provider        string `json:"provider"` // openai, baidu, youdao
	BaseURL         string `json:"base_url"`
	APIKey          Secret `json:"api_key"`
	Model           string `json:"model"`
	AppID           string `json:"app_id"`
	AppSecret       Secret `json:"app_secret"`
	PrimaryLang     string `json:"primary_lang"`
	FallbackLang    string `json:"fallback_lang"`
	Vision          bool   `json:"vision"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"` // none / low / medium / high; empty means low
	MaxConcurrency  int    `json:"max_concurrency,omitempty"`
}

// CloudProfile holds one S3-compatible object storage target (R2, OSS, COS, MinIO, AWS S3).
// SecretKey and SessionToken use config.Secret so they are DPAPI-encrypted on disk and stripped on export.
type CloudProfile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Endpoint     string `json:"endpoint"`
	Region       string `json:"region"`
	Bucket       string `json:"bucket"`
	AccessKey    string `json:"access_key"`
	SecretKey    Secret `json:"secret_key"`
	SessionToken Secret `json:"session_token,omitempty"`
	KeyPrefix    string `json:"key_prefix,omitempty"`
	CDNBaseURL   string `json:"cdn_base_url,omitempty"`
	PathStyle    bool   `json:"path_style,omitempty"`
	CopyFormat   string `json:"copy_format,omitempty"` // "url" (default) or "markdown"
}

// CloudSettings holds S3-compatible upload profiles and default selection.
type CloudSettings struct {
	DefaultProfileID string         `json:"default_profile_id,omitempty"`
	Profiles         []CloudProfile `json:"profiles,omitempty"`
	Proxy            string         `json:"proxy,omitempty"`
}

// ActiveProfile returns the selected default CloudProfile (or the first configured profile).
func (c CloudSettings) ActiveProfile() (CloudProfile, bool) {
	if len(c.Profiles) == 0 {
		return CloudProfile{}, false
	}
	for _, p := range c.Profiles {
		if p.ID != "" && p.ID == c.DefaultProfileID {
			return p, true
		}
	}
	return c.Profiles[0], true
}

// MCPSettings controls the zero-port local stdio MCP integration (forwarded over Named Pipe IPC).
// The Allow switches gate groups of tools while the server is enabled.
type MCPSettings struct {
	Enabled bool `json:"enabled"`
	// AllowScreen: screenshots, the screen layout, and OCR or barcode scans of the screen.
	AllowScreen bool `json:"allow_screen"`
	// AllowClipboard: reading clipboard history.
	AllowClipboard bool `json:"allow_clipboard"`
	// AllowFiles: file search.
	AllowFiles bool `json:"allow_files"`
	// AllowTranslate: translating text and reading translation history.
	AllowTranslate bool `json:"allow_translate"`
	// AllowPin: pinning content to the desktop.
	AllowPin bool `json:"allow_pin"`
}

// DefaultMCPSettings has the server off and every tool group allowed once it is on.
func DefaultMCPSettings() MCPSettings {
	return MCPSettings{AllowScreen: true, AllowClipboard: true, AllowFiles: true, AllowTranslate: true, AllowPin: true}
}

// TrayMinSettings configures Traymond-style minimize-to-tray behavior.
type TrayMinSettings struct {
	// LivePreview keeps hidden windows alive off-screen so DwmRegisterThumbnail
	// can stream real-time 60 FPS background previews and floating PiP monitors.
	// When false, uses classic SW_HIDE (power-saving, displays pre-hide static snapshot).
	LivePreview bool `json:"live_preview"`
}

// ViewerSettings configures the built-in Fluent 2 GPU Image Viewer.
type ViewerSettings struct {
	MultiWindow          bool     `json:"multi_window"`
	DefaultZoomMode      string   `json:"default_zoom_mode"`
	FreePan              bool     `json:"free_pan"`
	NearestThreshold     float32  `json:"nearest_threshold"`
	CheckerMode          int      `json:"checker_mode"`
	CheckerSize          int      `json:"checker_size"`
	CacheMemoryMB        int      `json:"cache_memory_mb"`
	ShowToolbar          bool     `json:"show_toolbar"`
	ShowFilmstrip        bool     `json:"show_filmstrip"`
	ShowStatusBar        bool     `json:"show_status_bar"`
	WatchDirectory       bool     `json:"watch_directory"`
	ColorManagement      bool     `json:"color_management"`
	WheelAction          string   `json:"wheel_action"`
	SortField            string   `json:"sort_field"`
	SortDesc             bool     `json:"sort_desc"`
	SlideshowIntervalSec int      `json:"slideshow_interval_sec"`
	WindowWidth          int      `json:"window_width"`
	WindowHeight         int      `json:"window_height"`
	ExternalEditors      []string `json:"external_editors,omitempty"`
	FavoriteFolders      []string `json:"favorite_folders,omitempty"`
}

// DefaultViewerSettings returns the recommended Image Viewer defaults.
func DefaultViewerSettings() ViewerSettings {
	return ViewerSettings{
		MultiWindow:          false,
		DefaultZoomMode:      "auto",
		FreePan:              true,
		NearestThreshold:     2.0,
		CheckerMode:          1,
		CheckerSize:          10,
		CacheMemoryMB:        256,
		ShowToolbar:          true,
		ShowFilmstrip:        true,
		ShowStatusBar:        true,
		WatchDirectory:       true,
		ColorManagement:      true,
		WheelAction:          "zoom",
		SortField:            "name",
		SortDesc:             false,
		SlideshowIntervalSec: 4,
		WindowWidth:          1080,
		WindowHeight:         740,
	}
}

// SuiteConfig aggregates all extended feature settings under `config.json`'s `suite` key.
type SuiteConfig struct {
	Capture               CaptureSettings   `json:"capture"`
	Pin                   PinSettings       `json:"pin"`
	Save                  SaveSettings      `json:"save"`
	LongShot              LongShotSettings  `json:"longshot"`
	Recorder              RecorderSettings  `json:"recorder"`
	FloatBall             floatball.Config  `json:"floatball"`
	SelectionBar          selbar.Config     `json:"selection_bar"`
	GlobalMouse           hook.Config       `json:"global_mouse"`
	AI                    AISettings        `json:"ai"`
	MCP                   MCPSettings       `json:"mcp"`
	Cloud                 CloudSettings     `json:"cloud"`
	MixNumpad             bool              `json:"mix_numpad"`
	ShortcutOverrides     map[string]string `json:"shortcut_overrides,omitempty"` // see EffectiveBuiltInShortcuts
	CustomActions         []CustomAction    `json:"custom_actions"`
	ProcessIgnoreList     []string          `json:"process_ignore_list"`
	PauseInFullscreenGame bool              `json:"pause_in_fullscreen_game"`
	PrtScTakeover         bool              `json:"prtsc_takeover"`
	ExplorerContextMenu   bool              `json:"explorer_context_menu"`
	TrayMin               TrayMinSettings   `json:"tray_min"`
	Viewer                ViewerSettings    `json:"viewer"`
	EcoQoS                bool              `json:"eco_qos,omitempty"`
	AutoCheckUpdates      bool              `json:"auto_check_updates,omitempty"`
}

// DefaultSuiteConfig constructs the full SnipGlyph default configuration tree.
func DefaultSuiteConfig() SuiteConfig {
	return SuiteConfig{
		Capture: CaptureSettings{
			ElementMarginPx:       0,
			DefaultRoundRadius:    0,
			DefaultEffect:         "none",
			IncludeCursor:         false,
			ClampAnnotToSelection: true,
			WatermarkText:         "SnipGlyph $yyyy-MM-dd$",
		},
		Pin: PinSettings{
			RestoreOnStartup:     true,
			MaxClosedPerGroup:    100,
			RestoreOrder:         "closed",
			UnpinnedShowsTaskbar: true,
			AutoShrinkOversized:  true,
			MouseBindings:        DefaultPinMouseBindings(),
		},
		Save: SaveSettings{
			NameTemplate:  "SnipGlyph_$yyyy-MM-dd_HH-mm-ss$",
			DefaultFormat: "png",
			Quality:       92,
			WriteEXIF:     true,
			AutoSaveDays:  30,
		},
		LongShot: LongShotSettings{
			EntryBehavior:      "vertical",
			AutoTrim:           true,
			SingleKeyShortcuts: true,
			ExcludeToolbarWDA:  true,
		},
		Recorder: RecorderSettings{
			Mode:              "normal",
			FPS:               24,
			DelaySec:          0,
			Quality:           "standard",
			RecordSystemAudio: false, // sound is opt-in: a recording never picks up audio unasked
			RecordMic:         false,
			RecordInputEvents: true,
			UseHardwareAccel:  false,
			ToolbarOverlap:    "always_hide",
		},
		FloatBall:    floatball.DefaultConfig(),
		SelectionBar: selbar.DefaultConfig(),
		GlobalMouse:  hook.DefaultConfig(),
		AI: AISettings{
			Provider:     string(ai.ProviderOpenAI),
			BaseURL:      ai.DefaultBaseURL,
			Model:        ai.DefaultModel,
			PrimaryLang:  "zh",
			FallbackLang: "en",
			Vision:       true,
		},
		MixNumpad:             true,
		PauseInFullscreenGame: true,
		TrayMin: TrayMinSettings{
			LivePreview: true,
		},
		Viewer: DefaultViewerSettings(),
		MCP:    DefaultMCPSettings(),
	}
}

// DefaultPinMouseBindings returns all implemented Pin Window mouse gesture bindings.
func DefaultPinMouseBindings() []PinMouseBinding {
	return []PinMouseBinding{
		{ID: "zoom", Label: "缩放", Gesture: "Wheel"},
		{ID: "fine_zoom", Label: "精细缩放", Gesture: "Shift+Wheel"},
		{ID: "opacity", Label: "调整透明度", Gesture: "Ctrl+Wheel"},
		{ID: "reset", Label: "重置缩放与透明度", Gesture: "Ctrl+Middle"},
		{ID: "close", Label: "关闭贴图", Gesture: "DoubleLeft"},
		{ID: "copy_close", Label: "复制并关闭", Gesture: "Ctrl+DoubleLeft"},
		{ID: "destroy", Label: "销毁贴图", Gesture: "Shift+Middle"},
		{ID: "copy", Label: "复制内容", Gesture: "Ctrl+Right"},
		{ID: "copy_text", Label: "识别/复制文本", Gesture: "Alt+DoubleLeft"},
		{ID: "roi_select", Label: "选择缩略图区域", Gesture: "Alt+LeftDrag"},
		{ID: "roi_toggle", Label: "切换缩略图模式", Gesture: "Middle"},
		{ID: "context_menu", Label: "右键菜单", Gesture: "Right"},
		{ID: "annot_bar", Label: "切换标注工具栏", Gesture: "Alt+Right"},
		{ID: "multi_select", Label: "多选贴图", Gesture: "Ctrl+Left"},
	}
}

// BuiltInShortcutTabs lists all 9 Built-In Shortcut tabs in exact order.
var BuiltInShortcutTabs = []string{
	"截图与贴图",
	"截图",
	"长截图",
	"贴图窗口",
	"图像贴图",
	"动态贴图",
	"文本贴图",
	"窗口贴图",
	"看图器",
}

// DefaultBuiltInShortcuts returns all implemented, rebindable built-in shortcuts across the 8 tabs.
// Every entry listed here is wired to the unified bind.KeyTable dispatcher at runtime.
func DefaultBuiltInShortcuts() []BuiltInShortcut {
	mk := func(tab, id, label, key string) BuiltInShortcut {
		return BuiltInShortcut{ID: id, Tab: tab, Label: label, Binding: key}
	}
	t0, t1, t2, t3 := BuiltInShortcutTabs[0], BuiltInShortcutTabs[1], BuiltInShortcutTabs[2], BuiltInShortcutTabs[3]
	t4, t5, t6, t7 := BuiltInShortcutTabs[4], BuiltInShortcutTabs[5], BuiltInShortcutTabs[6], BuiltInShortcutTabs[7]
	t8 := BuiltInShortcutTabs[8]

	return []BuiltInShortcut{
		// Tab 1: 截图与贴图
		mk(t0, "shared.copy", "复制图像", "Ctrl+C"),
		mk(t0, "shared.save", "保存图像", "Ctrl+S"),
		mk(t0, "shared.quicksave", "快速保存", "Ctrl+Shift+S"),
		mk(t0, "shared.undo", "撤销标注", "Ctrl+Z"),
		mk(t0, "shared.redo", "重做标注", "Ctrl+Y"),
		mk(t0, "shared.clear_annot", "清空全部标注", "Ctrl+Shift+Z"),
		mk(t0, "shared.delete_annot", "删除选中标注", "Delete"),
		mk(t0, "shared.reedit", "二次编辑模式", "Ctrl+E"),
		mk(t0, "shared.ocr", "识别文字", "Shift+C"),
		mk(t0, "shared.translate", "截图翻译", "Ctrl+Q"),
		mk(t0, "shared.table", "表格识别", "Shift+Q"),
		mk(t0, "shared.formula", "公式识别", "Shift+F"),
		mk(t0, "shared.document", "文档识别", "Shift+E"),
		mk(t0, "shared.stitch", "打开拼图工作台", "Alt+D"),
		mk(t0, "shared.print", "打印图像", "Ctrl+P"),
		mk(t0, "shared.tool_rect", "矩形/几何工具", "Shift+1"),
		mk(t0, "shared.tool_line", "折线工具", "Shift+2"),
		mk(t0, "shared.tool_arrow", "箭头工具", "Shift+3"),
		mk(t0, "shared.tool_serial", "序号工具", "Shift+4"),
		mk(t0, "shared.tool_pencil", "铅笔工具", "Shift+5"),
		mk(t0, "shared.tool_highlighter", "荧光笔工具", "Shift+6"),
		mk(t0, "shared.tool_mosaic", "马赛克工具", "Shift+7"),
		mk(t0, "shared.tool_text", "文字工具", "Shift+8"),
		mk(t0, "shared.tool_eraser", "橡皮擦工具", "Shift+9"),
		mk(t0, "shared.tool_spotlight", "聚光灯工具", "Shift+0"),
		mk(t0, "shared.tool_watermark", "水印工具", "Shift+-"),
		mk(t0, "shared.tool_magnifier", "放大镜工具", "Shift+="),
		mk(t0, "shared.tool_automosaic", "自动马赛克", "Shift+["),
		mk(t0, "shared.color_copy", "取色复制", "C"),
		mk(t0, "shared.color_fmt", "切换颜色格式", "Shift"),
		mk(t0, "shared.color_pin", "取色并贴颜色卡", "Alt+P"),
		mk(t0, "shared.color_panel", "切换选色放大镜模式", "K"),
		mk(t0, "shared.cancel", "退出/取消", "Esc"),
		mk(t0, "shared.confirm", "确认完成", "Enter"),

		// Tab 2: 截图
		mk(t1, "cap.pin", "贴到屏幕", "Ctrl+T"),
		mk(t1, "cap.longshot", "进入长截图", "L"),
		mk(t1, "cap.record", "进入录屏", "G"),
		mk(t1, "cap.winpin", "实时窗口贴图", "Alt+W"),
		mk(t1, "cap.mode_cycle", "切换截图模式", "Ctrl+Tab"),
		mk(t1, "cap.depth_cycle", "切换 UIA 元素层级", "Tab"),
		mk(t1, "cap.select_screen", "全选当前屏/虚拟屏", "Ctrl+A"),
		mk(t1, "cap.refresh", "刷新画布画面", "F5"),
		mk(t1, "cap.hist_prev", "上一条截图历史", ","),
		mk(t1, "cap.hist_next", "下一条截图历史", "."),
		mk(t1, "cap.hist_rect", "恢复上次截图范围", "R"),
		mk(t1, "cap.nudge_up", "选区上移 1px", "Up"),
		mk(t1, "cap.nudge_down", "选区下移 1px", "Down"),
		mk(t1, "cap.nudge_left", "选区左移 1px", "Left"),
		mk(t1, "cap.nudge_right", "选区右移 1px", "Right"),
		mk(t1, "cap.cursor_up", "光标上移 1px", "W"),
		mk(t1, "cap.cursor_down", "光标下移 1px", "S"),
		mk(t1, "cap.cursor_left", "光标左移 1px", "A"),
		mk(t1, "cap.cursor_right", "光标右移 1px", "D"),
		mk(t1, "cap.rel_coords", "切换相对坐标显示", "P"),
		mk(t1, "cap.info_unit", "切换 px/dp 单位", "I"),
		mk(t1, "cap.image_edit", "打开独立图像编辑窗", "E"),

		// Tab 3: 长截图
		mk(t2, "ls.autoscroll", "开启/停止自动滚动", "A"),
		mk(t2, "ls.trim_head", "裁剪上方/左侧", "J"),
		mk(t2, "ls.trim_tail", "裁剪下方/右侧", "K"),
		mk(t2, "ls.reset", "清空重来", "L"),
		mk(t2, "ls.edit", "完成后进入编辑", "E"),

		// Tab 4: 贴图窗口
		mk(t3, "pin.close", "关闭贴图(入历史)", "Esc"),
		mk(t3, "pin.close_w", "关闭贴图(Ctrl+W)", "Ctrl+W"),
		mk(t3, "pin.destroy", "永久销毁贴图", "Ctrl+D"),
		mk(t3, "pin.destroy_esc", "永久销毁(Shift+Esc)", "Shift+Esc"),
		mk(t3, "pin.hide", "隐藏选中贴图", "B"),
		mk(t3, "pin.topmost", "切换窗口置顶", "T"),
		mk(t3, "pin.lock", "锁定/解锁贴图", "L"),
		mk(t3, "pin.shadow", "切换边框阴影", "W"),
		mk(t3, "pin.group_move", "切换贴图分组", "G"),
		mk(t3, "pin.roi_mode", "切换缩略图模式", "R"),
		mk(t3, "pin.zoom_in", "放大贴图", "+"),
		mk(t3, "pin.zoom_out", "缩小贴图", "-"),
		mk(t3, "pin.zoom_reset", "重置为 100%", "Ctrl+0"),
		mk(t3, "pin.opacity_up", "提高不透明度", "Ctrl+Up"),
		mk(t3, "pin.opacity_down", "降低不透明度", "Ctrl+Down"),
		mk(t3, "pin.click_through", "切换鼠标穿透", "Ctrl+Shift+T"),

		// Tab 5: 图像贴图
		mk(t4, "imgpin.annotate", "进入/退出标注", "Space"),
		mk(t4, "imgpin.hide_annot", "临时隐藏标注", "H"),
		mk(t4, "imgpin.rot_cw", "顺时针旋转 90°", "1"),
		mk(t4, "imgpin.rot_ccw", "逆时针旋转 90°", "2"),
		mk(t4, "imgpin.flip_h", "水平翻转", "3"),
		mk(t4, "imgpin.flip_v", "垂直翻转", "4"),
		mk(t4, "imgpin.reset_xform", "重置旋转翻转", "0"),
		mk(t4, "imgpin.alpha_cycle", "切换透明通道背景", "A"),
		mk(t4, "imgpin.qr_decode", "识别条码/二维码", "Q"),
		mk(t4, "imgpin.copy_orig", "复制原始无标注图像", "Ctrl+Shift+C"),

		// Tab 6: 动态贴图
		mk(t5, "dynpin.play_pause", "播放 / 暂停", "Space"),
		mk(t5, "dynpin.prev_frame", "上一帧", "Left"),
		mk(t5, "dynpin.next_frame", "下一帧", "Right"),
		mk(t5, "dynpin.speed_cycle", "切换播放倍速", "S"),

		// Tab 7: 文本贴图
		mk(t6, "txtpin.ignore_fmt", "忽略/保留富文本格式", "F"),
		mk(t6, "txtpin.select_all", "全选文本", "Ctrl+A"),

		// Tab 8: 窗口贴图
		mk(t7, "winpin.freeze", "冻结转为静态图像贴图", "P"),

		// Tab 9: 看图器（独立窗口作用域，不与截图/贴图冲突）
		mk(t8, "viewer.prev", "上一张图像", "Left"),
		mk(t8, "viewer.prev_page", "上一张（翻页）", "PageUp"),
		mk(t8, "viewer.next", "下一张图像", "Right"),
		mk(t8, "viewer.next_page", "下一张（翻页）", "PageDown"),
		mk(t8, "viewer.first", "跳转到第一张", "Home"),
		mk(t8, "viewer.last", "跳转到最后一张", "End"),
		mk(t8, "viewer.zoom_in", "放大视图", "+"),
		mk(t8, "viewer.zoom_out", "缩小视图", "-"),
		mk(t8, "viewer.zoom_fit", "缩放适应窗口", "0"),
		mk(t8, "viewer.zoom_actual", "实际像素 (1:1)", "1"),
		mk(t8, "viewer.rotate_cw", "顺时针旋转 90°", "R"),
		mk(t8, "viewer.rotate_ccw", "逆时针旋转 90°", "Shift+R"),
		mk(t8, "viewer.flip_h", "水平翻转", "H"),
		mk(t8, "viewer.flip_v", "垂直翻转", "V"),
		mk(t8, "viewer.checker", "切换透明棋盘格", "B"),
		mk(t8, "viewer.invert", "反色滤镜", "Ctrl+I"),
		mk(t8, "viewer.info", "图像信息与 EXIF", "I"),
		mk(t8, "viewer.filmstrip", "显示/隐藏底部缩略图", "F"),
		mk(t8, "viewer.window_fit", "窗口自适应图像", "F9"),
		mk(t8, "viewer.frameless", "无边框极简模式", "F10"),
		mk(t8, "viewer.fullscreen", "全屏沉浸模式", "F11"),
		mk(t8, "viewer.slideshow", "幻灯片放映", "F12"),
		mk(t8, "viewer.topmost", "窗口置顶", "Ctrl+T"),
		mk(t8, "viewer.copy_image", "复制像素图像", "Ctrl+C"),
		mk(t8, "viewer.copy_file", "复制文件", "Ctrl+Shift+C"),
		mk(t8, "viewer.copy_path", "复制文件路径", "Ctrl+Alt+C"),
		mk(t8, "viewer.cut_file", "剪切文件", "Ctrl+X"),
		mk(t8, "viewer.paste", "粘贴剪贴板图像", "Ctrl+V"),
		mk(t8, "viewer.open", "打开图像文件", "Ctrl+O"),
		mk(t8, "viewer.save", "另存为", "Ctrl+S"),
		mk(t8, "viewer.print", "打印图像", "Ctrl+P"),
		mk(t8, "viewer.rename", "重命名文件", "F2"),
		mk(t8, "viewer.properties", "系统文件属性", "Alt+Enter"),
		mk(t8, "viewer.delete", "删除到回收站", "Delete"),
		mk(t8, "viewer.delete_perm", "永久删除文件", "Shift+Delete"),
		mk(t8, "viewer.pin", "置顶贴图", "P"),
		mk(t8, "viewer.ocr", "OCR 文字识别", "O"),
		mk(t8, "viewer.translate", "图像翻译", "T"),
		mk(t8, "viewer.edit", "标注编辑", "E"),
		mk(t8, "viewer.bbox", "发送到坐标标注 (BBox)", "Shift+B"),
		mk(t8, "viewer.barcode", "识别二维码 / 条码", "Q"),
		mk(t8, "viewer.lock_view", "锁定缩放与位置", "L"),
		mk(t8, "viewer.ruler", "像素测量标尺", "U"),
		mk(t8, "viewer.click_through", "鼠标穿透切换", "Ctrl+Alt+T"),
		mk(t8, "viewer.grid", "缩略图网格视图", "G"),
		mk(t8, "viewer.compare", "多图同步对比", "C"),
		mk(t8, "viewer.crop", "即时裁切", "X"),
		mk(t8, "viewer.adjust", "直方图与实时调色", "A"),
		mk(t8, "viewer.triage", "快速分拣移动", "M"),
		mk(t8, "viewer.undo", "撤销文件操作", "Ctrl+Z"),
		mk(t8, "viewer.copy_color", "复制像素色值", "K"),
	}
}

// EffectiveBuiltInShortcuts is DefaultBuiltInShortcuts with the user's ShortcutOverrides
// applied. Overrides for shortcuts that no longer exist are ignored.
//
// ShortcutOverrides holds only the shortcuts the user rebound, by ID, so changed defaults
// reach existing configs. It replaces the old "builtin_shortcuts" list, which froze every
// default as it was when the file was first saved; Load now ignores that list.
func (s SuiteConfig) EffectiveBuiltInShortcuts() []BuiltInShortcut {
	list := DefaultBuiltInShortcuts()
	for i := range list {
		if b, ok := s.ShortcutOverrides[list[i].ID]; ok {
			list[i].Binding = b
		}
	}
	return list
}

// BuildKeyTable compiles the effective built-in shortcuts with MixNumpad support.
func (s SuiteConfig) BuildKeyTable() *bind.KeyTable {
	list := s.EffectiveBuiltInShortcuts()
	m := make(map[string]string, len(list))
	for _, sc := range list {
		m[sc.ID] = sc.Binding
	}
	return bind.NewKeyTable(m, s.MixNumpad)
}

// sameActionShortcuts pairs a mode shortcut with the shared one that runs the same action
// there, so sharing a key is no conflict: in a pin, Esc leaves annotation first and
// otherwise closes the pin, whichever of the two matched.
var sameActionShortcuts = map[[2]string]bool{
	{"pin.close", "shared.cancel"}: true,
}

// modeSharedShortcuts lists, for a mode that handles only some of the shared shortcuts,
// the ones it does; a mode missing here handles them all.
var modeSharedShortcuts = map[string][]string{
	BuiltInShortcutTabs[2]: {"shared.cancel", "shared.copy", "shared.ocr", "shared.quicksave", "shared.save"}, // 长截图
}

// clashesWithShared reports whether shared, bound to the same key as items in the mode tab,
// competes with them there: the mode handles it, and it is not the same action under
// another name.
func clashesWithShared(tab string, items []BuiltInShortcut, shared BuiltInShortcut) bool {
	if ids, ok := modeSharedShortcuts[tab]; ok && !slices.Contains(ids, shared.ID) {
		return false
	}
	for _, it := range items {
		if sameActionShortcuts[[2]string{it.ID, shared.ID}] {
			return false
		}
	}
	return true
}

// BuildPinGestureTable compiles the active Pin.MouseBindings (merged on top of defaults).
func (s SuiteConfig) BuildPinGestureTable() *bind.GestureTable {
	m := make(map[string]string, 16)
	for _, d := range DefaultPinMouseBindings() {
		m[d.ID] = d.Gesture
	}
	for _, u := range s.Pin.MouseBindings {
		if u.ID != "" {
			m[u.ID] = u.Gesture
		}
	}
	return bind.NewGestureTable(m)
}

// DetectShortcutConflicts checks built-in shortcuts for conflicting bindings inside the same tab
// OR between the shared "截图与贴图" tab and any mode-specific tab.
func DetectShortcutConflicts(list []BuiltInShortcut) []ShortcutConflict {
	// Map tab -> normalized key -> items.
	byTab := make(map[string]map[string][]BuiltInShortcut)
	sharedTab := BuiltInShortcutTabs[0]
	viewerTab := BuiltInShortcutTabs[len(BuiltInShortcutTabs)-1]
	for _, s := range list {
		k := strings.ToLower(strings.TrimSpace(s.Binding))
		if k == "" {
			continue
		}
		if byTab[s.Tab] == nil {
			byTab[s.Tab] = map[string][]BuiltInShortcut{}
		}
		byTab[s.Tab][k] = append(byTab[s.Tab][k], s)
	}
	var conflicts []ShortcutConflict
	seen := map[string]bool{}
	for tab, m := range byTab {
		for k, items := range m {
			combined := append([]BuiltInShortcut(nil), items...)
			if tab != sharedTab && tab != viewerTab {
				for _, sh := range byTab[sharedTab][k] {
					if clashesWithShared(tab, items, sh) {
						combined = append(combined, sh)
					}
				}
			}
			if len(combined) > 1 {
				sig := tab + "|" + k
				if !seen[sig] {
					seen[sig] = true
					conflicts = append(conflicts, ShortcutConflict{Binding: combined[0].Binding, Items: combined})
				}
			}
		}
	}
	sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].Binding < conflicts[j].Binding })
	return conflicts
}

// ---------- .sgconf Sparse Export / Import & Non-Default Diff ----------

// ExportSparseConfig exports ONLY settings that differ from Default() as a portable `.sgconf` JSON
// document (stripping encrypted Secrets by default for safe sharing across machines).
func ExportSparseConfig(cfg Config) ([]byte, error) {
	def := Default()
	// Strip secrets before diffing so encrypted DPAPI blobs never leak into portable exports.
	curMap, err := structToMap(cfg.withoutSecrets())
	if err != nil {
		return nil, err
	}
	defMap, err := structToMap(def)
	if err != nil {
		return nil, err
	}
	diff := sparseDiffMap(curMap, defMap)
	wrapper := map[string]any{
		"format":  "snipglyph-sgconf-v1",
		"changes": diff,
	}
	return json.MarshalIndent(wrapper, "", "  ")
}

// ImportSparseConfig overlays a sparse `.sgconf` JSON payload onto `base`, returning the merged Config.
func ImportSparseConfig(base Config, data []byte) (Config, error) {
	var wrapper struct {
		Format  string         `json:"format"`
		Changes map[string]any `json:"changes"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return base, fmt.Errorf("parse sgconf: %w", err)
	}
	patch := wrapper.Changes
	if patch == nil {
		// Also accept raw top-level partial Config JSON.
		if err := json.Unmarshal(data, &patch); err != nil {
			return base, fmt.Errorf("parse sgconf body: %w", err)
		}
	}
	baseMap, err := structToMap(base)
	if err != nil {
		return base, err
	}
	merged := mergeMap(baseMap, patch)
	raw, err := json.Marshal(merged)
	if err != nil {
		return base, err
	}
	out := base
	out.Suite.Cloud.Profiles = nil // decoded afresh, not over base's elements
	if err := json.Unmarshal(raw, &out); err != nil {
		return base, fmt.Errorf("apply sgconf: %w", err)
	}
	// Exports carry no secrets: an imported cloud profile that matches one already here
	// keeps that profile's keys instead of wiping them.
	for i := range out.Suite.Cloud.Profiles {
		p := &out.Suite.Cloud.Profiles[i]
		for _, old := range base.Suite.Cloud.Profiles {
			if old.ID != "" && old.ID == p.ID {
				if p.SecretKey == "" {
					p.SecretKey = old.SecretKey
				}
				if p.SessionToken == "" {
					p.SessionToken = old.SessionToken
				}
			}
		}
	}
	return out, nil
}

// NonDefaultPaths returns dot-separated JSON paths whose value differs from Default()
// (drives SnipGlyph's bold non-default indicator in Settings UI!).
var cachedDefaultConfigMap = sync.OnceValue(func() map[string]any {
	m, _ := structToMap(Default().withoutSecrets())
	return m
})

// NonDefaultPaths returns dot-separated JSON paths whose non-secret value differs from Default()
// (drives SnipGlyph's modified-settings counter in Settings UI without invoking Windows DPAPI).
func NonDefaultPaths(cfg Config) map[string]bool {
	curMap, _ := structToMap(cfg.withoutSecrets())
	diff := sparseDiffMap(curMap, cachedDefaultConfigMap())
	out := map[string]bool{}
	collectLeafPaths("", diff, out)
	return out
}

func structToMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func sparseDiffMap(cur, def map[string]any) map[string]any {
	out := map[string]any{}
	for k, cv := range cur {
		dv, exists := def[k]
		if !exists {
			out[k] = cv
			continue
		}
		cm, cok := cv.(map[string]any)
		dm, dok := dv.(map[string]any)
		if cok && dok {
			sub := sparseDiffMap(cm, dm)
			if len(sub) > 0 {
				out[k] = sub
			}
			continue
		}
		if !reflect.DeepEqual(cv, dv) {
			out[k] = cv
		}
	}
	return out
}

func mergeMap(base, patch map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, pv := range patch {
		if pm, pok := pv.(map[string]any); pok {
			if bm, bok := out[k].(map[string]any); bok {
				out[k] = mergeMap(bm, pm)
				continue
			}
		}
		out[k] = pv
	}
	return out
}

func collectLeafPaths(prefix string, m map[string]any, out map[string]bool) {
	for k, v := range m {
		p := k
		if prefix != "" {
			p = prefix + "." + k
		}
		if sub, ok := v.(map[string]any); ok {
			collectLeafPaths(p, sub, out)
		} else {
			out[p] = true
		}
	}
}
