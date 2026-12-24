package filesearch

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// content: terms match file contents. The index only knows names, so the client lists the
// name matches and reads the files itself; candidates and file sizes are capped to keep a
// broad query from reading the whole disk.
const (
	maxContentCandidates = 5000
	maxContentFileBytes  = 32 << 20
	contentWorkers       = 8
	contentChunkBytes    = 256 << 10
	contentCacheTTL      = 60 * time.Second
)

// splitContentTerms removes `content:` terms from a query and returns their needles.
func splitContentTerms(q string) (rest string, needles []string) {
	var kept []string
	for _, tok := range splitQueryTokens(q) {
		if len(tok) > 8 && strings.EqualFold(tok[:8], "content:") {
			if n := strings.Trim(tok[8:], `"`); n != "" {
				needles = append(needles, n)
			}
			continue
		}
		kept = append(kept, tok)
	}
	return strings.Join(kept, " "), needles
}

// splitQueryTokens splits on spaces outside double quotes.
func splitQueryTokens(q string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	for _, r := range q {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case r == ' ' && !quoted:
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// contentNeedle is a lowered search text.
type contentNeedle struct {
	utf8, utf16 []byte
	// utf16Fold is utf16 with every byte in A-Z lowered, whatever character it is part of.
	utf16Fold []byte
	// cased: it has letters outside ASCII that come in two cases.
	cased bool
}

// in reports whether data holds the needle as UTF-8 or UTF-16LE; low is data with every
// byte in A-Z lowered.
func (n *contentNeedle) in(data, low []byte) bool {
	if n.cased {
		if bytes.Contains(bytes.ToLower(data), n.utf8) {
			return true
		}
	} else if bytes.Contains(low, n.utf8) {
		return true
	}
	for from := 0; ; {
		i := bytes.Index(low[from:], n.utf16Fold)
		if i < 0 {
			return false
		}
		at := from + i
		if at%2 == 0 && equalFoldUTF16(data[at:], n.utf16) {
			return true
		}
		from = at + 1
	}
}

// equalFoldUTF16 reports whether data starts with a lowered UTF-16LE needle, folding ASCII case.
func equalFoldUTF16(data, needle []byte) bool {
	for j := 0; j < len(needle); j += 2 {
		c := data[j]
		if c >= 'A' && c <= 'Z' && data[j+1] == 0 {
			c += 'a' - 'A'
		}
		if c != needle[j] || data[j+1] != needle[j+1] {
			return false
		}
	}
	return true
}

// foldASCII copies src to dst with the bytes A-Z lowered.
func foldASCII(dst, src []byte) {
	const ones = 0x0101010101010101
	n := len(src) &^ 7
	for i := 0; i < n; i += 8 {
		x := binary.LittleEndian.Uint64(src[i:])
		low7 := x &^ (0x80 * ones)
		upper := (low7 + (0x80-'A')*ones) &^ (low7 + (0x7F-'Z')*ones) &^ x & (0x80 * ones)
		binary.LittleEndian.PutUint64(dst[i:], x|upper>>2)
	}
	for i := n; i < len(src); i++ {
		c := src[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		dst[i] = c
	}
}

// contentScanner reads files piece by piece looking for every needle, case-insensitively.
type contentScanner struct {
	needles  []contentNeedle
	overlap  int // an even number of bytes no needle is longer than
	buf, low []byte
}

func newContentScanner(needles []string) *contentScanner {
	s := &contentScanner{}
	for _, n := range needles {
		low := strings.ToLower(n)
		nd := contentNeedle{utf8: []byte(low)}
		for _, c := range utf16.Encode([]rune(low)) {
			nd.utf16 = append(nd.utf16, byte(c), byte(c>>8))
		}
		nd.utf16Fold = make([]byte, len(nd.utf16))
		foldASCII(nd.utf16Fold, nd.utf16)
		runes := 0
		for _, r := range low {
			nd.cased = nd.cased || r >= utf8.RuneSelf && unicode.ToUpper(r) != r
			runes++
		}
		s.needles = append(s.needles, nd)
		s.overlap = max(s.overlap, 4*(runes+1))
	}
	s.buf = make([]byte, contentChunkBytes+s.overlap)
	s.low = make([]byte, len(s.buf))
	return s
}

func (s *contentScanner) matchFile(ctx context.Context, path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return s.match(ctx, f)
}

func (s *contentScanner) match(ctx context.Context, r io.Reader) bool {
	missing := make([]*contentNeedle, len(s.needles))
	for i := range s.needles {
		missing[i] = &s.needles[i]
	}
	kept := 0
	for ctx.Err() == nil {
		n, err := io.ReadFull(r, s.buf[kept:])
		data := s.buf[:kept+n]
		low := s.low[:len(data)]
		foldASCII(low, data)
		missing = slices.DeleteFunc(missing, func(nd *contentNeedle) bool { return nd.in(data, low) })
		if len(missing) == 0 {
			return true
		}
		if err != nil {
			return false
		}
		kept = copy(s.buf, data[len(data)-s.overlap:])
	}
	return false
}

// contentList is the cached result of one content query.
type contentList struct {
	key   string
	at    time.Time
	state SyncState
	fb    bool
	hits  []SearchHit
}

var contentCache struct {
	sync.Mutex
	list *contentList
}

func contentKey(req SearchReq, needles []string) string {
	var b strings.Builder
	b.WriteString(req.Query)
	b.WriteByte(0)
	b.WriteString(strings.Join(needles, "\x00"))
	b.WriteByte(0)
	b.WriteByte(byte(req.SortField))
	if req.SortAsc {
		b.WriteByte(1)
	}
	b.WriteString(strings.Join(req.Exclude, "\x00"))
	b.WriteByte(byte(req.Flags))
	return b.String()
}

// searchContent answers a query with content: terms: the name query's files whose
// contents hold every needle, in the name query's order.
func (e *Engine) searchContent(ctx context.Context, req SearchReq, needles []string) (SearchResult, error) {
	t0 := time.Now()
	req.Query = strings.TrimSpace("file: " + req.Query)
	key := contentKey(req, needles)
	contentCache.Lock()
	list := contentCache.list
	contentCache.Unlock()
	if list == nil || list.key != key || time.Since(list.at) > contentCacheTTL {
		var err error
		if list, err = e.buildContentList(ctx, req, key, needles); err != nil {
			return SearchResult{}, err
		}
		contentCache.Lock()
		contentCache.list = list
		contentCache.Unlock()
	}
	start := min(int(req.Offset), len(list.hits))
	end := min(start+int(req.Limit), len(list.hits))
	return SearchResult{
		SearchResp: SearchResp{
			TotalHits: uint32(len(list.hits)),
			SyncState: list.state,
			ElapsedUs: uint32(time.Since(t0).Microseconds()),
			Items:     slices.Clone(list.hits[start:end]),
		},
		UsingFallback: list.fb,
	}, nil
}

func (e *Engine) buildContentList(ctx context.Context, req SearchReq, key string, needles []string) (*contentList, error) {
	list := &contentList{key: key, at: time.Now(), state: SyncInSync}
	var cands []SearchHit
	page := req
	page.Limit = 2000
	for page.Offset = 0; len(cands) < maxContentCandidates; page.Offset += page.Limit {
		res, err := e.searchNames(ctx, page)
		if err != nil {
			return nil, err
		}
		list.state, list.fb = res.SyncState, res.UsingFallback
		page.ListID = uint32(res.ListID)
		for _, h := range res.Items {
			if !h.IsDir() && h.Size <= maxContentFileBytes {
				cands = append(cands, h)
			}
		}
		if len(res.Items) == 0 || page.Offset+page.Limit >= res.TotalHits {
			break
		}
	}
	cands = cands[:min(len(cands), maxContentCandidates)]

	keep := make([]bool, len(cands))
	next := make(chan int)
	var wg sync.WaitGroup
	for range contentWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := newContentScanner(needles)
			for i := range next {
				keep[i] = s.matchFile(ctx, cands[i].FullPath())
			}
		}()
	}
feed:
	for i := range cands {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, h := range cands {
		if keep[i] {
			list.hits = append(list.hits, h)
		}
	}
	return list, nil
}
