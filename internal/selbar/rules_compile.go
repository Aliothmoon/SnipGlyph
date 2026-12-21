package selbar

import (
	_ "embed"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

// builtinOfficialRulesJSON embeds the MIT-licensed official rule seed from
// https://github.com/mioclip/mioclip-rules (Copyright (c) 2026 MioClip Contributors, MIT License).
//
//go:embed rules_seed.json
var builtinOfficialRulesJSON []byte

// BuiltinOfficialManifest parses and returns the bundled MIT mioclip.rules/v1 official rule pack.
func BuiltinOfficialManifest() (*ResolvedManifest, error) {
	return ParseManifest(builtinOfficialRulesJSON)
}

// LoadRulePacks loads the optional bundled official pack plus all enabled user-imported JSON packs
// from rulesDir, applying cfg.DisabledRuleIDs toggles.
func LoadRulePacks(cfg Config, rulesDir string) ([]*ResolvedManifest, []string) {
	var packs []*ResolvedManifest
	var warnings []string

	disabledSet := make(map[string]bool, len(cfg.DisabledRuleIDs))
	for _, k := range cfg.DisabledRuleIDs {
		disabledSet[strings.TrimSpace(k)] = true
	}

	applyDisabled := func(m *ResolvedManifest) {
		for i := range m.Items {
			if disabledSet[m.Items[i].Key()] {
				m.Items[i].Enabled = false
			}
		}
	}

	if cfg.UseBuiltinRules {
		if m, err := BuiltinOfficialManifest(); err == nil {
			applyDisabled(m)
			packs = append(packs, m)
		} else {
			warnings = append(warnings, "builtin official rules: "+err.Error())
		}
	}

	if rulesDir != "" {
		for _, imp := range cfg.ImportedPacks {
			if !imp.Enabled || strings.TrimSpace(imp.FileName) == "" {
				continue
			}
			// Guard against path traversal: only allow bare file names under rulesDir.
			base := filepath.Base(imp.FileName)
			if base != imp.FileName || base == "." || base == ".." {
				warnings = append(warnings, "invalid imported pack name: "+imp.FileName)
				continue
			}
			data, err := os.ReadFile(filepath.Join(rulesDir, base))
			if err != nil {
				warnings = append(warnings, base+": "+err.Error())
				continue
			}
			m, err := ParseManifest(data)
			if err != nil {
				warnings = append(warnings, base+": "+err.Error())
				continue
			}
			applyDisabled(m)
			packs = append(packs, m)
		}
	}
	return packs, warnings
}

// EffectiveProfile is the merged runtime capture, editability, shortcut, and browser policy
// resolved for a foreground/target window.
type EffectiveProfile struct {
	Mode            CaptureMode
	UiaSkip         bool
	Editable        EditablePolicy
	EditableCursors []CursorKind
	ClientAreaOnly  bool
	ClientInsets    WindowInsets
	SuppressNonIB   bool
	CursorExempt    bool
	DisableTriggers []TriggerKind
	StagedWriteMs   int
	AutoCopyMs      int
	AllowCtrlC      bool
	AllowDeferred   bool
	CopyShortcut    CopyShortcut
	PasteShortcut   PasteShortcut
	PasteSettleMs   int
	IsBrowser       bool
	PreferPlace     BarPlacePolicy
	AddressBarIDs   []string
	TitleSuffixes   []string
}

// DefaultEffectiveProfile returns the neutral fallback policy when no rules match.
func DefaultEffectiveProfile() EffectiveProfile {
	return EffectiveProfile{
		AllowCtrlC:    true,
		AllowDeferred: true,
		CopyShortcut:  CopyShortcutCtrlC,
		PasteShortcut: PasteShortcutCtrlV,
		PasteSettleMs: 150,
	}
}

// IsTriggerDisabled reports whether kind is suppressed for the matched window.
func (p EffectiveProfile) IsTriggerDisabled(kind TriggerKind) bool {
	return slices.Contains(p.DisableTriggers, kind)
}

type compiledAppRule struct {
	priority int
	matcher  RuleMatcher
	mode     CaptureMode
	adapter  *NormalizedAdapter
}

// CompiledRules merges local user overrides with active rule packs for fast matching.
type CompiledRules struct {
	localApps       []AppRule
	packRules       []compiledAppRule
	websitePatterns []string
	activeRuleCount int
}

// CompileRules compiles local user rules and resolved rule packs into an immutable lookup set.
func CompileRules(localApps []AppRule, localWebsites []string, packs []*ResolvedManifest) *CompiledRules {
	cr := &CompiledRules{}
	for _, r := range localApps {
		if r.Enabled && strings.TrimSpace(r.Process) != "" && r.Mode != CaptureModeDefault {
			cr.localApps = append(cr.localApps, r)
		}
	}
	for _, s := range localWebsites {
		if clean := strings.TrimSpace(s); clean != "" {
			cr.websitePatterns = append(cr.websitePatterns, clean)
		}
	}
	activePackItems := 0
	for _, pack := range packs {
		if pack == nil {
			continue
		}
		for _, item := range pack.Items {
			if !item.IsActive() {
				continue
			}
			activePackItems++
			switch item.Kind {
			case RuleKindWebsite:
				for _, p := range item.Patterns {
					if clean := strings.TrimSpace(p); clean != "" {
						cr.websitePatterns = append(cr.websitePatterns, clean)
					}
				}
			case RuleKindApp, RuleKindAdapter:
				if item.Matcher != nil && !item.Matcher.IsEmpty() {
					cr.packRules = append(cr.packRules, compiledAppRule{
						priority: item.Priority,
						matcher:  *item.Matcher,
						mode:     item.Mode,
						adapter:  item.Adapter,
					})
				}
			}
		}
	}
	// Highest explicit priority wins first; stable sort preserves manifest declaration order on ties.
	sort.SliceStable(cr.packRules, func(i, j int) bool {
		return cr.packRules[i].priority > cr.packRules[j].priority
	})
	cr.activeRuleCount = len(cr.localApps) + len(cr.websitePatterns) + activePackItems
	return cr
}

// ActiveRuleCount returns the count of active local and pack rules.
func (cr *CompiledRules) ActiveRuleCount() int {
	if cr == nil {
		return 0
	}
	return cr.activeRuleCount
}

// WebsitePatterns returns all merged website exclusion/whitelist patterns.
func (cr *CompiledRules) WebsitePatterns() []string {
	if cr == nil {
		return nil
	}
	return cr.websitePatterns
}

func (cr *CompiledRules) matchLocalAppMode(process string) CaptureMode {
	if cr == nil {
		return CaptureModeDefault
	}
	for _, r := range cr.localApps {
		if MatchProcessPatterns(process, []string{r.Process}) {
			return r.Mode
		}
	}
	return CaptureModeDefault
}

// ResolveProfile merges local overrides and priority-ordered rule packs across foreground,
// trigger, hover point, drag start, and drag end window snapshots.
func (cr *CompiledRules) ResolveProfile(fg WindowSnapshot, trigger, point, start, end *WindowSnapshot) EffectiveProfile {
	prof := DefaultEffectiveProfile()
	if cr == nil {
		return prof
	}
	prof.Mode = cr.matchLocalAppMode(fg.Process)

	var (
		uiaDecided       bool
		suppressDecided  bool
		cursorExemptSet  bool
		clientAreaSet    bool
		deferredSet      bool
		copyPolicySet    bool
		pasteShortcutSet bool
		pasteSettleSet   bool
		insetsDecided    bool
		stagedSet        bool
		autoCopySet      bool
	)

	matchAny := func(m RuleMatcher, snaps ...*WindowSnapshot) bool {
		for _, s := range snaps {
			if s != nil && m.Matches(*s) {
				return true
			}
		}
		return false
	}

	for _, entry := range cr.packRules {
		fgMatch := entry.matcher.Matches(fg)

		if entry.adapter != nil {
			if entry.adapter.SuppressNonIB != nil && !suppressDecided {
				if fgMatch || matchAny(entry.matcher, trigger, start, end) {
					prof.SuppressNonIB = *entry.adapter.SuppressNonIB
					suppressDecided = true
				}
			}
			if entry.adapter.Editable == EditablePolicyNever {
				if fgMatch || matchAny(entry.matcher, trigger, point) {
					prof.Editable = EditablePolicyNever
				}
			}
		}

		if !fgMatch {
			continue
		}

		if prof.Mode == CaptureModeDefault && entry.mode != CaptureModeDefault {
			prof.Mode = entry.mode
		}

		spec := entry.adapter
		if spec == nil {
			continue
		}

		if !uiaDecided && spec.Uia != UiaPolicyDefault {
			prof.UiaSkip = spec.Uia == UiaPolicySkip
			uiaDecided = true
		}
		if !cursorExemptSet && spec.CursorExempt != nil {
			prof.CursorExempt = *spec.CursorExempt
			cursorExemptSet = true
		}
		if !clientAreaSet && spec.ClientAreaOnly != nil {
			prof.ClientAreaOnly = *spec.ClientAreaOnly
			clientAreaSet = true
		}
		if !deferredSet && spec.AllowDeferred != nil {
			prof.AllowDeferred = *spec.AllowDeferred
			deferredSet = true
		}
		if !copyPolicySet && (spec.AllowCtrlC != nil || spec.CopyShortcut != nil) {
			copyPolicySet = true
			if (spec.AllowCtrlC != nil && !*spec.AllowCtrlC) ||
				(spec.CopyShortcut != nil && *spec.CopyShortcut == CopyShortcutNone) {
				prof.AllowCtrlC = false
				prof.CopyShortcut = CopyShortcutNone
			} else {
				prof.AllowCtrlC = true
				if spec.CopyShortcut != nil {
					prof.CopyShortcut = *spec.CopyShortcut
				} else {
					prof.CopyShortcut = CopyShortcutCtrlC
				}
			}
		}
		if !pasteShortcutSet && spec.PasteShortcut != nil {
			prof.PasteShortcut = *spec.PasteShortcut
			pasteShortcutSet = true
		}
		if !pasteSettleSet && spec.PasteSettleMs != nil {
			prof.PasteSettleMs = *spec.PasteSettleMs
			pasteSettleSet = true
		}
		if !insetsDecided && spec.ClientInsets != nil {
			prof.ClientInsets = *spec.ClientInsets
			insetsDecided = true
		}
		for _, tk := range spec.DisableTriggers {
			if !slices.Contains(prof.DisableTriggers, tk) {
				prof.DisableTriggers = append(prof.DisableTriggers, tk)
			}
		}
		if spec.IsBrowser {
			prof.IsBrowser = true
			prof.AddressBarIDs = append(prof.AddressBarIDs, spec.AddressBarIDs...)
			prof.TitleSuffixes = append(prof.TitleSuffixes, spec.TitleSuffixes...)
		}
		if !stagedSet && spec.StagedWriteMs != nil {
			prof.StagedWriteMs = *spec.StagedWriteMs
			stagedSet = true
		}
		if !autoCopySet && spec.AutoCopyMs != nil {
			prof.AutoCopyMs = *spec.AutoCopyMs
			autoCopySet = true
		}
		if prof.PreferPlace == BarPlaceAuto && spec.PreferPlace != BarPlaceAuto {
			prof.PreferPlace = spec.PreferPlace
		}
		if prof.Editable == EditablePolicyDefault && spec.Editable != EditablePolicyDefault {
			prof.Editable = spec.Editable
			if spec.Editable == EditablePolicyClientCursors {
				prof.EditableCursors = append([]CursorKind(nil), spec.EditableCursors...)
			}
		}
	}

	return prof
}

// ---------- Website exclusion & whitelist matching ----------

const maxRegexCacheEntries = 256

var (
	regexCacheMu sync.Mutex
	regexCache   = make(map[string]*regexp.Regexp)
)

func compileCachedRegex(expr string) *regexp.Regexp {
	regexCacheMu.Lock()
	defer regexCacheMu.Unlock()
	if re, ok := regexCache[expr]; ok {
		return re
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil
	}
	if len(regexCache) >= maxRegexCacheEntries {
		clear(regexCache)
	}
	regexCache[expr] = re
	return re
}

// IsWebsiteExcluded checks whether rawURL (or browser windowTitle fallback after stripping
// titleSuffixes) should be silenced by website rules.
// Two-pass evaluation: `!` whitelist exceptions always outrank exclusions.
func (cr *CompiledRules) IsWebsiteExcluded(rawURL, windowTitle string, titleSuffixes []string) bool {
	if cr == nil || len(cr.websitePatterns) == 0 {
		return false
	}
	return IsWebsiteExcludedByPatterns(cr.websitePatterns, rawURL, windowTitle, titleSuffixes)
}

// IsWebsiteExcludedByPatterns evaluates website rules with `!` whitelist precedence.
func IsWebsiteExcludedByPatterns(patterns []string, rawURL, windowTitle string, titleSuffixes []string) bool {
	if len(patterns) == 0 {
		return false
	}
	normURL, host, hostAndPath := normalizeMatchURL(rawURL)
	cleanTitle := stripBrowserTitleSuffix(windowTitle, titleSuffixes)
	if normURL == "" && cleanTitle == "" {
		return false
	}

	// Pass 1: whitelist rules (`!pattern`) have highest precedence.
	for _, raw := range patterns {
		pat := strings.TrimSpace(raw)
		if !strings.HasPrefix(pat, "!") {
			continue
		}
		if matchSingleWebsitePattern(strings.TrimSpace(pat[1:]), normURL, host, hostAndPath, cleanTitle) {
			return false
		}
	}

	// Pass 2: exclusion rules.
	for _, raw := range patterns {
		pat := strings.TrimSpace(raw)
		if pat == "" || strings.HasPrefix(pat, "!") {
			continue
		}
		if matchSingleWebsitePattern(pat, normURL, host, hostAndPath, cleanTitle) {
			return true
		}
	}
	return false
}

func normalizeMatchURL(raw string) (full, host, hostPath string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", ""
	}
	parseTarget := s
	if !strings.Contains(parseTarget, "://") {
		parseTarget = "https://" + parseTarget
	}
	u, err := url.Parse(parseTarget)
	if err != nil || u.Hostname() == "" {
		return strings.ToLower(s), "", ""
	}
	host = strings.ToLower(u.Hostname())
	p := u.EscapedPath()
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	hostPath = host + p
	return strings.ToLower(s), host, hostPath
}

