// Package launcher implements SnipGlyph's pure-native uTools-class quick launcher
// and Everything-integrated search router, using a clean Provider abstraction.
package launcher

import "context"

// Mode scopes which providers run and how the launcher window lays out results.
type Mode uint8

const (
	ModeAll       Mode = iota // Unified hybrid bar (smart + apps + SnipGlyph + windows + top files)
	ModeFiles                 // Dedicated Everything-style full-disk file search view
	ModeClipboard             // Clipboard history quick paste
	ModeWindows               // Open top-level window switcher
)

// IconKind selects a crisp vector icon when no Win32 shell icon is loaded yet.
type IconKind uint8

const (
	IconApp IconKind = iota
	IconFile
	IconFolder
	IconCalc
	IconColor
	IconClock
	IconCode
	IconClipboard
	IconWindow
	IconWeb
	IconSystem
	IconSnip
	IconTranslate
	IconSearch
	IconOCR
	IconPin
	IconImage
)

// ShortcutDraft pre-fills the inline custom shortcut registration form.
type ShortcutDraft struct {
	ID       string
	Name     string
	Keywords string
	Target   string
	Args     string
	WorkDir  string
	IconPath string
}

// ActionResult instructs the launcher UI what to do after executing an item action.
type ActionResult struct {
	Hide                bool           // Close/hide the floating launcher window
	CopyText            string         // Copy text to system clipboard
	CopyFile            string         // Copy file path as CF_HDROP to system clipboard
	PasteText           string         // Hide launcher, copy text, and send Ctrl+V to previous window
	SetQuery            string         // Replace the launcher input box text (e.g., enter sub-mode)
	OpenFileSearch      string         // Open the dedicated secondary File Search window with this query
	OpenFileSearchEmpty bool           // Open the dedicated secondary File Search window even with empty query
	TranslateText       string         // Open SnipGlyph Translate popup and translate this text immediately
	OpenShortcutReg     *ShortcutDraft // Open inline custom shortcut registration overlay
	EditShortcutID      string         // Open inline form to edit an existing custom shortcut
	DeleteShortcutID    string         // Delete an existing custom shortcut by ID
	RefreshQuery        bool           // Re-run current query in-place (e.g., after pin/remove recent)
	Toast               string         // Optional brief feedback banner/toast
	Err                 error
}

// Action is one entry in the Tab secondary-action popup menu.
type Action struct {
	ID       string
	Label    string
	Shortcut string
	Danger   bool
	Run      func() ActionResult
}

type PreviewKind uint8

const (
	PreviewNone PreviewKind = iota
	PreviewText
	PreviewCode
	PreviewImage
	PreviewFileMeta
)

// Preview describes the file search window's detail pane for a file.
type Preview struct {
	Kind      PreviewKind
	Title     string
	Subtitle  string
	Body      string
	ImagePath string
}

// Canonical ProviderID values shared across providers, engine, recent-history store, UI, and tests.
const (
	ProviderApps      = "apps"
	ProviderSnipGlyph = "snipglyph"
	ProviderShortcuts = "shortcut"
	ProviderSystem    = "system"
	ProviderSmart     = "smart"
	ProviderDevTools  = "devtools"
	ProviderClipboard = "clipboard"
	ProviderWindows   = "windows"
	ProviderFiles     = "files"
	ProviderWeb       = "web"
	ProviderSuggest   = "suggest"
)

// IsRecentEligibleProvider restricts "最近使用" strictly to apps, built-in tools,
// custom shortcuts, and system entries — never disk files, clipboard snippets, or windows.
func IsRecentEligibleProvider(providerID string) bool {
	switch providerID {
	case ProviderApps, ProviderSnipGlyph, ProviderShortcuts, ProviderSystem:
		return true
	default:
		return false
	}
}

// Item is one candidate row displayed in the launcher result list.
type Item struct {
	Key          string
	ProviderID   string
	Title        string
	Subtitle     string
	Badge        string
	IconKind     IconKind
	IconPath     string // Optional exe/lnk/file path for async Win32 shell icon lookup
	AccentColor  string // Optional "#RRGGBB" for live color swatch
	MatchIndices []int
	Score        int
	Quality      MatchQuality // how the query matched; MatchUnrated for computed rows

	// File metadata (populated by FilesProvider for dedicated column view)
	FileSize  uint64
	FileMtime uint32
	IsDir     bool
	Pinned    bool

	// Launch metadata recorded into Recent History for restart-safe replay
	LaunchTarget  string
	LaunchArgs    string
	LaunchWorkDir string

	CopyText               string
	LoadCopyText           func() string // Reads the full text when CopyText holds only its start
	CopyFilePath           string
	ConfirmPrompt          string // Non-empty triggers inline 2-step confirmation before Primary executes
	SecondaryConfirmPrompt string // Non-empty triggers inline 2-step confirmation before Secondary executes
	Primary                func() ActionResult
	Secondary              func() ActionResult
	Actions                []Action
}

// Provider is the clean extension seam for built-in (v1) and future script/WASM (v2) sources.
type Provider interface {
	ID() string
	Query(ctx context.Context, raw string, mode Mode) []Item
}
