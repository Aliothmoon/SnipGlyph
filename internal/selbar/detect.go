package selbar

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// SelectionFacts holds narrowed semantic entities extracted from selected text.
type SelectionFacts struct {
	RawText     string
	TrimmedText string
	URL         string // Narrowed & normalized URL (e.g. "https://github.com/mioclip")
	Email       string // Narrowed email address (e.g. "user@example.com")
	LocalPath   string // Expanded existing local file or directory path
}

// Common code / document file extensions that look like TLDs when written bare (e.g. "main.go",
// "README.md", "config.rs", "app.py"). Without a scheme or path slash, they are file names, not URLs.
var codeOrFileExtensions = map[string]bool{
	"go": true, "rs": true, "py": true, "js": true, "ts": true, "tsx": true, "jsx": true,
	"md": true, "txt": true, "json": true, "yaml": true, "yml": true, "toml": true, "xml": true,
	"ini": true, "cfg": true, "conf": true, "env": true, "lock": true, "log": true, "sql": true,
	"c": true, "h": true, "cc": true, "cpp": true, "cxx": true, "hpp": true, "cs": true,
	"java": true, "kt": true, "kts": true, "swift": true, "rb": true, "php": true, "pl": true,
	"sh": true, "bash": true, "zsh": true, "ps1": true, "bat": true, "cmd": true,
	"css": true, "scss": true, "less": true, "html": true, "htm": true, "svg": true,
	"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "bmp": true, "ico": true,
	"pdf": true, "doc": true, "docx": true, "xls": true, "xlsx": true, "ppt": true, "pptx": true,
	"zip": true, "tar": true, "gz": true, "7z": true, "rar": true, "exe": true, "dll": true,
	"so": true, "dylib": true, "lib": true, "obj": true, "o": true, "a": true, "wasm": true,
	"mp3": true, "mp4": true, "mkv": true, "mov": true, "wav": true, "flac": true, "avi": true,
	"vue": true, "svelte": true, "astro": true, "proto": true, "graphql": true, "tf": true,
	"lua": true, "zig": true, "nim": true, "ex": true, "exs": true, "erl": true, "hs": true,
	"ml": true, "r": true, "dart": true, "scala": true, "groovy": true, "gradle": true,
	"cmake": true, "mk": true, "mod": true, "sum": true, "csv": true, "tsv": true, "parquet": true,
}

// Common top-level domains accepted for bare domain detection (without `https://`).
var commonTLDs = map[string]bool{
	"com": true, "org": true, "net": true, "edu": true, "gov": true, "mil": true, "int": true,
	"io": true, "dev": true, "app": true, "ai": true, "co": true, "me": true, "tv": true,
	"cc": true, "gg": true, "xyz": true, "top": true, "vip": true, "pro": true, "info": true,
	"biz": true, "name": true, "tech": true, "site": true, "online": true, "store": true,
	"cloud": true, "page": true, "wiki": true, "blog": true, "news": true, "live": true,
	"cn": true, "hk": true, "tw": true, "jp": true, "kr": true, "uk": true, "de": true,
	"fr": true, "us": true, "ca": true, "au": true, "sg": true, "in": true, "ru": true,
	"nl": true, "se": true, "ch": true, "es": true, "it": true, "br": true, "eu": true,
	"sh": true, "rs": true, "go": true, "py": true, "md": true, "im": true, "so": true,
	"to": true, "fm": true, "am": true, "ly": true, "is": true, "it.com": true, "win": true,
	"run": true, "fun": true, "icu": true, "pub": true, "moe": true, "ac": true, "uk.com": true,
	"tools": true, "design": true, "studio": true, "space": true, "world": true, "work": true,
	"games": true, "codes": true, "build": true, "bot": true, "chat": true, "link": true,
	"download": true, "software": true, "systems": true, "network": true, "digital": true,
}

var (
	emailRe       = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,24}\b`)
	schemeURLRe   = regexp.MustCompile(`(?i)\bhttps?://[^\s<>'"` + "`" + `]+`)
	bareDomainRe  = regexp.MustCompile(`(?i)\b(?:localhost(?::\d{1,5})?|(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?|(?:[a-z0-9](?:[a-z0-9\-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}(?::\d{1,5})?)(?:/[^\s<>'"` + "`" + `]*)?`)
	winEnvVarRe   = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)
	trailingPunct = ".,;:!?)]}>\"'`"
)

