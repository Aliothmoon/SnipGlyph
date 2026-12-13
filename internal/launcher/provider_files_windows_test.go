//go:build windows

package launcher

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadDirSnippetEmptyFolder(t *testing.T) {
	body, n, truncated := readDirSnippet(t.TempDir(), 18)
	if body != "(空文件夹)" || n != 0 || truncated {
		t.Fatalf("empty folder = (%q, %d, %v), want (\"(空文件夹)\", 0, false)", body, n, truncated)
	}
}

func TestReadDirSnippetListsByName(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"b.txt", "c.txt", "a.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body, n, _ := readDirSnippet(dir, 18)
	want := "[文件] a.txt  (0 B)\n[文件] b.txt  (0 B)\n[文件] c.txt  (0 B)"
	if n != 3 || body != want {
		t.Fatalf("snippet = (%q, %d), want (%q, 3)", body, n, want)
	}
}
