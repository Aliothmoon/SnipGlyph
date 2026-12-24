package launcher

import (
	"strings"
	"sync"
	"unicode"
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

// High-frequency full Pinyin syllables for common launcher/app/system/brand characters
// so both full Pinyin ("jietu", "weixin", "wangyiyunyinyue", "huohu") and initials match cleanly.
var commonFullPinyin = map[rune]string{
	'截': "jie", '图': "tu", '贴': "tie", '取': "qu", '色': "se", '翻': "fan", '译': "yi",
	'设': "she", '置': "zhi", '剪': "jian", '板': "ban", '历': "li", '史': "shi", '文': "wen",
	'件': "jian", '搜': "sou", '索': "suo", '窗': "chuang", '口': "kou", '切': "qie", '换': "huan",
	'微': "wei", '信': "xin", '网': "wang", '易': "yi", '云': "yun", '音': "yin", '乐': "yue",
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
	'火': "huo", '狐': "hu", '绒': "rong", '迅': "xun", '雷': "lei", '抖': "dou", '映': "ying",
	'夸': "kua", '克': "ke", '哔': "bi", '哩': "li", '金': "jin", '山': "shan", '有': "you",
	'道': "dao", '狗': "gou", '阿': "a", '里': "li", '字': "zi", '节': "jie", '美': "mei",
	'团': "tuan", '小': "xiao", '红': "hong", '酷': "ku", '爱': "ai", '奇': "qi", '艺': "yi",
	'优': "you", '芒': "mang", '果': "guo", '高': "gao", '德': "de", '滴': "di", '淘': "tao",
	'宝': "bao", '京': "jing", '东': "dong", '拼': "pin", '多': "duo", '支': "zhi", '付': "fu",
	'银': "yin", '联': "lian", '企': "qi", '业': "ye", '向': "xiang", '葵': "kui", '虎': "hu",
	'斗': "dou", '鱼': "yu", '地': "di", '主': "zhu", '神': "shen", '崩': "beng", '坏': "huai",
	'鸣': "ming", '潮': "chao", '英': "ying", '雄': "xiong", '盟': "meng", '绝': "jue", '求': "qiu",
	'生': "sheng", '邮': "you", '箱': "xiang", '大': "da", '师': "shi", '安': "an", '软': "ruan",
	'硬': "ying", '办': "ban", '笔': "bi", '记': "ji", '本': "ben", '思': "si",
	'维': "wei", '导': "dao", '画': "hua", '放': "fang", '镜': "jing", '语': "yu", '相': "xiang",
	'商': "shang", '店': "dian", '备': "bei", '磁': "ci", '服': "fu", '防': "fang",
	'墙': "qiang", '远': "yuan", '便': "bian", '签': "qian", '闹': "nao", '钟': "zhong", '天': "tian",
	'气': "qi", '闻': "wen", '照': "zhao", '片': "pian", '影': "ying", '视': "shi", '频': "pin",
	'反': "fan", '馈': "kui", '帮': "bang", '助': "zhu", '提': "ti", '份': "fen", '清': "qing",
	'卸': "xie", '装': "zhuang", '辑': "ji", '查': "cha", '预': "yu", '印': "yin", '扫': "sao",
	'描': "miao", '出': "chu", '同': "tong", '步': "bu", '共': "gong", '享': "xiang", '典': "dian",
	'法': "fa", '体': "ti", '题': "ti", '壁': "bi", '纸': "zhi", '保': "bao", '亮': "liang",
	'量': "liang", '代': "dai", '热': "re", '点': "dian", '池': "chi", '休': "xiu", '销': "xiao",
	'定': "ding", '位': "wei", '路': "lu", '径': "jing", '夹': "jia", '名': "ming", '称': "cheng",
	'修': "xiu", '改': "gai", '删': "shan", '除': "chu", '移': "yi", '拷': "kao", '贝': "bei",
	'粘': "zhan", '撤': "che", '存': "cun", '储': "chu", '空': "kong", '内': "nei",
	'外': "wai", '左': "zuo", '右': "you", '上': "shang", '中': "zhong", '前': "qian", '后': "hou",
	'首': "shou", '页': "ye", '标': "biao", '卡': "ka", '栏': "lan", '菜': "cai",
	'单': "dan", '按': "an", '钮': "niu", '选': "xuan", '择': "ze", '认': "ren", '确': "que",
	'消': "xiao", '完': "wan", '成': "cheng", '始': "shi", '停': "ting",
	'止': "zhi", '暂': "zan", '继': "ji", '续': "xu", '刷': "shua", '加': "jia", '减': "jian",
	'乘': "cheng", '等': "deng", '于': "yu", '率': "lv", '数': "shu", '据': "ju",
	'库': "ku", '格': "ge", '演': "yan", '稿': "gao", '幻': "huan", '灯': "deng",
	'插': "cha", '市': "shi", '场': "chang", '扩': "kuo", '展': "zhan", '脚': "jiao", '工': "gong",
	'具': "ju", '手': "shou", '精': "jing", '灵': "ling", '卫': "wei", '士': "shi",
	'家': "jia", '盒': "he", '子': "zi", '极': "ji", '速': "su",
	'版': "ban", '专': "zhuan", '旗': "qi", '舰': "jian", '轻': "qing", '智': "zhi", '能': "neng",
	'人': "ren", '脑': "nao", '超': "chao", '级': "ji", '无': "wu", '线': "xian", '宽': "kuan",
	'带': "dai", '密': "mi", '秘': "mi", '钥': "yao", '证': "zheng", '行': "xing",
	'调': "tiao", '试': "shi", '测': "ce", '性': "xing", '析': "xi", '监': "jian",
	'捕': "bu", '获': "huo", '传': "chuan", '送': "song", '播': "bo", '媒': "mei", '转': "zhuan",
	'接': "jie", '裁': "cai", '旋': "xuan", '滤': "lv",
	'校': "xiao", '正': "zheng", '藏': "cang", '弹': "tan", '幕': "mu", '直': "zhi",
	'聊': "liao", '群': "qun", '友': "you", '圈': "quan", '态': "tai",
	'息': "xi", '通': "tong", '告': "gao", '警': "jing", '报': "bao", '错': "cuo", '误': "wu",
	'诊': "zhen", '断': "duan", '环': "huan", '境': "jing", '变': "bian", '权': "quan",
	'限': "xian", '账': "zhang", '户': "hu", '登': "deng", '退': "tui", '游': "you", '戏': "xi",
	'平': "ping", '台': "tai", '社': "she", '区': "qu", '论': "lun", '坛': "tan", '博': "bo",
	'客': "ke", '阅': "yue", '读': "du", '写': "xie", '作': "zuo", '创': "chuang", '意': "yi",
	'模': "mo", '型': "xing", '推': "tui", '训': "xun",
	'练': "lian", '识': "shi", '别': "bie", '合': "he", '分': "fen", '类': "lei",
	'排': "pai", '序': "xu", '筛': "shai", '过': "guo", '聚': "ju",
	'概': "gai", '详': "xiang", '情': "qing", '属': "shu", '自': "zi",
	'义': "yi", '批': "pi", '处': "chu",
	'符': "fu", '边': "bian", '框': "kuang", '透': "tou", '明': "ming", '深': "shen",
	'浅': "qian", '暗': "an", '黑': "hei", '白': "bai", '灰': "hui", '绿': "lv",
	'黄': "huang", '紫': "zi", '橙': "cheng", '粉': "fen", '青': "qing", '棕': "zong",
	'个': "ge", '化': "hua", '观': "guan", '效': "xiao",
	'局': "ju", '域': "yu",
	'穿': "chuan", '隧': "sui", '桥': "qiao", '由': "you",
	'发': "fa", '吊': "diao", '审': "shen", '核': "he",
	'觉': "jue", '省': "sheng", '都': "dou", '着': "zhe", '得': "de", '没': "mei", '给': "gei",
	'了': "le", '和': "he",
}

// Secondary readings for common polyphones so e.g. both "yinle"/"yinyue", "chongqi"/"zhongqi",
// "zhang"/"chang", "tiaoshi"/"diaoshi" match intuitively.
var polyphonePinyin = map[rune][]string{
	'乐': {"yue", "le"},
	'行': {"xing", "hang"},
	'重': {"chong", "zhong"},
	'长': {"chang", "zhang"},
	'调': {"tiao", "diao"},
	'传': {"chuan", "zhuan"},
	'觉': {"jue", "jiao"},
	'校': {"xiao", "jiao"},
	'藏': {"cang", "zang"},
	'弹': {"tan", "dan"},
	'解': {"jie", "xie"},
	'便': {"bian", "pian"},
	'单': {"dan", "shan"},
	'奇': {"qi", "ji"},
	'都': {"dou", "du"},
	'和': {"he", "huo"},
	'会': {"hui", "kuai"},
	'省': {"sheng", "xing"},
	'度': {"du", "duo"},
	'率': {"lv", "shuai"},
	'模': {"mo", "mu"},
	'还': {"huan", "hai"},
	'没': {"mei", "mo"},
	'给': {"gei", "ji"},
	'了': {"le", "liao"},
	'着': {"zhe", "zhao"},
	'地': {"di", "de"},
	'得': {"de", "dei"},
}

type pinyinForm struct {
	initials string
	initMap  []int
	full     string
	fullMap  []int
}

var pinyinFormsCache sync.Map // string -> []pinyinForm

// runePinyinInitial returns the ASCII Pinyin initial ('a'..'z') for a CJK rune, or 0.
func runePinyinInitial(r rune) byte {
	if p, ok := commonFullPinyin[r]; ok && len(p) > 0 {
		return p[0]
	}
	if r < 0x4E00 || r > 0x9FFF {
		return 0
	}
	return gbkInitials()[r-0x4E00]
}

// gbkInitials maps U+4E00..U+9FFF to the initials of the GB2312 level-1 characters.
var gbkInitials = sync.OnceValue(func() *[0x5200]byte {
	table := new([0x5200]byte)
	var codes, initials []byte
	bound := 0
	for code := gbkInitialBounds[0].code; code <= 0xD7F9; code++ {
		if byte(code) < 0xA1 || byte(code) == 0xFF {
			continue
		}
		if bound+1 < len(gbkInitialBounds) && code >= gbkInitialBounds[bound+1].code {
			bound++
		}
		codes = append(codes, byte(code>>8), byte(code))
		initials = append(initials, gbkInitialBounds[bound].initial)
	}
	runes, err := decodeCodePage(codePageGBK, codes)
	if err != nil || len(runes) != len(initials) {
		return table
	}
	for i, r := range runes {
		if r >= 0x4E00 && r <= 0x9FFF {
			table[r-0x4E00] = initials[i]
		}
	}
	return table
})

func cachedPinyinForms(target string, targetRunes []rune) []pinyinForm {
	if v, ok := pinyinFormsCache.Load(target); ok {
		return v.([]pinyinForm)
	}
	forms := buildAllPinyinForms(targetRunes)
	if len(target) <= 128 {
		pinyinFormsCache.Store(target, forms)
	}
	return forms
}

// buildAllPinyinForms builds primary + bounded polyphone variant forms (capped at 8)
// so both primary and alternate readings match cleanly in O(1) after caching.
func buildAllPinyinForms(targetRunes []rune) []pinyinForm {
	const maxVariants = 8
	type builder struct {
		ib      []byte
		initMap []int
		fb      []byte
		fullMap []int
	}
	cur := []builder{{
		ib:      make([]byte, 0, len(targetRunes)),
		initMap: make([]int, 0, len(targetRunes)),
		fb:      make([]byte, 0, len(targetRunes)*3),
		fullMap: make([]int, 0, len(targetRunes)*3),
	}}

	appendReading := func(b *builder, rIdx int, reading string, isInitial bool) {
		if isInitial && len(reading) > 0 {
			b.ib = append(b.ib, reading[0])
			b.initMap = append(b.initMap, rIdx)
		}
		b.fb = append(b.fb, reading...)
		for range len(reading) {
			b.fullMap = append(b.fullMap, rIdx)
		}
	}

	for i, r := range targetRunes {
		if r >= 0x4E00 && r <= 0x9FFF {
			if readings, ok := polyphonePinyin[r]; ok && len(readings) > 1 && len(cur)*len(readings) <= maxVariants {
				next := make([]builder, 0, len(cur)*len(readings))
				for idx := range cur {
					base := &cur[idx]
					for _, rd := range readings {
						nb := builder{
							ib:      append([]byte(nil), base.ib...),
							initMap: append([]int(nil), base.initMap...),
							fb:      append([]byte(nil), base.fb...),
							fullMap: append([]int(nil), base.fullMap...),
						}
						appendReading(&nb, i, rd, true)
						next = append(next, nb)
					}
				}
				cur = next
				continue
			}
			var rd string
			if p, ok := commonFullPinyin[r]; ok {
				rd = p
			} else if ch := runePinyinInitial(r); ch != 0 {
				rd = string(ch)
			}
			if rd != "" {
				for idx := range cur {
					appendReading(&cur[idx], i, rd, true)
				}
			}
			continue
		}
		if r < 128 {
			lr := unicode.ToLower(r)
			if (lr >= 'a' && lr <= 'z') || (lr >= '0' && lr <= '9') {
				isWordStart := i == 0 || !unicode.IsLetter(targetRunes[i-1]) || (unicode.IsUpper(r) && unicode.IsLower(targetRunes[i-1]))
				s := string(byte(lr))
				for idx := range cur {
					appendReading(&cur[idx], i, s, isWordStart)
				}
			}
		}
	}

	out := make([]pinyinForm, len(cur))
	for i := range cur {
		out[i] = pinyinForm{
			initials: string(cur[i].ib),
			initMap:  cur[i].initMap,
			full:     string(cur[i].fb),
			fullMap:  cur[i].fullMap,
		}
	}
	return out
}

// buildPinyinForms returns primary (initials, fullPinyin) lowercase ASCII strings for target,
// plus rune index mapping back to the target rune slice for highlight rendering.
func buildPinyinForms(targetRunes []rune) (initials string, initMap []int, full string, fullMap []int) {
	forms := buildAllPinyinForms(targetRunes)
	if len(forms) == 0 {
		return "", nil, "", nil
	}
	f := forms[0]
	return f.initials, f.initMap, f.full, f.fullMap
}

// MatchQuality grades where a query landed in a title. Ranking lets usage history lift a
// match only when it starts where people start typing a name.
type MatchQuality uint8

const (
	MatchUnrated   MatchQuality = iota // not a text match: computed answers, suggestions
	MatchFuzzy                         // scattered subsequence ("gld" in GoLand)
	MatchInfix                         // contiguous, but from inside a word ("and" in GoLand)
	MatchWordStart                     // from a word start, CamelCase hump, Han character or initials
	MatchPrefix                        // from the start of the title or of its Pinyin
	MatchExact                         // the whole title or its full Pinyin
)

// Match is how a query matched one title.
type Match struct {
	Score   int
	Quality MatchQuality
	Indices []int // matched rune indices in the title, for highlighting
}

// better reports whether m outranks o: the better quality wins, then the higher score.
func (m Match) better(o Match) bool {
	if m.Quality != o.Quality {
		return m.Quality > o.Quality
	}
	return m.Score > o.Score
}

// MatchText scores query against target across:
// Exact (1000) > Prefix (880) > Initials/CamelCase (820) > Full Pinyin (780) > Substring (660) > Subsequence Fuzzy (300..560).
func MatchText(query, target string) (matched bool, score int, indices []int) {
	m, ok := matchText(query, target)
	return ok, m.Score, m.Indices
}

func matchText(query, target string) (Match, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return Match{Score: 500}, true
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
		return Match{1000, MatchExact, seqIndices(0, len(tRunes))}, true
	}
	// 2. Prefix match
	if strings.HasPrefix(tl, q) {
		sc := 880 - min(len(tRunes)-len(qRunes), 60)
		return Match{sc, MatchPrefix, seqIndices(0, len(qRunes))}, true
	}
	// 3. Direct substring match, preferring an occurrence that starts a word
	if subPos, atWord := findWordSubstr(tRunes, tlRunes, qRunes); subPos >= 0 {
		base, quality := 660, MatchInfix
		if atWord {
			base, quality = 760, MatchWordStart
		}
		sc := base - min(subPos*3, 80) - min(len(tRunes), 60)/2
		return Match{sc, quality, seqIndices(subPos, len(qRunes))}, true
	}

	// 4. ASCII query against cached Pinyin initials / CamelCase initials / Full Pinyin (including polyphones)
	if isASCIIString(q) {
		best := Match{Score: -1}
		consider := func(m Match) {
			if best.Score < 0 || m.better(best) {
				best = m
			}
		}
		for _, f := range cachedPinyinForms(target, tRunes) {
			if f.initials != "" {
				if idx := strings.Index(f.initials, q); idx >= 0 {
					m := Match{820, MatchPrefix, dedupIndices(f.initMap[idx : idx+len(q)])}
					if idx > 0 {
						m.Score, m.Quality = 740-min(idx*10, 60), MatchWordStart
					}
					consider(m)
				}
				// Subsequence on initials (e.g. "vc" in "Visual Studio Code")
				if pos, ok := subseqASCII(f.initials, q); ok {
					mapped := make([]int, len(pos))
					for i, p := range pos {
						mapped[i] = f.initMap[p]
					}
					consider(Match{720 - min(len(f.initials)-len(q), 50), MatchWordStart, dedupIndices(mapped)})
				}
			}
			if f.full != "" {
				if idx := strings.Index(f.full, q); idx >= 0 {
					m := Match{790, MatchPrefix, dedupIndices(f.fullMap[idx : idx+len(q)])}
					switch {
					case f.full == q:
						m.Quality = MatchExact
					case idx == 0:
					case f.fullMap[idx-1] != f.fullMap[idx] && wordStartAt(tRunes, f.fullMap[idx]):
						m.Score, m.Quality = 700-min(idx*4, 80), MatchWordStart
					default: // from inside a syllable or an ASCII word
						m.Score, m.Quality = 620-min(idx*4, 80), MatchInfix
					}
					consider(m)
				}
			}
		}
		if best.Score >= 0 {
			return best, true
		}
	}

	// 5. General subsequence fuzzy match on runes
	pos, ok := subseqRunes(tlRunes, qRunes)
	if !ok {
		return Match{}, false
	}
	sc := 420
	for i, p := range pos {
		if wordStartAt(tRunes, p) {
			sc += 25
		}
		if i > 0 && p == pos[i-1]+1 {
			sc += 18
		}
	}
	span := pos[len(pos)-1] - pos[0] + 1
	sc -= min((span-len(qRunes))*6, 140)
	if sc < 200 {
		sc = 200
	}
	return Match{sc, MatchFuzzy, pos}, true
}