// AnalyzeText extracts narrowed URL, email, and existing local path facts from text.
func AnalyzeText(raw string) SelectionFacts {
	trimmed := strings.TrimSpace(raw)
	facts := SelectionFacts{
		RawText:     raw,
		TrimmedText: trimmed,
	}
	if trimmed == "" {
		return facts
	}
	// Limit regex scanning on very large selections so toolbar pop stays instant.
	scan := trimmed
	if len(scan) > 4096 {
		scan = scan[:4096]
	}

	facts.Email = extractEmail(scan)
	facts.URL = ExtractURL(scan)
	facts.LocalPath = extractExistingLocalPath(trimmed)
	return facts
}

func extractEmail(s string) string {
	m := emailRe.FindString(s)
	return strings.TrimRight(m, trailingPunct)
}

// ExtractURL extracts and normalizes the first valid URL in text, disambiguating code filenames.
func ExtractURL(s string) string {
	if m := schemeURLRe.FindString(s); m != "" {
		cleaned := trimURLPunct(m)
		if u, err := url.Parse(cleaned); err == nil && u.Host != "" {
			return cleaned
		}
	}
	for _, m := range bareDomainRe.FindAllString(s, 8) {
		// Skip matches that are actually part of an email address (`user@domain.com`).
		idx := strings.Index(s, m)
		if idx > 0 && s[idx-1] == '@' {
			continue
		}
		cand := trimURLPunct(m)
		if norm := NormalizeURLCandidate(cand); norm != "" {
			return norm
		}
	}
	return ""
}

// NormalizeURLCandidate validates a single URL/domain token and prepends `https://` or `http://` when needed.
func NormalizeURLCandidate(raw string) string {
	v := strings.Trim(strings.TrimSpace(raw), "\"'<>()[]`")
	if v == "" || strings.ContainsAny(v, " \t\r\n") {
		return ""
	}
	lower := strings.ToLower(v)
	for _, scheme := range []string{"http://", "https://", "file://", "about:", "chrome://", "edge://", "brave://"} {
		if strings.HasPrefix(lower, scheme) {
			return v
		}
	}
	hostPart := v
	if i := strings.IndexAny(hostPart, "/?#"); i >= 0 {
		hostPart = hostPart[:i]
	}
	hostNoPort := hostPart
	if i := strings.IndexByte(hostNoPort, ':'); i >= 0 {
		hostNoPort = hostNoPort[:i]
	}
	if strings.EqualFold(hostNoPort, "localhost") || hostNoPort == "127.0.0.1" {
		return "http://" + v
	}
	if !strings.Contains(hostNoPort, ".") {
		return ""
	}
	// Reject pure numeric dotted strings (like version numbers 1.2.3) unless explicitly a 4-part IPv4 with port or path.
	labels := strings.Split(hostNoPort, ".")
	if len(labels) < 2 {
		return ""
	}
	tld := strings.ToLower(labels[len(labels)-1])
	hasAlpha := false
	for _, r := range hostNoPort {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasAlpha = true
			break
		}
	}
	if !hasAlpha {
		return ""
	}
	if !commonTLDs[tld] {
		return ""
	}
	hasPath := strings.ContainsAny(v, "/?#")
	if codeOrFileExtensions[tld] && !hasPath {
		return ""
	}
	return "https://" + v
}

