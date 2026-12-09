package ui

import (
	"slices"
	"testing"
)

func TestFilenameMatchIndicesHighlightPinyin(t *testing.T) {
	cases := []struct {
		title, query string
		want         []int
	}{
		{"report.pdf", "rep", []int{0, 1, 2}},
		{"我的文件夹.txt", "wjj", []int{2, 3, 4}},
		{"我的文件夹.txt", "ext:txt wenjian", []int{2, 3}},
		{"notes.md", "zzz", nil},
	}
	for _, c := range cases {
		if got := computeFilenameMatchIndices(c.title, c.query); !slices.Equal(got, c.want) {
			t.Errorf("computeFilenameMatchIndices(%q, %q) = %v, want %v", c.title, c.query, got, c.want)
		}
	}
}

func TestParseFolderList(t *testing.T) {
	got := parseFolderList(` C:\Windows\WinSxS\ ; "D:\Temp";;C:\ ` + "\n" + ` E:\Build/`)
	want := []string{`C:\Windows\WinSxS`, `D:\Temp`, `C:\`, `E:\Build`}
	if !slices.Equal(got, want) {
		t.Fatalf("parseFolderList = %q, want %q", got, want)
	}
}
