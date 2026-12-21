// Package selbar implements the Windows selection capture engine, mioclip.rules/v1
// compatible rule system, content detector, and toolbar anchor geometry.
package selbar

import (
	"slices"
	"strings"
)

// CaptureMode controls how text selection is captured for a specific application.
type CaptureMode string

const (
	CaptureModeDefault    CaptureMode = ""
	CaptureModePureUIA    CaptureMode = "pure_uia"
	CaptureModeDisabled   CaptureMode = "disabled"
	CaptureModeAggressive CaptureMode = "aggressive"
)

// NormalizeCaptureMode validates raw capture mode strings.
func NormalizeCaptureMode(raw string) CaptureMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pure_uia", "pureuia":
		return CaptureModePureUIA
	case "disabled", "silent", "off":
		return CaptureModeDisabled
	case "aggressive", "clipboard":
		return CaptureModeAggressive
	default:
		return CaptureModeDefault
	}
}

// AppRule is a user-defined per-application override (highest priority over rule packs).
type AppRule struct {
	Process string      `json:"process"`
	Mode    CaptureMode `json:"mode"`
	Enabled bool        `json:"enabled"`
}

// ActionID identifies one built-in action shown on the floating selection toolbar.
type ActionID string

const (
	ActionCopy       ActionID = "copy"
	ActionCut        ActionID = "cut"
	ActionPaste      ActionID = "paste"
	ActionTranslate  ActionID = "translate"
	ActionOpenURL    ActionID = "open_url"
	ActionOpenPath   ActionID = "open_path"
	ActionSendMail   ActionID = "send_mail"
	ActionWebSearch  ActionID = "web_search"
	ActionAISummarize ActionID = "ai_summarize"
	ActionAIPolish   ActionID = "ai_polish"
	ActionAIExplain  ActionID = "ai_explain"
)

// ActionItem configures one button's visibility and order on the selection toolbar.
type ActionItem struct {
	ID      ActionID `json:"id"`
	Enabled bool     `json:"enabled"`
}

// AIPreset defines a prompt template for one AI quick action on the selection toolbar.
type AIPreset struct {
	ID     ActionID `json:"id"`
	Title  string   `json:"title"`
	Prompt string   `json:"prompt"`
}

// ImportedPackInfo records metadata for one user-imported mioclip.rules/v1 JSON pack.
type ImportedPackInfo struct {
	FileName string `json:"file_name"`
	Enabled  bool   `json:"enabled"`
}

// Config configures the floating selection toolbar, capture engine, and local rules.
type Config struct {
	// Enabled turns on the global selection toolbar feature (off by default).
	Enabled bool `json:"enabled"`
	// AutoTrigger shows the toolbar automatically on drag/double-click/shift-click selection.
	AutoTrigger bool `json:"auto_trigger"`
	// HoldTrigger shows paste actions when holding the left button still in an editable field.
	HoldTrigger bool `json:"hold_trigger"`
	// HoldDelayMs is how long the left mouse button must remain still to trigger Hold.
	HoldDelayMs int `json:"hold_delay_ms"`
	// ClipboardFallback allows non-destructive Ctrl+C fallback when UIA returns no selection.
	ClipboardFallback bool `json:"clipboard_fallback"`
	// UseBuiltinRules enables the bundled MIT mioclip/mioclip-rules official seed pack.
	UseBuiltinRules bool `json:"use_builtin_rules"`
	// OffsetYDip adds extra vertical spacing (in logical DIP) between selection and toolbar.
	OffsetYDip int `json:"offset_y_dip"`
	// SearchURLTemplate formats web searches; `%s` is replaced by the URL-escaped query.
	SearchURLTemplate string `json:"search_url_template"`
	// Actions defines the ordered list of toolbar buttons and whether each is enabled.
	Actions []ActionItem `json:"actions,omitempty"`
	// AppRules defines user local application overrides (highest priority).
	AppRules []AppRule `json:"app_rules,omitempty"`
	// ExcludedWebsites defines user local website rules (exact, *.domain, path globs, !whitelist, regex:).
	ExcludedWebsites []string `json:"excluded_websites,omitempty"`
	// DisabledRuleIDs stores "<packID>/<ruleID>" keys toggled off by the user.
	DisabledRuleIDs []string `json:"disabled_rule_ids,omitempty"`
	// ImportedPacks lists user-imported mioclip.rules/v1 files under the app rules directory.
	ImportedPacks []ImportedPackInfo `json:"imported_packs,omitempty"`
}

// DefaultSearchURLTemplate is the default web search URL template.
const DefaultSearchURLTemplate = "https://www.bing.com/search?q=%s"