func trimURLPunct(s string) string {
	for len(s) > 0 {
		last := s[len(s)-1]
		if last == ')' && strings.Count(s, "(") >= strings.Count(s, ")") {
			break
		}
		if last == ']' && strings.Count(s, "[") >= strings.Count(s, "]") {
			break
		}
		if strings.IndexByte(trailingPunct, last) >= 0 {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

func extractExistingLocalPath(trimmed string) string {
	// Only probe paths for concise single-line selections to avoid accidental slow UNC/disk stats.
	if len(trimmed) > 512 || strings.ContainsAny(trimmed, "\r\n") {
		return ""
	}
	cand := strings.Trim(trimmed, "\"'`<>")
	if cand == "" {
		return ""
	}
	// Avoid hitting slow network UNC shares automatically on hover/selection.
	if strings.HasPrefix(cand, `\\`) {
		return ""
	}
	expanded := ExpandLocalPath(cand)
	if expanded == "" {
		return ""
	}
	// Require path-like syntax (drive letter, separator, or ~ / %VAR% expansion) so bare words
	// matching a file in CWD never trigger "Open Path".
	looksLikePath := (len(expanded) >= 3 && expanded[1] == ':' && (expanded[2] == '\\' || expanded[2] == '/')) ||
		strings.HasPrefix(cand, "~") || strings.Contains(cand, "%")
	if !looksLikePath {
		return ""
	}
	if _, err := os.Stat(expanded); err != nil {
		return ""
	}
	return expanded
}

// ExpandLocalPath expands leading `~` and Windows `%ENV%` variables.
func ExpandLocalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = winEnvVarRe.ReplaceAllStringFunc(p, func(m string) string {
		name := m[1 : len(m)-1]
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return m
	})
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) || p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	return filepath.Clean(p)
}

// ---------- Action visibility & offering ----------

// Offer represents one resolved button ready to render on the floating selection toolbar.
type Offer struct {
	ID         ActionID
	Title      string
	Payload    string // Narrowed payload (URL, email, local path, or trimmed selection)
	Separator  bool   // Draw a subtle divider before this button
	AIEnabled  bool   // Whether AI credentials are configured (for tooltip/status)
	NeedsFetch bool   // True if clicking must first fetch deferred selection text
}

// OfferContext carries runtime state needed to decide which buttons appear.
type OfferContext struct {
	Selection   Selection
	Facts       SelectionFacts
	ClipboardOK bool // Whether the clipboard currently contains text (for Paste button)
	AIConfigOK  bool // Whether an OpenAI-compatible AI provider is configured
	TranslateOK bool // Whether at least one translation engine is available
}

// MatchOffers builds the ordered list of visible toolbar buttons for ctx according to cfg.
func MatchOffers(cfg Config, ctx OfferContext) []Offer {
	actions := NormalizeActions(cfg.Actions)
	sel := ctx.Selection
	hasText := sel.Deferred || ctx.Facts.TrimmedText != ""
	isHold := sel.IsHold()
	canCut := sel.CanCut() && hasText
	canPaste := sel.CanPaste() && ctx.ClipboardOK

	var out []Offer
	lastGroup := -1

	groupOf := func(id ActionID) int {
		switch id {
		case ActionCopy, ActionCut, ActionPaste:
			return 0
		case ActionOpenURL, ActionOpenPath, ActionSendMail:
			return 1
		case ActionTranslate, ActionWebSearch:
			return 2
		default:
			return 3
		}
	}

	for _, item := range actions {
		if !item.Enabled {
			continue
		}
		var (
			ok         bool
			title      string
			payload    string
			needsFetch bool
		)
		switch item.ID {
		case ActionCopy:
			ok = hasText && !isHold
			title = "复制"
			payload = ctx.Facts.RawText
		case ActionCut:
			ok = canCut
			title = "剪切"
			payload = ctx.Facts.RawText
		case ActionPaste:
			ok = canPaste
			title = "粘贴"
		case ActionTranslate:
			ok = hasText && !isHold && ctx.TranslateOK
			title = "翻译"
			payload = ctx.Facts.TrimmedText
			needsFetch = sel.Deferred
		case ActionOpenURL:
			ok = !isHold && !sel.Deferred && ctx.Facts.URL != ""
			title = "打开链接"
			payload = ctx.Facts.URL
		case ActionOpenPath:
			ok = !isHold && !sel.Deferred && ctx.Facts.LocalPath != ""
			title = "打开路径"
			payload = ctx.Facts.LocalPath
		case ActionSendMail:
			ok = !isHold && !sel.Deferred && ctx.Facts.Email != ""
			title = "发送邮件"
			payload = ctx.Facts.Email
		case ActionWebSearch:
			ok = hasText && !isHold
			title = "网页搜索"
			payload = ctx.Facts.TrimmedText
			needsFetch = sel.Deferred
		case ActionAISummarize, ActionAIPolish, ActionAIExplain:
			if preset, found := LookupAIPreset(item.ID); found {
				ok = hasText && !isHold && ctx.AIConfigOK
				title = preset.Title
				payload = ctx.Facts.TrimmedText
				needsFetch = sel.Deferred
			}
		}
		if !ok {
			continue
		}
		g := groupOf(item.ID)
		sep := len(out) > 0 && lastGroup >= 0 && g != lastGroup
		lastGroup = g
		out = append(out, Offer{
			ID:         item.ID,
			Title:      title,
			Payload:    payload,
			Separator:  sep,
			AIEnabled:  ctx.AIConfigOK,
			NeedsFetch: needsFetch,
		})
	}
	return out
}

// BuildSearchURL formats the search URL using cfg.SearchURLTemplate and query.
func BuildSearchURL(template, query string) string {
	tpl := strings.TrimSpace(template)
	if tpl == "" {
		tpl = DefaultSearchURLTemplate
	}
	escaped := url.QueryEscape(strings.TrimSpace(query))
	if strings.Contains(tpl, "%s") {
		return strings.ReplaceAll(tpl, "%s", escaped)
	}
	return tpl + escaped
}
