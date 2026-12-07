//go:build windows && cgo

package native

import "testing"

func TestStaticNativeAlwaysAvailable(t *testing.T) {
	if !Available() {
		t.Fatalf("expected statically linked Rust native engine to be available, got LoadError=%v", LoadError())
	}
}