// DefaultActions returns the canonical default button order for the selection toolbar.
func DefaultActions() []ActionItem {
	return []ActionItem{
		{ID: ActionCopy, Enabled: true},
		{ID: ActionCut, Enabled: true},
		{ID: ActionPaste, Enabled: true},
		{ID: ActionTranslate, Enabled: true},
		{ID: ActionWebSearch, Enabled: true},
		{ID: ActionOpenURL, Enabled: true},
		{ID: ActionOpenPath, Enabled: true},
		{ID: ActionSendMail, Enabled: true},
		{ID: ActionAISummarize, Enabled: false},
		{ID: ActionAIPolish, Enabled: false},
		{ID: ActionAIExplain, Enabled: true},
	}
}

// DefaultAIPresets returns the built-in AI quick action prompts.
func DefaultAIPresets() []AIPreset {
	return []AIPreset{
		{
			ID:    ActionAISummarize,
			Title: "AI 总结",
			Prompt: "请用简洁清晰的要点总结以下内容，保留关键事实与结论，使用与原文相同的语言直接输出总结结果，不要加开场白：\n\n",
		},
		{
			ID:    ActionAIPolish,
			Title: "AI 润色",
			Prompt: "请润色以下文本，使其表达更自然流畅、准确专业，同时保留原意和语气，使用与原文相同的语言直接输出润色后的结果，不要附加解释：\n\n",
		},
		{
			ID:    ActionAIExplain,
			Title: "AI 解释",
			Prompt: "请用通俗清晰的方式解释以下内容（如果是代码、术语或外语短语，请说明其含义与上下文用法），使用简体中文直接回答：\n\n",
		},
	}
}

// LookupAIPreset returns the preset descriptor for id, if id is an AI quick action.
func LookupAIPreset(id ActionID) (AIPreset, bool) {
	for _, p := range DefaultAIPresets() {
		if p.ID == id {
			return p, true
		}
	}
	return AIPreset{}, false
}

// DefaultConfig returns the default selection toolbar configuration (disabled by default
// for zero-surprise upgrades, with safe defaults once enabled).
func DefaultConfig() Config {
	return Config{
		Enabled:           false,
		AutoTrigger:       true,
		HoldTrigger:       true,
		HoldDelayMs:       500,
		ClipboardFallback: true,
		UseBuiltinRules:   true,
		OffsetYDip:        0,
		SearchURLTemplate: DefaultSearchURLTemplate,
		Actions:           DefaultActions(),
	}
}

// Normalize fills missing defaults, clamps numeric ranges, and reconciles unknown/missing actions.
func (c *Config) Normalize() {
	if c == nil {
		return
	}
	if c.HoldDelayMs <= 0 {
		c.HoldDelayMs = 500
	}
	c.HoldDelayMs = min(2000, max(250, c.HoldDelayMs))
	c.OffsetYDip = min(40, max(-10, c.OffsetYDip))
	if strings.TrimSpace(c.SearchURLTemplate) == "" {
		c.SearchURLTemplate = DefaultSearchURLTemplate
	}
	c.Actions = NormalizeActions(c.Actions)
}

// NormalizeActions keeps known actions in user order, removes duplicates/unknowns,
// and appends any newly introduced default actions at the end.
func NormalizeActions(in []ActionItem) []ActionItem {
	defaults := DefaultActions()
	known := make(map[ActionID]ActionItem, len(defaults))
	for _, d := range defaults {
		known[d.ID] = d
	}
	if len(in) == 0 {
		return defaults
	}
	seen := make(map[ActionID]bool, len(defaults))
	out := make([]ActionItem, 0, len(defaults))
	for _, it := range in {
		if _, ok := known[it.ID]; !ok || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		out = append(out, it)
	}
	for _, d := range defaults {
		if !seen[d.ID] {
			out = append(out, d)
		}
	}
	return out
}

// MoveAction moves action id to target index (clamped) in items and returns a new slice.
func MoveAction(items []ActionItem, id ActionID, toIdx int) []ActionItem {
	norm := NormalizeActions(items)
	from := slices.IndexFunc(norm, func(a ActionItem) bool { return a.ID == id })
	if from < 0 {
		return norm
	}
	item := norm[from]
	without := append(slices.Clone(norm[:from]), norm[from+1:]...)
	if toIdx < 0 {
		toIdx = 0
	}
	if toIdx > len(without) {
		toIdx = len(without)
	}
	out := make([]ActionItem, 0, len(norm))
	out = append(out, without[:toIdx]...)
	out = append(out, item)
	out = append(out, without[toIdx:]...)
	return out
}
