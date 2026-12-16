package updater

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// PendingWhatsNewFile is written to the local data directory immediately before
// ApplyAndRelaunch so the newly started binary can show release notes once.
const PendingWhatsNewFile = "pending_whats_new.json"

// WhatsNew holds release notes for an update shown before or after relaunch.
type WhatsNew struct {
	FromVersion  string    `json:"from_version"`
	ToVersion    string    `json:"to_version"`
	ReleaseNotes string    `json:"release_notes"`
	ReleaseURL   string    `json:"release_url,omitempty"`
	AppliedAt    time.Time `json:"applied_at"`
}

// PendingWhatsNewPath returns the handoff file path inside dataDir.
func PendingWhatsNewPath(dataDir string) string {
	return filepath.Join(dataDir, PendingWhatsNewFile)
}

// SavePendingWhatsNew atomically writes w to dataDir so the relaunched version
// can present what changed.
func SavePendingWhatsNew(dataDir string, w WhatsNew) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("updater: missing data directory for pending release notes")
	}
	if w.AppliedAt.IsZero() {
		w.AppliedAt = time.Now().UTC()
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, PendingWhatsNewFile+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	dst := PendingWhatsNewPath(dataDir)
	_ = os.Remove(dst)
	return os.Rename(tmpPath, dst)
}

// RemovePendingWhatsNew deletes any staged post-update release notes file.
func RemovePendingWhatsNew(dataDir string) {
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	_ = os.Remove(PendingWhatsNewPath(dataDir))
}

// ConsumePendingWhatsNew reads and removes the staged release notes file.
// It returns (nil, nil) when no pending file exists or when currentVersion does
// not match the applied target (for instance after a failed update rollback).
func ConsumePendingWhatsNew(dataDir, currentVersion string) (*WhatsNew, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, nil
	}
	p := PendingWhatsNewPath(dataDir)
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	// Always consume so corrupt or mismatched files never loop on startup.
	_ = os.Remove(p)
	if err != nil {
		return nil, err
	}
	var w WhatsNew
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	if !whatsNewMatchesVersion(currentVersion, w.FromVersion, w.ToVersion) {
		return nil, nil
	}
	return &w, nil
}

func whatsNewMatchesVersion(current, from, to string) bool {
	to = strings.TrimSpace(to)
	if to == "" {
		return false
	}
	if CompareSemVer(current, to) == 0 {
		return true
	}
	curNorm := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(current), "v"))
	fromNorm := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(from), "v"))
	return curNorm != "" && fromNorm != "" && curNorm != fromNorm && CompareSemVer(current, to) >= 0
}

var (
	// The release workflow puts the download links, a size/SHA-256 table and mirror
	// links between these markers: the user is already running the update.
	reDownloads   = regexp.MustCompile(`(?s)<!--\s*downloads:start\s*-->.*?<!--\s*downloads:end\s*-->`)
	reHTMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reMDImage     = regexp.MustCompile(`!\[([^\]]*)\]\([^)]+\)`)
	reMDLink      = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	reMDBold      = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	reMDCode      = regexp.MustCompile("`([^`]+)`")
)

// FormatReleaseNotes converts raw GitHub Release Markdown into clean, readable
// plain text suitable for rendering in the native release-notes dialog.
func FormatReleaseNotes(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = reDownloads.ReplaceAllString(s, "")
	s = reHTMLComment.ReplaceAllString(s, "")

	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	prevBlank := true
	// A line right under a list item continues it (the English half of a bilingual
	// entry), so it is indented to line up with the item text.
	inItem := false
	contPad := ""

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			inItem = false
			continue
		}
		if trimmed == "" {
			if !prevBlank {
				out = append(out, "")
				prevBlank = true
			}
			inItem = false
			continue
		}
		if inFence {
			out = append(out, "  "+line)
			prevBlank = false
			continue
		}
		if isHorizontalRule(trimmed) {
			continue
		}

		// Headings: strip leading # markers and add a clean blank break before sections.
		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			heading = cleanInlineMarkdown(heading)
			if heading != "" {
				if len(out) > 0 && !prevBlank {
					out = append(out, "")
				}
				out = append(out, heading)
				prevBlank = false
			}
			inItem = false
			continue
		}

		// Blockquotes: strip leading >.
		if strings.HasPrefix(trimmed, ">") {
			q := strings.TrimSpace(strings.TrimLeft(trimmed, ">"))
			out = append(out, cleanInlineMarkdown(q))
			prevBlank = false
			inItem = false
			continue
		}

		// Bullet items: preserve nesting depth and use clean bullet glyphs.
		indent := countLeadingSpaces(line)
		if bulletBody, ok := stripBulletPrefix(trimmed); ok {
			bullet := "• "
			pad := ""
			if indent >= 2 {
				bullet = "◦ "
				pad = "   "
			}
			out = append(out, pad+bullet+cleanInlineMarkdown(bulletBody))
			prevBlank = false
			inItem = true
			contPad = pad + "   "
			continue
		}

		if inItem {
			out = append(out, contPad+cleanInlineMarkdown(trimmed))
		} else {
			out = append(out, cleanInlineMarkdown(trimmed))
		}
		prevBlank = false
	}

	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

func cleanInlineMarkdown(s string) string {
	s = reMDImage.ReplaceAllString(s, "$1")
	s = reMDLink.ReplaceAllString(s, "$1")
	s = reMDBold.ReplaceAllString(s, "$1")
	s = reMDCode.ReplaceAllString(s, "$1")
	return strings.TrimSpace(s)
}

func isHorizontalRule(s string) bool {
	if len(s) < 3 {
		return false
	}
	ch := s[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != ch && s[i] != ' ' {
			return false
		}
	}
	return true
}

func countLeadingSpaces(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 2
		default:
			return n
		}
	}
	return n
}

func stripBulletPrefix(trimmed string) (string, bool) {
	if len(trimmed) >= 2 && (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '+') && trimmed[1] == ' ' {
		body := strings.TrimSpace(trimmed[2:])
		// Handle GitHub task list checkboxes nicely.
		if strings.HasPrefix(body, "[x] ") || strings.HasPrefix(body, "[X] ") {
			return body[4:], true
		}
		if strings.HasPrefix(body, "[ ] ") {
			return body[4:], true
		}
		return body, true
	}
	return "", false
}
