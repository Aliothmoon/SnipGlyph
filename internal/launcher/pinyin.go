package launcher

import (
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// GB2312 Level-1 Pinyin initial boundaries (3,755 most common Chinese characters
// sorted strictly by Pinyin initial a..z in GBK codepoint order).
var gbkInitialBounds = [...]struct {
	code    uint16
	initial byte
}{
	{0xB0A1, 'a'}, {0xB0C5, 'b'}, {0xB2C1, 'c'}, {0xB4EE, 'd'},
	{0xB6EA, 'e'}, {0xB7A2, 'f'}, {0xB8C1, 'g'}, {0xB9FE, 'h'},
	{0xBBF7, 'j'}, {0xBFA6, 'k'}, {0xC0AC, 'l'}, {0xC2E8, 'm'},
	{0xC4C3, 'n'}, {0xC5B6, 'o'}, {0xC5BE, 'p'}, {0xC6DA, 'q'},
	{0xC8BB, 'r'}, {0xC8F6, 's'}, {0xCBFA, 't'}, {0xCDDA, 'w'},
	{0xCEF4, 'x'}, {0xD1B9, 'y'}, {0xD4D1, 'z'},
}

// High-frequency full Pinyin syllables for common launcher/app/system characters
// so both full Pinyin ("jietu", "weixin", "shezhi", "fanyi") and initials ("jt", "wx", "sz", "fy") match cleanly.
var commonFullPinyin = map[rune]string{
	'截': "jie", '图': "tu", '贴': "tie", '取': "qu", '色': "se", '翻': "fan", '译': "yi",
	'设': "she", '置': "zhi", '剪': "jian", '板': "ban", '历': "li", '史': "shi", '文': "wen",
	'件': "jian", '搜': "sou", '索': "suo", '窗': "chuang", '口': "kou", '切': "qie", '换': "huan",
	'微': "wei", '信': "xin", '网': "wang", '易': "yi", '云': "yun", '音': "yin", '乐': "le",
	'浏': "liu", '览': "lan", '器': "qi", '终': "zhong", '端': "duan", '命': "ming", '令': "ling",
	'计': "ji", '算': "suan", '机': "ji", '颜': "yan", '时': "shi", '间': "jian", '戳': "chuo",
	'进': "jin", '程': "cheng", '锁': "suo", '屏': "ping", '睡': "shui", '眠': "mian",
	'重': "chong", '启': "qi", '关': "guan", '回': "hui", '收': "shou", '站': "zhan", '压': "ya",
	'缩': "suo", '看': "kan", '公': "gong", '式': "shi", '长': "chang", '录': "lu", '静': "jing",
	'默': "mo", '划': "hua", '词': "ci", '输': "shu", '入': "ru", '应': "ying", '用': "yong",
	'系': "xi", '统': "tong", '控': "kong", '制': "zhi", '面': "mian", '任': "ren", '务': "wu",
	'管': "guan", '理': "li", '注': "zhu", '册': "ce", '表': "biao", '蓝': "lan", '牙': "ya",
	'显': "xian", '示': "shi", '声': "sheng", '电': "dian", '源': "yuan", '隐': "yin", '私': "si",
	'更': "geng", '新': "xin", '资': "zi", '百': "bai", '度': "du", '知': "zhi", '乎': "hu",
	'谷': "gu", '歌': "ge", '编': "bian", '码': "ma", '解': "jie", '打': "da", '开': "kai",
	'复': "fu", '目': "mu", '配': "pei", '日': "ri", '志': "zhi", '杀': "sha", '结': "jie",
	'束': "shu", '桌': "zhuo", '下': "xia", '载': "zai", '档': "dang", '快': "kuai", '捷': "jie",
	'键': "jian", '动': "dong", '项': "xiang", '托': "tuo", '盘': "pan",
	'纳': "na", '还': "huan", '原': "yuan", '全': "quan", '部': "bu", '交': "jiao", '互': "hu",
	'钉': "ding", '飞': "fei", '书': "shu", '腾': "teng", '讯': "xun", '会': "hui", '议': "yi",
}

var gbkInitialCache sync.Map // rune -> byte

// runePinyinInitial returns the ASCII Pinyin initial ('a'..'z') for a CJK rune, or 0.
func runePinyinInitial(r rune) byte {
	if p, ok := commonFullPinyin[r]; ok && len(p) > 0 {
		return p[0]
	}
	if r < 0x4E00 || r > 0x9FFF {
		return 0
	}
	if cached, ok := gbkInitialCache.Load(r); ok {
		return cached.(byte)
	}
	var initCh byte
	enc := simplifiedchinese.GBK.NewEncoder()
	gb, err := enc.Bytes([]byte(string(r)))
	if err == nil && len(gb) == 2 {
		code := uint16(gb[0])<<8 | uint16(gb[1])
		if code >= 0xB0A1 && code <= 0xD7F9 {
			for i := len(gbkInitialBounds) - 1; i >= 0; i-- {
				if code >= gbkInitialBounds[i].code {
					initCh = gbkInitialBounds[i].initial
					break
				}
			}
		}
	}
	gbkInitialCache.Store(r, initCh)
	return initCh
}

// buildPinyinForms returns (initials, fullPinyin) lowercase ASCII strings for target,
// plus rune index mapping back to the target rune slice for highlight rendering.
func buildPinyinForms(targetRunes []rune) (initials string, initMap []int, full string, fullMap []int) {
	var ib, fb strings.Builder
	ib.Grow(len(targetRunes))
	fb.Grow(len(targetRunes) * 3)
	for i, r := range targetRunes {
		if r >= 0x4E00 && r <= 0x9FFF {
			if p, ok := commonFullPinyin[r]; ok {
				ib.WriteByte(p[0])
				initMap = append(initMap, i)
				fb.WriteString(p)
				for range len(p) {
					fullMap = append(fullMap, i)
				}
			} else if ch := runePinyinInitial(r); ch != 0 {
				ib.WriteByte(ch)
				initMap = append(initMap, i)
				fb.WriteByte(ch)
				fullMap = append(fullMap, i)
			}
			continue
		}
		// Project only ASCII letters/digits into the ASCII pinyin buffers so
		// len(initials) == len(initMap) and len(full) == len(fullMap) always hold.
		if r < 128 {
			lr := unicode.ToLower(r)
			if (lr >= 'a' && lr <= 'z') || (lr >= '0' && lr <= '9') {
				if i == 0 || !unicode.IsLetter(targetRunes[i-1]) || (unicode.IsUpper(r) && unicode.IsLower(targetRunes[i-1])) {
					ib.WriteByte(byte(lr))
					initMap = append(initMap, i)
				}
				fb.WriteByte(byte(lr))
				fullMap = append(fullMap, i)
			}
		}
	}
	return ib.String(), initMap, fb.String(), fullMap
}

// MatchText scores query against target across:
// Exact (1000) > Prefix (880) > Initials/CamelCase (820) > Full Pinyin (780) > Substring (660) > Subsequence Fuzzy (300..560).
func MatchText(query, target string) (matched bool, score int, indices []int) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true, 500, nil
	}
	tRunes := []rune(target)
	tlRunes := make([]rune, len(tRunes))
	for i, r := range tRunes {
		tlRunes[i] = unicode.ToLower(r)
	}
	tl := string(tlRunes)
	qRunes := []rune(q)

	// 1. Exact match
	if tl == q {
		return true, 1000, seqIndices(0, len(tRunes))
	}
	// 2. Prefix match
	if strings.HasPrefix(tl, q) {
		sc := 880 - min(len(tRunes)-len(qRunes), 60)
		return true, sc, seqIndices(0, len(qRunes))
	}
	// 3. Direct substring match
	if subPos := findRuneSubstr(tlRunes, qRunes); subPos >= 0 {
		boundary := subPos == 0 || isWordSep(tRunes[subPos-1]) || (unicode.IsUpper(tRunes[subPos]) && unicode.IsLower(tRunes[subPos-1]))
		base := 660
		if boundary {
			base = 760
		}
		sc := base - min(subPos*3, 80) - min(len(tRunes), 60)/2
		return true, sc, seqIndices(subPos, len(qRunes))
	}

	// 4. ASCII query against Pinyin initials / CamelCase initials / Full Pinyin
	if isASCIIString(q) {
		initials, initMap, full, fullMap := buildPinyinForms(tRunes)
		if initials != "" {
			if idx := strings.Index(initials, q); idx >= 0 {
				sc := 820
				if idx > 0 {
					sc = 740 - min(idx*10, 60)
				}
				return true, sc, dedupIndices(initMap[idx : idx+len(q)])
			}
		}
		if full != "" {
			if idx := strings.Index(full, q); idx >= 0 {
				sc := 790
				if idx > 0 {
					sc = 700 - min(idx*4, 80)
				}
				return true, sc, dedupIndices(fullMap[idx : idx+len(q)])
			}
			// Subsequence on initials (e.g. "vsc" in "Visual Studio Code")
			if pos, ok := subseqASCII(initials, q); ok {
				mapped := make([]int, len(pos))
				for i, p := range pos {
					mapped[i] = initMap[p]
				}
				return true, 720 - min(len(initials)-len(q), 50), dedupIndices(mapped)
			}
		}
	}

	// 5. General subsequence fuzzy match on runes
	pos, ok := subseqRunes(tlRunes, qRunes)
	if !ok {
		return false, 0, nil
	}
	sc := 420
	consecutive := 0
	for i, p := range pos {
		if p == 0 || isWordSep(tRunes[p-1]) || (unicode.IsUpper(tRunes[p]) && unicode.IsLower(tRunes[p-1])) {
			sc += 25
		}
		if i > 0 && p == pos[i-1]+1 {
			consecutive++
			sc += 18
		}
	}
	span := pos[len(pos)-1] - pos[0] + 1
	sc -= min((span-len(qRunes))*6, 140)
	if sc < 200 {
		sc = 200
	}
	return true, sc, pos
}

