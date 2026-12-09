package filesearch

import (
	"bytes"
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// content: terms match file contents. The index only knows names, so the client lists the
// name matches and reads the files itself; candidates and file sizes are capped to keep a
// broad query from reading the whole disk.
const (
	maxContentCandidates = 5000
	maxContentFileBytes  = 32 << 20
	contentWorkers       = 8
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

// contentMatcher tests file bytes for every needle, case-insensitively, as UTF-8 or UTF-16LE.
type contentMatcher struct {
	utf8  [][]byte
	utf16 [][]byte
}

func newContentMatcher(needles []string) contentMatcher {
	var m contentMatcher
	for _, n := range needles {
		low := strings.ToLower(n)
		m.utf8 = append(m.utf8, []byte(low))
		u := utf16.Encode([]rune(low))
		b := make([]byte, 0, len(u)*2)
		for _, c := range u {
			b = append(b, byte(c), byte(c>>8))
		}
		m.utf16 = append(m.utf16, b)
	}
	return m
}

func (m contentMatcher) match(data []byte) bool {
	low := bytes.ToLower(data)
	for i := range m.utf8 {
		if !bytes.Contains(low, m.utf8[i]) && !containsFoldUTF16(data, m.utf16[i]) {
			return false
		}
	}
	return true
}

// containsFoldUTF16 finds a lowered UTF-16LE needle in UTF-16LE data, folding ASCII case.
func containsFoldUTF16(data, needle []byte) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(data); i += 2 {
		ok := true
		for j := 0; j < len(needle); j += 2 {
			c := data[i+j]
			if c >= 'A' && c <= 'Z' && data[i+j+1] == 0 {
				c += 'a' - 'A'
			}
			if c != needle[j] || data[i+j+1] != needle[j+1] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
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

	m := newContentMatcher(needles)
	keep := make([]bool, len(cands))
	next := make(chan int)
	var wg sync.WaitGroup
	for range contentWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if data, err := os.ReadFile(cands[i].FullPath()); err == nil && m.match(data) {
					keep[i] = true
				}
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