func stripBrowserTitleSuffix(title string, suffixes []string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return ""
	}
	for _, suf := range suffixes {
		suf = strings.TrimSpace(suf)
		if suf == "" {
			continue
		}
		for _, sep := range []string{" - ", " — ", " – ", " | "} {
			tail := sep + suf
			if len(t) > len(tail) && strings.EqualFold(t[len(t)-len(tail):], tail) {
				return strings.TrimSpace(t[:len(t)-len(tail)])
			}
		}
	}
	return t
}

func matchSingleWebsitePattern(pat, fullURL, host, hostPath, cleanTitle string) bool {
	if pat == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(pat), "regex:") {
		expr := strings.TrimSpace(pat[len("regex:"):])
		re := compileCachedRegex(expr)
		if re == nil {
			return false
		}
		return (fullURL != "" && re.MatchString(fullURL)) ||
			(hostPath != "" && re.MatchString(hostPath)) ||
			(cleanTitle != "" && re.MatchString(cleanTitle))
	}

	// Strip optional scheme from pattern.
	p := strings.ToLower(strings.TrimSpace(pat))
	if idx := strings.Index(p, "://"); idx >= 0 {
		p = p[idx+3:]
	}
	p = strings.TrimSuffix(p, "/")
	if p == "" {
		return false
	}

	if host != "" {
		// Path pattern (contains `/`)
		if strings.Contains(p, "/") {
			if GlobMatchFold(p, hostPath) || GlobMatchFold(p, strings.TrimSuffix(hostPath, "/")) {
				return true
			}
			// Also allow `*.domain/path` to match apex domain.
			if strings.HasPrefix(p, "*.") && GlobMatchFold(p[2:], hostPath) {
				return true
			}
			return false
		}
		// Subdomain wildcard `*.example.com` matches both apex and subdomains.
		if strings.HasPrefix(p, "*.") {
			base := p[2:]
			return host == base || strings.HasSuffix(host, "."+base)
		}
		// General wildcard host.
		if strings.ContainsAny(p, "*?") {
			return GlobMatchFold(p, host)
		}
		// Exact domain (never matches unrelated subdomains: `figma.com` != `docs.figma.com`).
		return host == p
	}

	// Fallback when browser URL could not be read: match against stripped window title.
	if cleanTitle != "" {
		if strings.ContainsAny(p, "*?") {
			return GlobMatchFold(p, cleanTitle)
		}
		return strings.Contains(strings.ToLower(cleanTitle), p)
	}
	return false
}
