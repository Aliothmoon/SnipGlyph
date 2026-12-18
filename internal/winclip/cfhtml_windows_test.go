//go:build windows

package winclip

import (
	"fmt"
	"strings"
	"testing"
)

// cfHTML builds a "HTML Format" payload of doc, whose fragment lies between the markers.
func cfHTML(doc string) string {
	const head = "Version:0.9\r\nStartHTML:%010d\r\nEndHTML:%010d\r\nStartFragment:%010d\r\nEndFragment:%010d\r\n"
	n := len(fmt.Sprintf(head, 0, 0, 0, 0))
	fs := n + strings.Index(doc, "<!--StartFragment-->") + len("<!--StartFragment-->")
	fe := n + strings.Index(doc, "<!--EndFragment-->")
	return fmt.Sprintf(head, n, n+len(doc), fs, fe) + doc + "\x00"
}

// What Excel copies of two cells: rows, whose table and style sheet lie outside the fragment.
func TestCFHTMLDocumentKeepsTheContext(t *testing.T) {
	doc := `<html><head><style><!--.xl65 {background:#FFC000;}--></style></head><body><table><!--StartFragment--><tr><td class=xl65>甲</td><td>乙</td></tr><!--EndFragment--></table></body></html>`
	raw := cfHTML(doc)
	if got := extractCFHTMLDocument(raw); got != doc {
		t.Errorf("document:\n got %q\nwant %q", got, doc)
	}
	if got, want := extractCFHTMLFragment(raw), `<tr><td class=xl65>甲</td><td>乙</td></tr>`; got != want {
		t.Errorf("fragment: got %q, want %q", got, want)
	}
	// A payload without offsets: from its first tag.
	if got := extractCFHTMLDocument("Version:0.9\r\n<p>x</p>"); got != "<p>x</p>" {
		t.Errorf("no offsets: got %q", got)
	}
	// Offsets past the payload are not trusted.
	if got := extractCFHTMLDocument("StartHTML:999\r\n<p>x</p>"); got != "<p>x</p>" {
		t.Errorf("bad offset: got %q", got)
	}
}
