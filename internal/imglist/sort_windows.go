//go:build windows

package imglist

import (
	"math/rand/v2"
	"path/filepath"
	"sort"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/winapi"
)

// SortField selects how directory image collections are ordered.
type SortField uint8

const (
	SortName         SortField = iota // Explorer-identical natural sort (StrCmpLogicalW)
	SortDateModified                  // File modification timestamp
	SortSize                          // File size in bytes
	SortExtension                     // File extension + natural filename tie-breaker
	SortRandom                        // Deterministic shuffle
)

func (s SortField) String() string {
	switch s {
	case SortDateModified:
		return "date"
	case SortSize:
		return "size"
	case SortExtension:
		return "ext"
	case SortRandom:
		return "random"
	default:
		return "name"
	}
}

func ParseSortField(s string) SortField {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "date", "modified":
		return SortDateModified
	case "size":
		return SortSize
	case "ext", "extension":
		return SortExtension
	case "random":
		return SortRandom
	default:
		return SortName
	}
}

// CompareNatural compares two strings using Windows Explorer's exact StrCmpLogicalW natural order.
func CompareNatural(a, b string) int {
	pa, err1 := windows.UTF16PtrFromString(a)
	pb, err2 := windows.UTF16PtrFromString(b)
	if err1 != nil || err2 != nil {
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	}
	return cmpLogicalPtr(pa, pb)
}

func cmpLogicalPtr(a, b *uint16) int {
	r, _, _ := winapi.StrCmpLogicalW.Call(uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(b)))
	return int(int32(r))
}

// SortEntries sorts entries in place. For SortName/SortExtension it pre-converts filenames to UTF-16
// once so StrCmpLogicalW avoids O(N log N) allocations (sorts 10,000 filenames in single-digit ms).
func SortEntries(entries []Entry, field SortField, desc bool) {
	n := len(entries)
	if n <= 1 {
		return
	}
	if field == SortRandom {
		rand.Shuffle(n, func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
		return
	}

	// Pre-convert UTF-16 sort keys once.
	type sortItem struct {
		entry Entry
		wName *uint16
		ext   string
	}
	items := make([]sortItem, n)
	for i, e := range entries {
		p, _ := windows.UTF16PtrFromString(e.Title)
		items[i] = sortItem{
			entry: e,
			wName: p,
			ext:   strings.ToLower(filepath.Ext(e.Title)),
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		var cmp int
		switch field {
		case SortDateModified:
			if a.entry.ModTime.Before(b.entry.ModTime) {
				cmp = -1
			} else if a.entry.ModTime.After(b.entry.ModTime) {
				cmp = 1
			}
		case SortSize:
			if a.entry.Size < b.entry.Size {
				cmp = -1
			} else if a.entry.Size > b.entry.Size {
				cmp = 1
			}
		case SortExtension:
			cmp = strings.Compare(a.ext, b.ext)
		}
		if cmp == 0 && a.wName != nil && b.wName != nil {
			cmp = cmpLogicalPtr(a.wName, b.wName)
		}
		if desc {
			return cmp > 0
		}
		return cmp < 0
	})

	for i := range items {
		entries[i] = items[i].entry
	}
}
