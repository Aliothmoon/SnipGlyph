// Package tools is the catalog of SnipGlyph's tools and global hotkey actions: their ids,
// names, icons and what each does. The floating ball, the toolbox, the settings page, the
// tray menu and the app all read it, so a tool is named and drawn the same everywhere.
package tools

import (
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/i18n"
)

// Tool ids, as saved in the floating ball's configuration.
const (
	Capture        = "capture"
	CustomCapture  = "custom_capture"
	CaptureCopy    = "capture_copy"
	LongShot       = "longshot"
	Record         = "record"
	OCR            = "ocr"
	SilentOCR      = "silent_ocr"
	Translate      = "translate"
	InputTranslate = "input_translate"
	Pin            = "pin"
	RestorePin     = "restore_pin"
	Whiteboard     = "whiteboard"
	Clipboard      = "clipboard"
	Launcher       = "launcher"
	FileSearch     = "file_search"
	Viewer         = "viewer"
	Stitch         = "stitch"
	Compress       = "compress"
	Workspace      = "workspace"
)

// Group is a section of the toolbox.
type Group int

const (
	GroupCapture   Group = iota // screenshots and recording
	GroupRecognize              // recognition and translation
	GroupPin                    // pins and the whiteboard
	GroupUtility                // other tools
	GroupNone                   // not in the toolbox (the main window itself)
)

// Title returns the toolbox section's title.
func (g Group) Title() string {
	switch g {
	case GroupCapture:
		return i18n.Tr("截图与录制")
	case GroupRecognize:
		return i18n.Tr("识别与翻译")
	case GroupPin:
		return i18n.Tr("贴图与白板")
	case GroupUtility:
		return i18n.Tr("效率工具")
	}
	return ""
}

// Tool describes a tool.
type Tool struct {
	ID    string
	Icon  icons.ID
	Group Group
	// Covers is set for a tool that works on what is on the screen: started from the main
	// window, the window gets out of the way first.
	Covers bool
}

// tools lists every tool, in the toolbox's order.
var tools = []Tool{
	{Capture, icons.Camera, GroupCapture, true},
	{CustomCapture, icons.Crop, GroupCapture, true},
	{CaptureCopy, icons.Copy, GroupCapture, true},
	{LongShot, icons.LongShot, GroupCapture, true},
	{Record, icons.RecordVideo, GroupCapture, true},
	{OCR, icons.OCR, GroupRecognize, true},
	{SilentOCR, icons.Text, GroupRecognize, true},
	{Translate, icons.Translate, GroupRecognize, true},
	{InputTranslate, icons.Keyboard, GroupRecognize, false},
	{Pin, icons.Pin, GroupPin, false},
	{RestorePin, icons.PinRestore, GroupPin, false},
	{Whiteboard, icons.Pencil, GroupPin, true},
	{Clipboard, icons.Clipboard, GroupUtility, false},
	{Launcher, icons.Search, GroupUtility, false},
	{FileSearch, icons.Folder, GroupUtility, false},
	{Viewer, icons.Image, GroupUtility, false},
	{Stitch, icons.Stitch, GroupUtility, false},
	{Compress, icons.Compress, GroupUtility, false},
	{Workspace, icons.PanelLeft, GroupNone, false},
}

// All returns every tool, in the toolbox's order. Don't modify it.
func All() []Tool { return tools }

// Lookup returns the tool with id.
func Lookup(id string) (Tool, bool) {
	for _, t := range tools {
		if t.ID == id {
			return t, true
		}
	}
	return Tool{}, false
}

// Icon returns tool id's icon, icons.None for an unknown id.
func Icon(id string) icons.ID {
	if t, ok := Lookup(id); ok {
		return t.Icon
	}
	return icons.None
}

// Covers reports whether tool id works on what is on the screen (see Tool.Covers).
func Covers(id string) bool {
	t, _ := Lookup(id)
	return t.Covers
}

// Label returns tool id's localized name, "" for an unknown id.
func Label(id string) string {
	tr := i18n.Current()
	switch id {
	case Capture:
		return i18n.Tr("区域截图")
	case CustomCapture:
		return i18n.Tr("自定义 / 延时截图")
	case CaptureCopy:
		return i18n.Tr("截图并复制")
	case LongShot:
		return i18n.Tr("滚动长截图")
	case Record:
		return i18n.Tr("区域录屏 / GIF")
	case OCR:
		return tr.ActionScreenshotOCR
	case SilentOCR:
		return tr.ActionSilentOCR
	case Translate:
		return tr.ActionScreenshotTranslate
	case InputTranslate:
		return tr.ActionInputTranslate
	case Pin:
		return i18n.Tr("贴图 (剪贴板)")
	case RestorePin:
		return i18n.Tr("恢复最近关闭贴图")
	case Whiteboard:
		return i18n.Tr("演示白板")
	case Clipboard:
		return tr.ActionClipboardHistory
	case Launcher:
		return tr.ActionQuickLauncher
	case FileSearch:
		return i18n.Tr("本地文件搜索")
	case Viewer:
		return i18n.Tr("打开看图器")
	case Stitch:
		return i18n.Tr("拼图工作台")
	case Compress:
		return i18n.Tr("图片压缩")
	case Workspace:
		return i18n.Tr("打开主工作台")
	}
	return ""
}

