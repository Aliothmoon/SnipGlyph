package selbar

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// SupportedRuleSchema is the declarative manifest format supported for offline compatibility
// with MIT-licensed mioclip.rules/v1 rule packs (https://github.com/mioclip/mioclip-rules).
const (
	SupportedRuleSchema = "mioclip.rules/v1"
	MaxRuleManifestSize = 2 * 1024 * 1024 // 2 MiB safety cap
	CurrentRuleAPIVer   = 1
)

// LocalizedText decodes either a plain JSON string or a `{ "zh": "...", "en": "..." }` map.
type LocalizedText struct {
	Plain string
	Zh    string
	En    string
}

func (lt *LocalizedText) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		lt.Plain = strings.TrimSpace(s)
		return nil
	}
	var m struct {
		Zh string `json:"zh"`
		En string `json:"en"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	lt.Zh = strings.TrimSpace(m.Zh)
	lt.En = strings.TrimSpace(m.En)
	return nil
}

func (lt LocalizedText) IsEmpty() bool {
	return lt.Plain == "" && lt.Zh == "" && lt.En == ""
}

// Resolve picks the localized label for Chinese or English UI.
func (lt LocalizedText) Resolve(english bool) string {
	if lt.Plain != "" {
		return lt.Plain
	}
	if english {
		if lt.En != "" {
			return lt.En
		}
		return lt.Zh
	}
	if lt.Zh != "" {
		return lt.Zh
	}
	return lt.En
}

// RuleKind classifies a rule inside a mioclip.rules/v1 manifest.
type RuleKind string

const (
	RuleKindWebsite RuleKind = "website"
	RuleKindApp     RuleKind = "app"
	RuleKindAdapter RuleKind = "adapter"
)

// UiaPolicy controls whether UI Automation probing runs for matched windows.
type UiaPolicy string

const (
	UiaPolicyDefault UiaPolicy = ""
	UiaPolicySkip    UiaPolicy = "skip"
)

// EditablePolicy controls editability probing for matched windows.
type EditablePolicy string

const (
	EditablePolicyDefault       EditablePolicy = ""
	EditablePolicyAlways        EditablePolicy = "always"
	EditablePolicyNever         EditablePolicy = "never"
	EditablePolicyWin32EditOnly EditablePolicy = "win32_edit_only"
	EditablePolicyClientCursors EditablePolicy = "client_cursors"
)

// CursorKind names cursor shapes recognized by EditablePolicyClientCursors.
type CursorKind string

const (
	CursorIbeam  CursorKind = "ibeam"
	CursorArrow  CursorKind = "arrow"
	CursorHidden CursorKind = "hidden"
	CursorCustom CursorKind = "custom"
)

// BarPlacePolicy overrides automatic above/below placement for matched windows.
type BarPlacePolicy string

const (
	BarPlaceAuto  BarPlacePolicy = ""
	BarPlaceBelow BarPlacePolicy = "below"
	BarPlaceAbove BarPlacePolicy = "above"
)

// CopyShortcut specifies the shortcut synthesized during clipboard capture or Copy.
type CopyShortcut string

const (
	CopyShortcutCtrlC      CopyShortcut = "ctrl+c"
	CopyShortcutCtrlInsert CopyShortcut = "ctrl+insert"
	CopyShortcutCtrlShiftC CopyShortcut = "ctrl+shift+c"
	CopyShortcutNone       CopyShortcut = "none"
)

// NormalizeCopyShortcut resolves canonical shortcut names and aliases.
func NormalizeCopyShortcut(raw string) (CopyShortcut, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "ctrl+c", "ctrl_c":
		return CopyShortcutCtrlC, true
	case "ctrl+insert", "ctrl_insert", "ctrl+ins", "ctrl_ins":
		return CopyShortcutCtrlInsert, true
	case "ctrl+shift+c", "ctrl_shift_c":
		return CopyShortcutCtrlShiftC, true
	case "none":
		return CopyShortcutNone, true
	default:
		return "", false
	}
}

// PasteShortcut specifies the shortcut synthesized during Paste.
type PasteShortcut string

const (
	PasteShortcutCtrlV       PasteShortcut = "ctrl+v"
	PasteShortcutShiftInsert PasteShortcut = "shift+insert"
	PasteShortcutCtrlShiftV  PasteShortcut = "ctrl+shift+v"
)

// NormalizePasteShortcut resolves canonical paste shortcut names and aliases.
func NormalizePasteShortcut(raw string) (PasteShortcut, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "ctrl+v", "ctrl_v":
		return PasteShortcutCtrlV, true
	case "shift+insert", "shift_insert", "shift+ins", "shift_ins":
		return PasteShortcutShiftInsert, true
	case "ctrl+shift+v", "ctrl_shift_v":
		return PasteShortcutCtrlShiftV, true
	default:
		return "", false
	}
}

// TriggerKind classifies the mouse gesture that initiated selection capture.
type TriggerKind string

const (
	TriggerDrag        TriggerKind = "drag"
	TriggerDoubleClick TriggerKind = "double_click"
	TriggerShiftClick  TriggerKind = "shift_click"
	TriggerHold        TriggerKind = "hold"
)

// WindowInsets defines logical 96-DPI insets from a root window's client edges.
type WindowInsets struct {
	Top    int `json:"top"`
	Right  int `json:"right"`
	Bottom int `json:"bottom"`
	Left   int `json:"left"`
}

func (in WindowInsets) IsZero() bool {
	return in.Top == 0 && in.Right == 0 && in.Bottom == 0 && in.Left == 0
}

func (in WindowInsets) HasNegative() bool {
	return in.Top < 0 || in.Right < 0 || in.Bottom < 0 || in.Left < 0
}

// WindowSnapshot holds metadata sampled from a Win32 window for rule matching.
type WindowSnapshot struct {
	Process       string
	ClassName     string
	RootClassName string
	Title         string
}

// RuleMatchClause is one conjunction of positive and negative window conditions.
type RuleMatchClause struct {
	Process            []string `json:"process"`
	WindowClass        []string `json:"windowClass"`
	WindowTitle        []string `json:"windowTitle"`
	ExcludeProcess     []string `json:"excludeProcess"`
	ExcludeWindowClass []string `json:"excludeWindowClass"`
	ExcludeWindowTitle []string `json:"excludeWindowTitle"`
}

func hasAnyNonEmpty(list []string) bool {
	for _, s := range list {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// IsEmpty requires at least one positive condition so a negative-only filter never matches the whole OS.
func (c RuleMatchClause) IsEmpty() bool {
	return !hasAnyNonEmpty(c.Process) && !hasAnyNonEmpty(c.WindowClass) && !hasAnyNonEmpty(c.WindowTitle)
}

// Matches tests whether snap satisfies all positive conditions and violates none of the exclusions.
func (c RuleMatchClause) Matches(snap WindowSnapshot) bool {
	if c.IsEmpty() {
		return false
	}
	if hasAnyNonEmpty(c.Process) && !MatchProcessPatterns(snap.Process, c.Process) {
		return false
	}
	if hasAnyNonEmpty(c.WindowClass) && !snapClassMatches(snap, c.WindowClass) {
		return false
	}
	if hasAnyNonEmpty(c.WindowTitle) && !matchValueList(snap.Title, c.WindowTitle) {
		return false
	}
	if hasAnyNonEmpty(c.ExcludeProcess) && MatchProcessPatterns(snap.Process, c.ExcludeProcess) {
		return false
	}
	if hasAnyNonEmpty(c.ExcludeWindowClass) && snapClassMatches(snap, c.ExcludeWindowClass) {
		return false
	}
	if hasAnyNonEmpty(c.ExcludeWindowTitle) && matchValueList(snap.Title, c.ExcludeWindowTitle) {
		return false
	}
	return true
}

func snapClassMatches(snap WindowSnapshot, patterns []string) bool {
	return matchValueList(snap.ClassName, patterns) || matchValueList(snap.RootClassName, patterns)
}

func matchValueList(val string, patterns []string) bool {
	clean := strings.TrimSpace(val)
	if clean == "" {
		return false
	}
	for _, raw := range patterns {
		pat := strings.TrimSpace(raw)
		if pat == "" {
			continue
		}
		if strings.ContainsAny(pat, "*?") {
			if GlobMatchFold(pat, clean) {
				return true
			}
		} else if strings.EqualFold(clean, pat) {
			return true
		}
	}
	return false
}

// MatchProcessPatterns matches an executable basename (case-insensitive, `.exe` optional) against patterns.
func MatchProcessPatterns(process string, patterns []string) bool {
	clean := strings.ToLower(strings.TrimSpace(filepath.Base(process)))
	if clean == "" || clean == "." || clean == string(filepath.Separator) {
		return false
	}
	stem := strings.TrimSuffix(clean, ".exe")
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		patStem := strings.TrimSuffix(pat, ".exe")
		if strings.ContainsAny(pat, "*?") {
			if GlobMatchFold(pat, clean) || GlobMatchFold(patStem, stem) {
				return true
			}
		} else if clean == pat || stem == patStem {
			return true
		}
	}
	return false
}

// GlobMatchFold performs case-insensitive `*` and `?` wildcard matching over UTF-8 runes.
func GlobMatchFold(pattern, text string) bool {
	p := []rune(strings.ToLower(pattern))
	t := []rune(strings.ToLower(text))
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0
	for ti < len(t) {
		if pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]) {
			pi++
			ti++
		} else if pi < len(p) && p[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// RuleMatcher decodes either a single RuleMatchClause object or an OR array of clauses.
type RuleMatcher struct {
	Clauses []RuleMatchClause
}

func (m *RuleMatcher) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		m.Clauses = nil
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		return json.Unmarshal(data, &m.Clauses)
	}
	var single RuleMatchClause
	if err := json.Unmarshal(data, &single); err != nil {
		return err
	}
	m.Clauses = []RuleMatchClause{single}
	return nil
}

func (m RuleMatcher) IsEmpty() bool {
	if len(m.Clauses) == 0 {
		return true
	}
	for _, c := range m.Clauses {
		if !c.IsEmpty() {
			return false
		}
	}
	return true
}

func (m RuleMatcher) Matches(snap WindowSnapshot) bool {
	for _, c := range m.Clauses {
		if c.Matches(snap) {
			return true
		}
	}
	return false
}

// Summary produces a compact human-readable description of the matcher for settings UI.
func (m RuleMatcher) Summary() string {
	var procs []string
	var classCount, titleCount int
	for _, c := range m.Clauses {
		procs = append(procs, c.Process...)
		classCount += len(c.WindowClass)
		titleCount += len(c.WindowTitle)
	}
	var parts []string
	if len(procs) == 1 {
		parts = append(parts, procs[0])
	} else if len(procs) > 1 {
		parts = append(parts, fmt.Sprintf("%s +%d", procs[0], len(procs)-1))
	}
	if classCount > 0 {
		parts = append(parts, fmt.Sprintf("%d class", classCount))
	}
	if titleCount > 0 {
		parts = append(parts, fmt.Sprintf("%d title", titleCount))
	}
	return strings.Join(parts, " · ")
}

// AdapterSpec configures per-window capture, editability, shortcut, and browser behavior.
type AdapterSpec struct {
	Mode            string        `json:"mode"`
	Uia             string        `json:"uia"`
	Editable        string        `json:"editable"`
	EditableCursors []string      `json:"editableCursors"`
	ClientAreaOnly  *bool         `json:"clientAreaOnly"`
	ClientInsets    *WindowInsets `json:"clientInsets"`
	SuppressNonIB   *bool         `json:"suppressNonIbeam"`
	CursorExempt    *bool         `json:"cursorExempt"`
	DisableTriggers []string      `json:"disableTriggers"`
	StagedWriteMs   *int          `json:"stagedWriteMs"`
	AutoCopyMs      *int          `json:"autoCopyMs"`
	AllowCtrlC      *bool         `json:"allowCtrlC"`
	AllowDeferred   *bool         `json:"allowDeferred"`
	CopyShortcut    string        `json:"copyShortcut"`
	PasteShortcut   string        `json:"pasteShortcut"`
	PasteSettleMs   *int          `json:"pasteSettleMs"`
	IsBrowser       bool          `json:"isBrowser"`
	PreferPlace     string        `json:"preferPlace"`
	AddressBarIDs   []string      `json:"addressBarIds"`
	TitleSuffixes   []string      `json:"titleSuffixes"`
}

// RawRuleItem mirrors one entry in a `mioclip.rules/v1` manifest.
type RawRuleItem struct {
	ID               string        `json:"id"`
	Name             LocalizedText `json:"name"`
	Description      LocalizedText `json:"description"`
	Kind             string        `json:"kind"`
	Platforms        []string      `json:"platforms"`
	APIVersion       int           `json:"apiVersion"`
	MinAppVersion    string        `json:"minAppVersion"`
	EnabledByDefault *bool         `json:"enabledByDefault"`
	Priority         int           `json:"priority"`
	Patterns         []string      `json:"patterns"`
	Match            *RuleMatcher  `json:"match"`
	Mode             string        `json:"mode"`
	Adapter          *AdapterSpec  `json:"adapter"`
}

// RawRuleManifest mirrors the top-level JSON structure of `mioclip.rules/v1`.
type RawRuleManifest struct {
	Schema        string        `json:"schema"`
	ID            string        `json:"id"`
	Name          LocalizedText `json:"name"`
	Description   LocalizedText `json:"description"`
	Author        string        `json:"author"`
	Homepage      string        `json:"homepage"`
	Version       string        `json:"version"`
	UpdatedAt     string        `json:"updatedAt"`
	MinAppVersion string        `json:"minAppVersion"`
	TTLSec        int64         `json:"ttlSec"`
	Platforms     []string      `json:"platforms"`
	Rules         []RawRuleItem `json:"rules"`
}

// RuleSupportStatus tracks forward-compatibility isolation for individual rule entries.
type RuleSupportStatus string

const (
	RuleStatusSupported       RuleSupportStatus = "supported"
	RuleStatusUpgradeRequired RuleSupportStatus = "upgrade_required"
	RuleStatusUnsupported     RuleSupportStatus = "unsupported"
)

// ResolvedRuleItem is a validated rule item ready for compilation and UI display.
type ResolvedRuleItem struct {
	PackID           string
	ID               string
	Name             LocalizedText
	Description      LocalizedText
	Kind             RuleKind
	Priority         int
	EnabledByDefault bool
	Enabled          bool
	Status           RuleSupportStatus
	CompatReason     string
	Patterns         []string
	Matcher          *RuleMatcher
	Mode             CaptureMode
	Adapter          *NormalizedAdapter
}

// Key returns the unique toggle key `<packID>/<ruleID>`.
func (r ResolvedRuleItem) Key() string {
	return r.PackID + "/" + r.ID
}

// IsActive reports whether this rule should take effect at runtime.
func (r ResolvedRuleItem) IsActive() bool {
	return r.Enabled && r.Status == RuleStatusSupported
}

// NormalizedAdapter holds validated typed fields parsed from AdapterSpec.
type NormalizedAdapter struct {
	Mode            CaptureMode
	Uia             UiaPolicy
	Editable        EditablePolicy
	EditableCursors []CursorKind
	ClientAreaOnly  *bool
	ClientInsets    *WindowInsets
	SuppressNonIB   *bool
	CursorExempt    *bool
	DisableTriggers []TriggerKind
	StagedWriteMs   *int
	AutoCopyMs      *int
	AllowCtrlC      *bool
	AllowDeferred   *bool
	CopyShortcut    *CopyShortcut
	PasteShortcut   *PasteShortcut
	PasteSettleMs   *int
	IsBrowser       bool
	PreferPlace     BarPlacePolicy
	AddressBarIDs   []string
	TitleSuffixes   []string
}

// ResolvedManifest is a validated mioclip.rules/v1 manifest ready for compilation.
type ResolvedManifest struct {
	Schema      string
	ID          string
	Name        LocalizedText
	Description LocalizedText
	Author      string
	Version     string
	UpdatedAt   string
	Items       []ResolvedRuleItem
}

var validIdentifierRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// ParseManifest parses and validates a `mioclip.rules/v1` JSON document with per-rule
// forward-compatibility isolation and Windows platform filtering.
func ParseManifest(data []byte) (*ResolvedManifest, error) {
	if len(data) > MaxRuleManifestSize {
		return nil, fmt.Errorf("rule manifest exceeds %d bytes limit", MaxRuleManifestSize)
	}
	var raw RawRuleManifest
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("invalid rule manifest JSON: %w", err)
	}
	schema := strings.TrimSpace(raw.Schema)
	if !strings.HasPrefix(schema, "mioclip.rules/v") {
		return nil, fmt.Errorf("unsupported rule schema %q (expected %q)", schema, SupportedRuleSchema)
	}
	verStr := strings.TrimPrefix(schema, "mioclip.rules/v")
	verNum, err := strconv.Atoi(verStr)
	if err != nil || verNum <= 0 {
		return nil, fmt.Errorf("invalid rule schema version %q", schema)
	}
	if verNum > 1 {
		return nil, fmt.Errorf("rule manifest schema %q requires a newer version", schema)
	}
	id := strings.TrimSpace(raw.ID)
	if id == "" {
		return nil, errors.New("rule manifest missing required field 'id'")
	}
	if !validIdentifierRe.MatchString(id) {
		return nil, fmt.Errorf("invalid rule manifest id %q", id)
	}
	if raw.Name.IsEmpty() {
		return nil, errors.New("rule manifest missing required field 'name'")
	}

	manifestPlatforms := parsePlatforms(raw.Platforms)
	out := &ResolvedManifest{
		Schema:      schema,
		ID:          id,
		Name:        raw.Name,
		Description: raw.Description,
		Author:      strings.TrimSpace(raw.Author),
		Version:     strings.TrimSpace(raw.Version),
		UpdatedAt:   strings.TrimSpace(raw.UpdatedAt),
		Items:       make([]ResolvedRuleItem, 0, len(raw.Rules)),
	}

	seenIDs := make(map[string]bool, len(raw.Rules))
	for i, rr := range raw.Rules {
		rid := strings.TrimSpace(rr.ID)
		if rid == "" {
			rid = fmt.Sprintf("rule-%d", i+1)
		}
		if seenIDs[rid] {
			continue
		}
		seenIDs[rid] = true

		enabledDefault := true
		if rr.EnabledByDefault != nil {
			enabledDefault = *rr.EnabledByDefault
		}

		item := ResolvedRuleItem{
			PackID:           id,
			ID:               rid,
			Name:             rr.Name,
			Description:      rr.Description,
			Priority:         rr.Priority,
			EnabledByDefault: enabledDefault,
			Enabled:          enabledDefault,
			Status:           RuleStatusSupported,
		}

		apiVer := rr.APIVersion
		if apiVer == 0 {
			apiVer = 1
		}
		if apiVer > CurrentRuleAPIVer {
			item.Status = RuleStatusUpgradeRequired
			item.CompatReason = fmt.Sprintf("requires apiVersion %d", apiVer)
			out.Items = append(out.Items, item)
			continue
		}

		kind := RuleKind(strings.ToLower(strings.TrimSpace(rr.Kind)))
		item.Kind = kind
		if !ruleAppliesToWindows(kind, rr.Platforms, manifestPlatforms) {
			continue
		}

		switch kind {
		case RuleKindWebsite:
			var pats []string
			for _, p := range rr.Patterns {
				if clean := strings.TrimSpace(p); clean != "" {
					pats = append(pats, clean)
				}
			}
			if len(pats) == 0 {
				item.Status = RuleStatusUnsupported
				item.CompatReason = "empty website patterns"
			}
			item.Patterns = pats

		case RuleKindApp:
			if rr.Match == nil || rr.Match.IsEmpty() {
				item.Status = RuleStatusUnsupported
				item.CompatReason = "missing match clause"
			} else {
				item.Matcher = rr.Match
			}
			mode := NormalizeCaptureMode(rr.Mode)
			if mode == CaptureModeDefault {
				item.Status = RuleStatusUpgradeRequired
				item.CompatReason = fmt.Sprintf("unknown capture mode %q", rr.Mode)
			} else {
				item.Mode = mode
			}

		case RuleKindAdapter:
			if rr.Match == nil || rr.Match.IsEmpty() {
				item.Status = RuleStatusUnsupported
				item.CompatReason = "missing match clause"
			} else {
				item.Matcher = rr.Match
			}
			if rr.Adapter == nil {
				item.Status = RuleStatusUnsupported
				item.CompatReason = "missing adapter body"
			} else {
				norm, status, reason := normalizeAdapter(rr.Adapter)
				item.Adapter = norm
				if norm != nil && norm.Mode != CaptureModeDefault {
					item.Mode = norm.Mode
				}
				if status != RuleStatusSupported {
					item.Status = status
					item.CompatReason = reason
				}
			}

		default:
			item.Status = RuleStatusUpgradeRequired
			item.CompatReason = fmt.Sprintf("unknown rule kind %q", rr.Kind)
		}

		out.Items = append(out.Items, item)
	}
	return out, nil
}

func parsePlatforms(list []string) []string {
	var out []string
	for _, p := range list {
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "windows", "win", "win32":
			out = append(out, "windows")
		case "macos", "mac", "darwin", "osx":
			out = append(out, "macos")
		case "linux":
			out = append(out, "linux")
		}
	}
	return out
}

func ruleAppliesToWindows(kind RuleKind, rulePlats, manifestPlats []string) bool {
	if len(rulePlats) > 0 {
		for _, p := range parsePlatforms(rulePlats) {
			if p == "windows" {
				return true
			}
		}
		return false
	}
	if len(manifestPlats) > 0 {
		for _, p := range manifestPlats {
			if p == "windows" {
				return true
			}
		}
		return false
	}
	// Default per spec: website rules apply to all platforms, app/adapter default to windows.
	_ = kind
	return true
}

func normalizeAdapter(raw *AdapterSpec) (*NormalizedAdapter, RuleSupportStatus, string) {
	out := &NormalizedAdapter{
		ClientAreaOnly: raw.ClientAreaOnly,
		SuppressNonIB:  raw.SuppressNonIB,
		CursorExempt:   raw.CursorExempt,
		StagedWriteMs:  raw.StagedWriteMs,
		AutoCopyMs:     raw.AutoCopyMs,
		AllowCtrlC:     raw.AllowCtrlC,
		AllowDeferred:  raw.AllowDeferred,
		IsBrowser:      raw.IsBrowser,
		AddressBarIDs:  append([]string(nil), raw.AddressBarIDs...),
		TitleSuffixes:  append([]string(nil), raw.TitleSuffixes...),
	}
	if strings.TrimSpace(raw.Mode) != "" {
		m := NormalizeCaptureMode(raw.Mode)
		if m == CaptureModeDefault {
			return nil, RuleStatusUpgradeRequired, fmt.Sprintf("unknown adapter mode %q", raw.Mode)
		}
		out.Mode = m
	}
	switch strings.ToLower(strings.TrimSpace(raw.Uia)) {
	case "", "default":
		out.Uia = UiaPolicyDefault
	case "skip":
		out.Uia = UiaPolicySkip
	default:
		return nil, RuleStatusUpgradeRequired, fmt.Sprintf("unknown uia policy %q", raw.Uia)
	}
	switch strings.ToLower(strings.TrimSpace(raw.Editable)) {
	case "", "default":
		out.Editable = EditablePolicyDefault
	case "always":
		out.Editable = EditablePolicyAlways
	case "never":
		out.Editable = EditablePolicyNever
	case "win32_edit_only":
		out.Editable = EditablePolicyWin32EditOnly
	case "client_cursors":
		out.Editable = EditablePolicyClientCursors
	default:
		return nil, RuleStatusUpgradeRequired, fmt.Sprintf("unknown editable policy %q", raw.Editable)
	}
	for _, rc := range raw.EditableCursors {
		switch strings.ToLower(strings.TrimSpace(rc)) {
		case "ibeam":
			out.EditableCursors = append(out.EditableCursors, CursorIbeam)
		case "arrow":
			out.EditableCursors = append(out.EditableCursors, CursorArrow)
		case "hidden":
			out.EditableCursors = append(out.EditableCursors, CursorHidden)
		case "custom":
			out.EditableCursors = append(out.EditableCursors, CursorCustom)
		default:
			return nil, RuleStatusUpgradeRequired, fmt.Sprintf("unknown cursor kind %q", rc)
		}
	}
	if raw.ClientInsets != nil {
		if raw.ClientInsets.HasNegative() {
			return nil, RuleStatusUnsupported, "negative clientInsets"
		}
		cp := *raw.ClientInsets
		out.ClientInsets = &cp
	}
	for _, rt := range raw.DisableTriggers {
		switch strings.ToLower(strings.TrimSpace(rt)) {
		case "drag":
			out.DisableTriggers = append(out.DisableTriggers, TriggerDrag)
		case "double_click":
			out.DisableTriggers = append(out.DisableTriggers, TriggerDoubleClick)
		case "shift_click":
			out.DisableTriggers = append(out.DisableTriggers, TriggerShiftClick)
		case "hold":
			out.DisableTriggers = append(out.DisableTriggers, TriggerHold)
		default:
			return nil, RuleStatusUpgradeRequired, fmt.Sprintf("unknown trigger %q", rt)
		}
	}
	if strings.TrimSpace(raw.CopyShortcut) != "" {
		cs, ok := NormalizeCopyShortcut(raw.CopyShortcut)
		if !ok {
			return nil, RuleStatusUpgradeRequired, fmt.Sprintf("unknown copyShortcut %q", raw.CopyShortcut)
		}
		out.CopyShortcut = &cs
	}
	if strings.TrimSpace(raw.PasteShortcut) != "" {
		ps, ok := NormalizePasteShortcut(raw.PasteShortcut)
		if !ok {
			return nil, RuleStatusUpgradeRequired, fmt.Sprintf("unknown pasteShortcut %q", raw.PasteShortcut)
		}
		out.PasteShortcut = &ps
	}
	if raw.PasteSettleMs != nil {
		ms := *raw.PasteSettleMs
		if ms < 10 || ms > 2000 {
			return nil, RuleStatusUnsupported, "pasteSettleMs out of range (10..2000)"
		}
		out.PasteSettleMs = &ms
	}
	switch strings.ToLower(strings.TrimSpace(raw.PreferPlace)) {
	case "", "auto":
		out.PreferPlace = BarPlaceAuto
	case "below":
		out.PreferPlace = BarPlaceBelow
	case "above":
		out.PreferPlace = BarPlaceAbove
	default:
		return nil, RuleStatusUpgradeRequired, fmt.Sprintf("unknown preferPlace %q", raw.PreferPlace)
	}
	return out, RuleStatusSupported, ""
}
