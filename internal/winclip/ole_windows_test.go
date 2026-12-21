//go:build windows

package winclip

import (
	"testing"
	"unsafe"
)

func TestOLEStructLayoutsAmd64(t *testing.T) {
	if got := unsafe.Sizeof(formatEtc{}); got != 32 {
		t.Fatalf("FORMATETC size = %d, want 32 on amd64", got)
	}
	if got := unsafe.Sizeof(stgMedium{}); got != 24 {
		t.Fatalf("STGMEDIUM size = %d, want 24 on amd64", got)
	}
	if got := extractCFHTMLFragment("<html><body><!--StartFragment--><b>Hi</b><!--EndFragment--></body></html>"); got != "<b>Hi</b>" {
		t.Fatalf("extractCFHTMLFragment = %q, want <b>Hi</b>", got)
	}
}
