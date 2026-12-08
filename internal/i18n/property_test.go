package i18n

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

var fmtVerbRe = regexp.MustCompile(`%(?:\[\d+\])?[#+\- 0]*(?:\d+|\*)?(?:\.(?:\d+|\*))?[vTtbcdoOqxXUeEfFgGspw%]`)

func extractFmtVerbs(s string) []string {
	raw := fmtVerbRe.FindAllString(s, -1)
	var out []string
	for _, m := range raw {
		if m == "%%" {
			continue
		}
		out = append(out, m)
	}
	return out
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// TestPropertyI18nDictValidity verifies that every entry in enDict is non-empty,
// contains zero leftover Han characters, has identical Go fmt verbs to its Chinese key,
// and resolves cleanly in both ZhCN and En modes.
func TestPropertyI18nDictValidity(t *testing.T) {
	prev := Active()
	defer Set(prev)

	if len(enDict) < 1000 {
		t.Fatalf("expected comprehensive enDict (>=1000 entries), got %d", len(enDict))
	}

	Set(ZhCN)
	for zh := range enDict {
		if got := Tr(zh); got != zh {
			t.Fatalf("ZhCN mode altered key %q -> %q", zh, got)
		}
	}

	Set(En)
	for zh, en := range enDict {
		if strings.TrimSpace(en) == "" {
			t.Fatalf("empty English translation for %q", zh)
		}
		if containsHan(en) {
			t.Fatalf("English translation for %q still contains Han characters: %q", zh, en)
		}
		vz := extractFmtVerbs(zh)
		ve := extractFmtVerbs(en)
		if strings.Join(vz, "|") != strings.Join(ve, "|") {
			t.Fatalf("format verb mismatch for %q (%v) -> %q (%v)", zh, vz, en, ve)
		}
		if got := Tr(zh); got != en {
			t.Fatalf("En mode Tr(%q) = %q, want %q", zh, got, en)
		}
	}
}

// TestPropertyI18nAllCallSitesCovered AST-scans all production Go files under internal/
// and asserts that 100% of string literal arguments passed to i18n.Tr / i18n.Trf / i18n.Errorf
// are present in enDict.
func TestPropertyI18nAllCallSitesCovered(t *testing.T) {
	internalDir := filepath.Clean("..")
	fset := token.NewFileSet()
	checked := 0
	var missing []string

	err := filepath.WalkDir(internalDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ce, ok := n.(*ast.CallExpr)
			if !ok || len(ce.Args) == 0 {
				return true
			}
			sel, ok := ce.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Name != "i18n" {
				return true
			}
			if sel.Sel.Name != "Tr" && sel.Sel.Name != "Trf" && sel.Sel.Name != "Errorf" {
				return true
			}
			lit, ok := ce.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil || !containsHan(s) {
				return true
			}
			checked++
			if _, ok := enDict[s]; !ok {
				pos := fset.Position(lit.Pos())
				missing = append(missing, pos.String()+": "+strconv.Quote(s))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 1000 {
		t.Fatalf("expected >=1000 i18n.Tr/Trf/Errorf call sites, scanned only %d", checked)
	}
	if len(missing) > 0 {
		t.Fatalf("%d i18n call site(s) missing from enDict (first 10):\n%s",
			len(missing), strings.Join(missing[:min(10, len(missing))], "\n"))
	}
}