// MatchAny matches query against primary target and optional extra keywords/aliases,
// keeping the best match (and highlight indices only when it matched the primary).
func MatchAny(query, primary string, aliases ...string) (Match, bool) {
	best, bestOK := matchText(query, primary)
	for _, al := range aliases {
		if al == "" {
			continue
		}
		if m, ok := matchText(query, al); ok {
			m.Score -= 25 // slight preference for matching the visible primary title
			m.Indices = nil
			if !bestOK || m.better(best) {
				best, bestOK = m, true
			}
		}
	}
	return best, bestOK
}

// wordStartAt reports whether a match beginning at rs[i] starts a word: the title start,
// after a separator, at a CamelCase hump ("Land" in GoLand, "Code" in VSCode), at a
// letter/digit change, or at any Han character, each of which reads as a word.
func wordStartAt(rs []rune, i int) bool {
	if i <= 0 {
		return true
	}
	prev, r := rs[i-1], rs[i]
	switch {
	case isHan(r) || isHan(prev):
		return true
	case !unicode.IsLetter(prev) && !unicode.IsDigit(prev):
		return true
	case unicode.IsDigit(r) != unicode.IsDigit(prev):
		return true
	case unicode.IsUpper(r) && unicode.IsLower(prev):
		return true
	case unicode.IsUpper(r) && unicode.IsUpper(prev) && i+1 < len(rs) && unicode.IsLower(rs[i+1]):
		return true
	}
	return false
}

func isHan(r rune) bool { return r >= 0x4E00 && r <= 0x9FFF }

// findWordSubstr finds needle in the lowercased hay, preferring the first occurrence that
// starts a word of the original runes; it returns -1 when needle does not occur.
func findWordSubstr(orig, hay, needle []rune) (pos int, atWord bool) {
	first := -1
	for off := 0; ; {
		i := findRuneSubstr(hay[off:], needle)
		if i < 0 {
			return first, false
		}
		i += off
		if wordStartAt(orig, i) {
			return i, true
		}
		if first < 0 {
			first = i
		}
		off = i + 1
	}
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