// Desc says in a line what tool id does.
func Desc(id string) string {
	switch id {
	case Capture:
		return i18n.Tr("框选区域或窗口，标注后保存、复制或贴到屏幕")
	case CustomCapture:
		return i18n.Tr("输入精确的区域或设置倒计时后再截图")
	case CaptureCopy:
		return i18n.Tr("截图时双击选区即复制到剪贴板")
	case LongShot:
		return i18n.Tr("框选区域后滚动页面，自动拼成长图")
	case Record:
		return i18n.Tr("框选区域录制视频或 GIF")
	case OCR:
		return i18n.Tr("框选屏幕区域，识别其中的文字")
	case SilentOCR:
		return i18n.Tr("框选后直接复制识别出的文字，不弹窗口")
	case Translate:
		return i18n.Tr("框选屏幕区域，识别并翻译其中的文字")
	case InputTranslate:
		return i18n.Tr("弹出输入框，输入或粘贴文字即译")
	case Pin:
		return i18n.Tr("把剪贴板里的图片或文字贴在屏幕最上层")
	case RestorePin:
		return i18n.Tr("重新打开最近关闭的贴图")
	case Whiteboard:
		return i18n.Tr("在屏幕上直接画笔标注，适合演示讲解")
	case Clipboard:
		return i18n.Tr("打开剪贴板历史面板，粘贴以前复制的内容")
	case Launcher:
		return i18n.Tr("搜索并启动应用、文件与命令")
	case FileSearch:
		return i18n.Tr("按文件名在本机快速查找文件")
	case Viewer:
		return i18n.Tr("打开看图器浏览图片")
	case Stitch:
		return i18n.Tr("把多张图片拼接、排版成一张")
	case Compress:
		return i18n.Tr("批量压缩图片体积")
	}
	return ""
}

// Action ids: the global hotkey actions, also their names in the log and their fields' names
// in the configuration (see config.Hotkeys.Field).
const (
	ActScreenshotOCR       = "screenshot_ocr"
	ActSilentOCR           = "silent_ocr"
	ActScreenshotTranslate = "screenshot_translate"
	ActSelectionTranslate  = "selection_translate"
	ActInputTranslate      = "input_translate"
	ActClipboardHistory    = "clipboard_history"
	ActInteractiveCapture  = "interactive_capture"
	ActCustomCapture       = "custom_capture"
	ActCaptureAndCopy      = "capture_and_copy"
	ActPinClipboard        = "pin_clipboard"
	ActRestoreClosedPin    = "restore_closed_pin"
	ActSwitchPinGroup      = "switch_pin_group"
	ActMinimizeToTray      = "minimize_to_tray"
	ActRestoreAllTray      = "restore_all_tray_windows"
	ActQuickLauncher       = "quick_launcher"
)

// Action describes a global hotkey action.
type Action struct {
	ID   string
	Tool string   // the tool it runs, "" for one that runs none
	icon icons.ID // for an action that runs no tool
}

// actions lists every action, in the order of their hotkey ids and of the settings page.
var actions = []Action{
	{ActScreenshotOCR, OCR, 0},
	{ActSilentOCR, SilentOCR, 0},
	{ActScreenshotTranslate, Translate, 0},
	{ActSelectionTranslate, "", icons.Cursor},
	{ActInputTranslate, InputTranslate, 0},
	{ActClipboardHistory, Clipboard, 0},
	{ActInteractiveCapture, Capture, 0},
	{ActCustomCapture, CustomCapture, 0},
	{ActCaptureAndCopy, CaptureCopy, 0},
	{ActPinClipboard, Pin, 0},
	{ActRestoreClosedPin, RestorePin, 0},
	{ActSwitchPinGroup, "", icons.Refresh},
	{ActMinimizeToTray, "", icons.Minimize},
	{ActRestoreAllTray, "", icons.Restore},
	{ActQuickLauncher, Launcher, 0},
}

// Actions returns every action, in the order of their hotkey ids. Don't modify it.
func Actions() []Action { return actions }

// LookupAction returns the action with id.
func LookupAction(id string) (Action, bool) {
	for _, a := range actions {
		if a.ID == id {
			return a, true
		}
	}
	return Action{}, false
}

// ActionOf returns the action that runs tool id, if one does.
func ActionOf(tool string) (Action, bool) {
	for _, a := range actions {
		if a.Tool != "" && a.Tool == tool {
			return a, true
		}
	}
	return Action{}, false
}

// Icon returns the action's icon: its tool's, if it runs one.
func (a Action) Icon() icons.ID {
	if a.Tool != "" {
		return Icon(a.Tool)
	}
	return a.icon
}

// Label returns the action's localized name: its tool's, if it runs one.
func (a Action) Label() string {
	if a.Tool != "" {
		return Label(a.Tool)
	}
	tr := i18n.Current()
	switch a.ID {
	case ActSelectionTranslate:
		return tr.ActionSelectionTranslate
	case ActSwitchPinGroup:
		return i18n.Tr("切换贴图分组")
	case ActMinimizeToTray:
		return tr.ActionMinimizeToTray
	case ActRestoreAllTray:
		return tr.ActionRestoreAllTray
	}
	return a.ID
}

// Covers reports whether the action works on what is on the screen (see Tool.Covers).
func (a Action) Covers() bool { return a.Tool != "" && Covers(a.Tool) }