// MatchAny matches query against primary target and optional extra keywords/aliases,
// returning the best score (keeping highlight indices only when matched on primary).
func MatchAny(query, primary string, aliases ...string) (bool, int, []int) {
	ok, sc, idx := MatchText(query, primary)
	bestOK, bestSc, bestIdx := ok, sc, idx
	for _, al := range aliases {
		if al == "" {
			continue
		}
		if aok, asc, _ := MatchText(query, al); aok {
			// Slight preference for matching the visible primary title
			adj := asc - 25
			if !bestOK || adj > bestSc {
				bestOK = true
				bestSc = adj
				bestIdx = nil
			}
		}
	}
	return bestOK, bestSc, bestIdx
}

func isWordSep(r rune) bool {
	return r == ' ' || r == '_' || r == '-' || r == '.' || r == '\\' || r == '/' || r == '(' || r == '['
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func seqIndices(start, n int) []int {
	out := make([]int, n)
	for i := range n {
		out[i] = start + i
	}
	return out
}

func dedupIndices(in []int) []int {
	if len(in) <= 1 {
		return in
	}
	out := make([]int, 0, len(in))
	prev := -1
	for _, v := range in {
		if v != prev {
			out = append(out, v)
			prev = v
		}
	}
	return out
}

func findRuneSubstr(hay, needle []rune) int {
	if len(needle) == 0 {
		return 0
	}
	if len(needle) > len(hay) {
		return -1
	}
	limit := len(hay) - len(needle)
	for i := 0; i <= limit; i++ {
		match := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func subseqASCII(hay, needle string) ([]int, bool) {
	pos := make([]int, 0, len(needle))
	hi := 0
	for ni := 0; ni < len(needle); ni++ {
		c := needle[ni]
		found := false
		for hi < len(hay) {
			if hay[hi] == c {
				pos = append(pos, hi)
				hi++
				found = true
				break
			}
			hi++
		}
		if !found {
			return nil, false
		}
	}
	return pos, true
}

func subseqRunes(hay, needle []rune) ([]int, bool) {
	pos := make([]int, 0, len(needle))
	hi := 0
	for _, nr := range needle {
		found := false
		for hi < len(hay) {
			if hay[hi] == nr {
				pos = append(pos, hi)
				hi++
				found = true
				break
			}
			hi++
		}
		if !found {
			return nil, false
		}
	}
	return pos, true
}
