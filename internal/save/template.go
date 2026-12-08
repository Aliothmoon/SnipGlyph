// Package save implements save templates, conflict resolution,
// multi-format encoding (PNG/JPG/BMP/TIFF/WebP/PDF + EXIF), Quick Save, Auto Save,
// and shared capture/save size presets.
package save

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DefaultFilenameTemplate matches default save filename pattern.
const DefaultFilenameTemplate = "SnipGlyph_$yyyy-MM-dd_HH-mm-ss$.png"

// ConflictPolicy controls behavior when the target file already exists.
type ConflictPolicy string

const (
	ConflictSuffix    ConflictPolicy = "suffix"
	ConflictOverwrite ConflictPolicy = "overwrite"
)

// Meta supplies dynamic values for filename/path template expansion.
type Meta struct {
	Now         time.Time
	WindowTitle string
	ProcessName string
	Width       int
	Height      int
}

// ExpandTemplate expands `$time$` and `%var[!][#N]%` templates.
// When isFullPath is true, directory separators in the template are preserved and
// only the basename segment is sanitized for illegal Windows filename characters.
func ExpandTemplate(tmpl string, meta Meta, isFullPath bool) string {
	now := meta.Now
	if now.IsZero() {
		now = time.Now()
	}
	s := expandTimeTokens(tmpl, now)
	s = expandVarTokens(s, meta, now)
	if !isFullPath {
		return sanitizeFilename(s)
	}
	// Normalize slashes and sanitize only filename components after drive/root.
	dir, file := filepath.Split(s)
	return dir + sanitizeFilename(file)
}

func expandTimeTokens(s string, now time.Time) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	for i := 0; i < len(s); {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+1 < len(s) && s[i+1] == '$' {
			b.WriteByte('$')
			i += 2
			continue
		}
		end := strings.IndexByte(s[i+1:], '$')
		if end < 0 {
			b.WriteByte('$')
			i++
			continue
		}
		fmtSpec := s[i+1 : i+1+end]
		b.WriteString(formatTimeSpec(fmtSpec, now))
		i += end + 2
	}
	return b.String()
}

func formatTimeSpec(spec string, now time.Time) string {
	repl := strings.NewReplacer(
		"time", now.Format("2006-01-02_15-04-05"),
		"date", now.Format("2006-01-02"),
		"yyyy", now.Format("2006"),
		"yy", now.Format("06"),
		"MM", now.Format("01"),
		"dd", now.Format("02"),
		"HH", now.Format("15"),
		"mm", now.Format("04"),
		"ss", now.Format("05"),
		"fff", fmt.Sprintf("%03d", now.Nanosecond()/1e6),
	)
	return repl.Replace(spec)
}

func expandVarTokens(s string, meta Meta, now time.Time) string {
	var b strings.Builder
	b.Grow(len(s) + 32)
	for i := 0; i < len(s); {
		if s[i] != '%' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+1 < len(s) && s[i+1] == '%' {
			b.WriteByte('%')
			i += 2
			continue
		}
		end := strings.IndexByte(s[i+1:], '%')
		if end < 0 {
			b.WriteByte('%')
			i++
			continue
		}
		token := s[i+1 : i+1+end]
		if val, ok := evalVarToken(token, meta, now); ok {
			b.WriteString(val)
		} else {
			b.WriteByte('%')
			b.WriteString(token)
			b.WriteByte('%')
		}
		i += end + 2
	}
	return b.String()
}

func evalVarToken(token string, meta Meta, now time.Time) (string, bool) {
	// Parse optional modifiers: `!` (strip last.ext) and `#N` (truncate to N runes).
	name := token
	stripExt := false
	maxRunes := -1

	if hash := strings.IndexByte(name, '#'); hash >= 0 {
		if n, err := strconv.Atoi(name[hash+1:]); err == nil && n >= 0 {
			maxRunes = n
			name = name[:hash]
		}
	}
	if strings.HasSuffix(name, "!") {
		stripExt = true
		name = strings.TrimSuffix(name, "!")
	}

	var val string
	switch name {
	case "title":
		val = sanitizeFilename(meta.WindowTitle)
		if val == "" {
			val = "unknown"
		}
	case "process":
		val = sanitizeFilename(meta.ProcessName)
		if val == "" {
			val = "unknown"
		}
	case "width":
		val = strconv.Itoa(meta.Width)
	case "height":
		val = strconv.Itoa(meta.Height)
	case "os":
		if runtime.GOOS == "darwin" {
			val = "mac"
		} else {
			val = runtime.GOOS
		}
	case "MYDOCUMENTS":
		home, _ := os.UserHomeDir()
		val = filepath.Join(home, "Documents")
	case "MYDESKTOP":
		home, _ := os.UserHomeDir()
		val = filepath.Join(home, "Desktop")
	case "ONEDRIVE":
		val = os.Getenv("OneDrive")
		if val == "" {
			val = os.Getenv("OneDriveConsumer")
		}
	case "COMPUTERNAME":
		h, _ := os.Hostname()
		val = h
	case "USERNAME":
		val = os.Getenv("USERNAME")
		if val == "" {
			val = os.Getenv("USER")
		}
	case "uuid":
		val = newUUIDv4()
	case "uuidv7":
		val = newUUIDv7(now)
	case "timestampS":
		val = strconv.FormatInt(now.Unix(), 10)
	case "timestampMS":
		val = strconv.FormatInt(now.UnixMilli(), 10)
	default:
		return "", false
	}

	if stripExt {
		if dot := strings.LastIndexByte(val, '.'); dot > 0 {
			val = val[:dot]
		}
	}
	if maxRunes >= 0 {
		runes := []rune(val)
		if len(runes) > maxRunes {
			val = string(runes[:maxRunes])
		}
	}
	return val, true
}

func sanitizeFilename(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte('-')
		default:
			if r >= 0x20 {
				b.WriteRune(r)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// ResolveConflict returns a non-colliding path according to policy.
func ResolveConflict(path string, policy ConflictPolicy) string {
	if policy == ConflictOverwrite {
		return path
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for i := 1; i < 100000; i++ {
		cand := fmt.Sprintf("%s_%d%s", stem, i, ext)
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return path
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func newUUIDv7(now time.Time) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	ms := uint64(now.UnixMilli())
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], ms<<16)
	copy(b[0:6], ts[0:6])
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
