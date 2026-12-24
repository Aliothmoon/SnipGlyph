package i18n

import "fmt"

// Tr returns the English localization for a canonical Simplified Chinese UI string
// when English is active, or returns zh directly in O(1) with zero map lookup when
// Chinese is active.
//
//go:noinline
func Tr(zh string) string {
	if Active() != En {
		return zh
	}
	if en, ok := enDict[zh]; ok {
		return en
	}
	return zh
}

// Trf formats a localized UI string with fmt.Sprintf.
func Trf(zh string, args ...any) string {
	return fmt.Sprintf(Tr(zh), args...)
}

// Errorf formats a localized error (preserving %w wrapping) using fmt.Errorf.
func Errorf(zh string, args ...any) error {
	return fmt.Errorf(Tr(zh), args...)
}
