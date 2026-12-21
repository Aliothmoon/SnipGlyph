package ai

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/netx"
	"SnipGlyph/internal/translate"
)

// ProviderKind selects the AI / translation backend.
type ProviderKind string

const (
	ProviderOpenAI ProviderKind = "openai" // OpenAI-compatible VLM (DeepSeek, GPT-4o, Claude, Qwen-VL, Gemini, Ollama)
	ProviderBaidu  ProviderKind = "baidu"  // Baidu Fanyi API
	ProviderYoudao ProviderKind = "youdao" // Youdao Zhiyun API
	ProviderGoogle ProviderKind = "google" // Free Google Translate web endpoint
	ProviderIndex  ProviderKind = "index"  // Free Bilibili Index-Translate endpoint
)

const (
	DefaultBaseURL = "https://api.deepseek.com"
	DefaultModel   = "deepseek-flash"
)

// Config holds user-configured credentials and endpoints (encrypted at rest via DPAPI in config.Secret).
type Config struct {
	Provider        ProviderKind `json:"provider"`
	BaseURL         string       `json:"base_url"`   // Default: https://api.deepseek.com
	APIKey          string       `json:"api_key"`    // OpenAI-compatible bearer token
	Model           string       `json:"model"`      // Default: deepseek-flash (or gpt-4o-mini / qwen2.5-vl on Ollama)
	AppID           string       `json:"app_id"`     // Baidu / Youdao AppID
	AppSecret       string       `json:"app_secret"` // Baidu / Youdao Secret Key
	Proxy           string       `json:"proxy,omitempty"`
	HTTP            *http.Client `json:"-"`
	TimeoutSec      int          `json:"timeout_sec"`
	Vision          bool         `json:"vision,omitempty"`
	DisableVision   bool         `json:"disable_vision,omitempty"`
	ReasoningEffort string       `json:"reasoning_effort,omitempty"` // none / low / medium / high; empty means low
	MaxConcurrency  int          `json:"max_concurrency,omitempty"`
}

// Reasoning effort levels, sent as the OpenAI-compatible reasoning_effort field.
const (
	ReasoningNone   = "none"
	ReasoningLow    = "low"
	ReasoningMedium = "medium"
	ReasoningHigh   = "high"
)

// NormalizeReasoningEffort maps a configured effort to one of the levels above;
// empty or unknown values mean low.
func NormalizeReasoningEffort(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "off", "disabled":
		return ReasoningNone
	case "medium":
		return ReasoningMedium
	case "high", "xhigh", "max":
		return ReasoningHigh
	}
	return ReasoningLow
}

// effortRejected remembers the endpoint+model pairs that refused reasoning_effort, so
// later requests to them skip it instead of failing and retrying every time.
var effortRejected sync.Map

// DefaultConfig returns sensible defaults ready for OpenAI-compatible (DeepSeek default) or local Ollama endpoints.
func DefaultConfig() Config {
	return Config{
		Provider:   ProviderOpenAI,
		BaseURL:    DefaultBaseURL,
		Model:      DefaultModel,
		TimeoutSec: 45,
	}
}

// Language represents one of the 17 target languages (plus Auto).
type Language struct {
	Code       string
	Name       string
	BaiduCode  string
	YoudaoCode string
}

// SupportedLanguages lists all 17 target languages from translation specification.
var SupportedLanguages = []Language{
	{Code: "zh", Name: "简体中文", BaiduCode: "zh", YoudaoCode: "zh-CHS"},
	{Code: "zh-TW", Name: "繁體中文", BaiduCode: "cht", YoudaoCode: "zh-CHT"},
	{Code: "en", Name: "English", BaiduCode: "en", YoudaoCode: "en"},
	{Code: "ja", Name: "日本語", BaiduCode: "jp", YoudaoCode: "ja"},
	{Code: "ko", Name: "한국어", BaiduCode: "kor", YoudaoCode: "ko"},
	{Code: "fr", Name: "Français", BaiduCode: "fra", YoudaoCode: "fr"},
	{Code: "de", Name: "Deutsch", BaiduCode: "de", YoudaoCode: "de"},
	{Code: "es", Name: "Español", BaiduCode: "spa", YoudaoCode: "es"},
	{Code: "ru", Name: "Русский", BaiduCode: "ru", YoudaoCode: "ru"},
	{Code: "pt", Name: "Português", BaiduCode: "pt", YoudaoCode: "pt"},
	{Code: "it", Name: "Italiano", BaiduCode: "it", YoudaoCode: "it"},
	{Code: "ar", Name: "العربية", BaiduCode: "ara", YoudaoCode: "ar"},
	{Code: "th", Name: "ไทย", BaiduCode: "th", YoudaoCode: "th"},
	{Code: "vi", Name: "Tiếng Việt", BaiduCode: "vie", YoudaoCode: "vi"},
	{Code: "id", Name: "Bahasa Indonesia", BaiduCode: "id", YoudaoCode: "id"},
	{Code: "nl", Name: "Nederlands", BaiduCode: "nl", YoudaoCode: "nl"},
	{Code: "pl", Name: "Polski", BaiduCode: "pl", YoudaoCode: "pl"},
}

// LookupLanguage resolves a language code to its Language descriptor.
func LookupLanguage(code string) Language {
	trimmed := strings.TrimSpace(code)
	lower := strings.ToLower(trimmed)
	switch lower {
	case "zh-hans", "zh-cn", "zh-chs":
		return SupportedLanguages[0]
	case "zh-hant", "zh-tw", "zh-cht", "zh-hk":
		return SupportedLanguages[1]
	}
	for _, l := range SupportedLanguages {
		if strings.EqualFold(l.Code, trimmed) {
			return l
		}
	}
	if trimmed != "" && lower != "auto" {
		baidu := trimmed
		switch lower {
		case "fa":
			baidu = "per"
		case "ja":
			baidu = "jp"
		case "ko":
			baidu = "kor"
		case "fr":
			baidu = "fra"
		case "es":
			baidu = "spa"
		case "ar":
			baidu = "ara"
		case "vi":
			baidu = "vie"
		}
		return Language{Code: trimmed, Name: trimmed, BaiduCode: baidu, YoudaoCode: trimmed}
	}
	return SupportedLanguages[2] // English fallback
}

// DetectSimpleLanguage performs fast script-based language detection for automatic fallback routing.
func DetectSimpleLanguage(text string) string {
	var han, kana, hangul, cyrillic, arabic, thai, latin int
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.In(r, unicode.Hangul):
			hangul++
		case unicode.In(r, unicode.Han):
			han++
		case unicode.In(r, unicode.Cyrillic):
			cyrillic++
		case unicode.In(r, unicode.Arabic):
			arabic++
		case unicode.In(r, unicode.Thai):
			thai++
		case unicode.In(r, unicode.Latin):
			latin++
		}
	}
	if kana > 0 && kana*3 >= han {
		return "ja"
	}
	if hangul > 0 && hangul >= han {
		return "ko"
	}
	if han > 0 && han*2 >= latin {
		return "zh"
	}
	if cyrillic > latin {
		return "ru"
	}
	if arabic > latin {
		return "ar"
	}
	if thai > latin {
		return "th"
	}
	return "en"
}

// ResolveTargetLanguage applies fallback-language rule: if detected source language
// equals primary target, automatically switch to fallback (default "en", or "zh" if primary == "en").
func ResolveTargetLanguage(sampleText, primary, fallback string) (from, to string) {
	detected := DetectSimpleLanguage(sampleText)
	if primary == "" {
		primary = "zh"
	}
	if fallback == "" {
		if primary == "en" {
			fallback = "zh"
		} else {
			fallback = "en"
		}
	}
	if strings.EqualFold(detected, primary) || (strings.HasPrefix(primary, "zh") && detected == "zh") {
		return detected, fallback
	}
	return detected, primary
}

// DetectLanguageWithConfidence returns the dominant script language code and a 0..1
// confidence score (fraction of script-bearing letters belonging to the winner).
func DetectLanguageWithConfidence(sampleText string) (string, float64) {
	var han, kana, hangul, cyrillic, arabic, thai, latin int
	for _, r := range sampleText {
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.In(r, unicode.Hangul):
			hangul++
		case unicode.In(r, unicode.Han):
			han++
		case unicode.In(r, unicode.Cyrillic):
			cyrillic++
		case unicode.In(r, unicode.Arabic):
			arabic++
		case unicode.In(r, unicode.Thai):
			thai++
		case unicode.In(r, unicode.Latin):
			latin++
		}
	}
	total := han + kana + hangul + cyrillic + arabic + thai + latin
	if total == 0 {
		return "en", 0
	}
	lang := DetectSimpleLanguage(sampleText)
	var dom int
	switch lang {
	case "ja":
		dom = kana + han
	case "ko":
		dom = hangul
	case "zh":
		dom = han
	case "ru":
		dom = cyrillic
	case "ar":
		dom = arabic
	case "th":
		dom = thai
	default:
		dom = latin
	}
	return lang, float64(dom) / float64(total)
}

// ResolveTargetLanguageWithThreshold switches from primary to fallback only when the
// detected source language equals primary AND its script confidence meets minConfidence
// (clamped to [0.30, 1.00], default 0.60 when <= 0).
func ResolveTargetLanguageWithThreshold(sampleText, primary, fallback string, minConfidence float64) (from, to string) {
	if minConfidence <= 0 {
		minConfidence = 0.60
	}
	if minConfidence < 0.30 {
		minConfidence = 0.30
	} else if minConfidence > 1.0 {
		minConfidence = 1.0
	}
	detected, conf := DetectLanguageWithConfidence(sampleText)
	if primary == "" {
		primary = "zh"
	}
	if fallback == "" {
		if primary == "en" {
			fallback = "zh"
		} else {
			fallback = "en"
		}
	}
	sameAsPrimary := strings.EqualFold(detected, primary) || (strings.HasPrefix(primary, "zh") && detected == "zh")
	if sameAsPrimary && conf >= minConfidence {
		return detected, fallback
	}
	return detected, primary
}

// CellMerge describes a rectangular merged cell range (0-based inclusive).
type CellMerge struct {
	R0 int `json:"r0"`
	C0 int `json:"c0"`
	R1 int `json:"r1"`
	C1 int `json:"c1"`
}

// TableResult holds a recognized spreadsheet table.
type TableResult struct {
	Rows   [][]string  `json:"rows"`
	Merges []CellMerge `json:"merges,omitempty"`
}

// FormulaItem represents one mathematical formula recognized from an image.
type FormulaItem struct {
	LaTeX   string `json:"latex"`
	Display bool   `json:"display"`
}

// DocumentResult holds Markdown output from Document Recognition.
type DocumentResult struct {
	Markdown string `json:"markdown"`
}

// TranslateBlock maps one OCR line box to its original and translated strings.
type TranslateBlock struct {
	Box        image.Rectangle `json:"box"`
	Source     string          `json:"source"`
	Translated string          `json:"translated"`
}

// Table recognition image limits matching standard.
const (
	MaxTableWidthPx  = 8000
	MaxTableHeightPx = 30000
)

var (
	ErrUnconfigured   = errors.New("ai: provider API key / endpoint not configured")
	ErrImageTooBig    = errors.New("ai: image exceeds table recognition size limit (8000x30000 px)")
	ErrVisionDisabled = errors.New("ai: vision input is disabled for the selected model")
)

// Client calls the configured pluggable AI/translation provider.
type Client struct {
	cfg  Config
	http *http.Client
	sem  chan struct{}
}

// NewClient constructs a pluggable AI/translation Client.
func NewClient(cfg Config) *Client {
	if cfg.TimeoutSec <= 0 {
		cfg.TimeoutSec = 45
	}
	if cfg.Provider == "" {
		cfg.Provider = ProviderOpenAI
	}
	if cfg.Provider == ProviderOpenAI {
		cfg.BaseURL = NormalizeOpenAIBaseURL(cfg.BaseURL)
		if cfg.BaseURL == "" {
			cfg.BaseURL = DefaultBaseURL
		}
	} else {
		cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	}
	if cfg.Model == "" && cfg.Provider == ProviderOpenAI {
		cfg.Model = DefaultModel
	}
	maxConc := cfg.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 4
	} else if maxConc > 16 {
		maxConc = 16
	}
	cfg.MaxConcurrency = maxConc
	hc := cfg.HTTP
	if hc == nil {
		if c, err := netx.Client(cfg.Proxy); err == nil && c != nil {
			cp := *c
			cp.Timeout = time.Duration(cfg.TimeoutSec) * time.Second
			hc = &cp
		} else {
			hc = &http.Client{Timeout: time.Duration(cfg.TimeoutSec) * time.Second}
		}
	}
	return &Client{
		cfg:  cfg,
		http: hc,
		sem:  make(chan struct{}, maxConc),
	}
}

// Provider reports the active provider kind configured on c.
func (c *Client) Provider() ProviderKind {
	if c == nil {
		return ""
	}
	return c.cfg.Provider
}

// IsLocalEndpoint reports whether rawURL points to localhost, a loopback address,
// a .local mDNS host, or an RFC-1918/private LAN address (Ollama, LM Studio, vLLM, llama.cpp, etc.).
func IsLocalEndpoint(rawURL string) bool {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return false
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
}

// TranslateText translates plain text via OpenAI-compatible VLM, Baidu, or Youdao.
func (c *Client) TranslateText(ctx context.Context, text, from, to string) (string, error) {
	return c.TranslateTextStream(ctx, text, from, to, nil)
}

// PromptStream sends a free-form text prompt to an OpenAI-compatible endpoint and invokes
// partial with accumulated output chunks when streaming.
func (c *Client) PromptStream(ctx context.Context, prompt string, partial func(string)) (string, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return "", nil
	}
	if c.cfg.Provider != "" && c.cfg.Provider != ProviderOpenAI {
		return "", fmt.Errorf("AI 快捷操作需要配置 OpenAI 兼容模型接口（当前：%s）", c.cfg.Provider)
	}
	if partial != nil {
		return c.chatCompletionStream(ctx, prompt, partial)
	}
	return c.chatCompletion(ctx, prompt, nil)
}

// TranslateTextStream translates plain text and invokes partial with accumulated output
// when using an OpenAI-compatible endpoint with SSE streaming.
func (c *Client) TranslateTextStream(ctx context.Context, text, from, to string, partial func(string)) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}
	switch c.cfg.Provider {
	case ProviderBaidu:
		return c.translateBaidu(ctx, text, from, to)
	case ProviderYoudao:
		return c.translateYoudao(ctx, text, from, to)
	case ProviderGoogle:
		eng := &translate.Google{BaseURL: c.cfg.BaseURL, HTTP: c.http}
		res, err := eng.Translate(ctx, translate.Request{Text: text, From: translate.Lang(from), To: translate.Lang(to)}, partial)
		return res.Text, err
	case ProviderIndex:
		eng := &translate.IndexTranslate{BaseURL: c.cfg.BaseURL, Model: c.cfg.Model, HTTP: c.http}
		res, err := eng.Translate(ctx, translate.Request{Text: text, From: translate.Lang(from), To: translate.Lang(to)}, partial)
		return res.Text, err
	default:
		lang := LookupLanguage(to)
		prompt := fmt.Sprintf("Translate the following text into %s (%s). Output ONLY the translation without explanation or markdown fences:\n\n%s", lang.Name, lang.Code, text)
		if partial != nil {
			return c.chatCompletionStream(ctx, prompt, partial)
		}
		return c.chatCompletion(ctx, prompt, nil)
	}
}

// TranslateBlocks translates a slice of OCR text blocks while preserving 1:1 block correspondence
// for in-place Image-to-Image translation.
func (c *Client) TranslateBlocks(ctx context.Context, blocks []TranslateBlock, from, to string) ([]TranslateBlock, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	out := append([]TranslateBlock(nil), blocks...)
	// Join with unique sentinel lines so Baidu/Youdao/OpenAI preserve exact block boundaries in a single call!
	var lines []string
	for i, b := range out {
		clean := strings.ReplaceAll(strings.TrimSpace(b.Source), "\n", " ")
		lines = append(lines, fmt.Sprintf("[%d] %s", i, clean))
	}
	if c.cfg.Provider == ProviderOpenAI {
		lang := LookupLanguage(to)
		prompt := fmt.Sprintf(
			"Translate each numbered line below into %s (%s). Return ONLY a JSON string array with exactly %d translated strings in the same order:\n%s",
			lang.Name, lang.Code, len(out), strings.Join(lines, "\n"),
		)
		raw, err := c.chatCompletion(ctx, prompt, nil)
		if err != nil {
			return nil, err
		}
		var arr []string
		if err := json.Unmarshal([]byte(extractJSONPayload(raw)), &arr); err == nil && len(arr) == len(out) {
			for i := range out {
				out[i].Translated = strings.TrimSpace(arr[i])
			}
			return out, nil
		}
		// Fallback line-by-line parse.
		respLines := strings.Split(strings.TrimSpace(raw), "\n")
		for i := range out {
			if i < len(respLines) {
				out[i].Translated = stripLinePrefix(respLines[i])
			} else {
				out[i].Translated = out[i].Source
			}
		}
		return out, nil
	}

	// Baidu / Youdao: newline-separated batch preserves 1:1 line order!
	var rawLines []string
	for _, b := range out {
		rawLines = append(rawLines, strings.ReplaceAll(strings.TrimSpace(b.Source), "\n", " "))
	}
	tr, err := c.TranslateText(ctx, strings.Join(rawLines, "\n"), from, to)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(tr, "\n")
	for i := range out {
		if i < len(parts) && strings.TrimSpace(parts[i]) != "" {
			out[i].Translated = strings.TrimSpace(parts[i])
		} else {
			out[i].Translated = out[i].Source
		}
	}
	return out, nil
}

// RecognizeTable extracts a structured table (rows + merged cell ranges) from an image via multimodal VLM.
func (c *Client) RecognizeTable(ctx context.Context, img *image.NRGBA) (TableResult, error) {
	if img == nil || img.Bounds().Empty() {
		return TableResult{}, errors.New("ai: empty image")
	}
	if img.Bounds().Dx() > MaxTableWidthPx || img.Bounds().Dy() > MaxTableHeightPx {
		return TableResult{}, ErrImageTooBig
	}
	prompt := `Extract the table in this image into strict JSON with schema: {"rows":[["cell1","cell2"]],"merges":[{"r0":0,"c0":0,"r1":0,"c1":1}]}. Every row must have the same number of columns. Output JSON only.`
	raw, err := c.chatCompletion(ctx, prompt, img)
	if err != nil {
		return TableResult{}, err
	}
	var res TableResult
	if err := json.Unmarshal([]byte(extractJSONPayload(raw)), &res); err == nil && len(res.Rows) > 0 {
		normalizeTableRows(&res)
		return res, nil
	}
	// Graceful fallback: parse Markdown pipe table if model ignored JSON instruction.
	res = parseMarkdownTable(raw)
	if len(res.Rows) == 0 {
		return TableResult{}, fmt.Errorf("ai: could not parse table from model response")
	}
	normalizeTableRows(&res)
	return res, nil
}

// RecognizeFormulas extracts one or more mathematical formulas as pure LaTeX via multimodal VLM.
func (c *Client) RecognizeFormulas(ctx context.Context, img *image.NRGBA) ([]FormulaItem, error) {
	if img == nil || img.Bounds().Empty() {
		return nil, errors.New("ai: empty image")
	}
	prompt := `Recognize all mathematical formulas in this image. Return ONLY a JSON array of objects [{"latex":"...","display":true}] with pure LaTeX (do NOT wrap in $ or \[ delimiters).`
	raw, err := c.chatCompletion(ctx, prompt, img)
	if err != nil {
		return nil, err
	}
	var items []FormulaItem
	if err := json.Unmarshal([]byte(extractJSONPayload(raw)), &items); err == nil && len(items) > 0 {
		for i := range items {
			items[i].LaTeX = trimMathDelimiters(items[i].LaTeX)
		}
		return items, nil
	}
	// Fallback: treat trimmed response as single formula.
	clean := trimMathDelimiters(raw)
	if clean == "" {
		return nil, errors.New("ai: empty formula response")
	}
	return []FormulaItem{{LaTeX: clean, Display: true}}, nil
}

// RecognizeDocument converts a document/page screenshot into clean Markdown with inline/display LaTeX math.
func (c *Client) RecognizeDocument(ctx context.Context, img *image.NRGBA) (DocumentResult, error) {
	if img == nil || img.Bounds().Empty() {
		return DocumentResult{}, errors.New("ai: empty image")
	}
	prompt := `Convert this document image faithfully into clean GitHub-flavored Markdown. Preserve headings, lists, tables, and wrap inline math in $...$ and display equations in $$...$$. Output Markdown only.`
	raw, err := c.chatCompletion(ctx, prompt, img)
	if err != nil {
		return DocumentResult{}, err
	}
	md := strings.TrimSpace(raw)
	md = strings.TrimPrefix(md, "```markdown")
	md = strings.TrimPrefix(md, "```md")
	md = strings.TrimPrefix(md, "```")
	md = strings.TrimSuffix(md, "```")
	return DocumentResult{Markdown: strings.TrimSpace(md)}, nil
}

// ---------- OpenAI-Compatible Multimodal Chat Completions ----------

// uploadPNGEffort picks the oxipng preset for an image about to be sent to a model. Up to
// a full-HD screen, preset 1 takes UI screenshots about 40% under a fast PNG in ~0.1 s
// (preset 2 saves barely more at twice the time); larger images get preset 0, which
// still saves about a third without holding the request back for seconds.
func uploadPNGEffort(b image.Rectangle) uint8 {
	if b.Dx()*b.Dy() <= 1920*1080 {
		return 1
	}
	return 0
}

// encodeUploadPNG encodes img as a lossless PNG as small as is quick to make, since it
// travels base64-encoded inside the request. The native engine re-filters and
// recompresses the stream when it is linked in.
func encodeUploadPNG(img *image.NRGBA) ([]byte, error) {
	data, err := imgio.EncodePNG(img, imgio.Small)
	if err != nil || !native.Available() {
		return data, err
	}
	if opt, err := native.OptimizePNG(data, uploadPNGEffort(img.Bounds()), true, "strip", 0); err == nil && len(opt) > 0 && len(opt) < len(data) {
		return opt, nil
	}
	return data, nil
}

func (c *Client) chatCompletion(ctx context.Context, prompt string, img *image.NRGBA) (string, error) {
	if img != nil && c.cfg.DisableVision {
		return "", ErrVisionDisabled
	}
	base := NormalizeOpenAIBaseURL(c.cfg.BaseURL)
	if base == "" {
		return "", ErrUnconfigured
	}
	if err := c.acquireSlot(ctx); err != nil {
		return "", err
	}
	defer c.releaseSlot()
	// Allow keyless local/LAN endpoints (Ollama, LM Studio, vLLM, llama.cpp); require APIKey for remote endpoints.
	if !IsLocalEndpoint(base) && strings.TrimSpace(c.cfg.APIKey) == "" {
		return "", ErrUnconfigured
	}

	var userContent any
	if img != nil {
		pngData, err := encodeUploadPNG(img)
		if err != nil {
			return "", err
		}
		dataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngData)
		userContent = []map[string]any{
			{"type": "text", "text": prompt},
			{"type": "image_url", "image_url": map[string]string{"url": dataURI}},
		}
	} else {
		userContent = prompt
	}

	reqBody := map[string]any{
		"model": c.cfg.Model,
		"messages": []map[string]any{
			{"role": "user", "content": userContent},
		},
		"temperature": 0.1,
	}
	resp, err := c.postChat(ctx, base, reqBody, false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("ai: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("ai: empty choices in completion response")
	}
	return StripReasoningThink(strings.TrimSpace(parsed.Choices[0].Message.Content)), nil
}

// postChat sends one /chat/completions request carrying the configured reasoning
// effort. When the endpoint rejects that field (a model without reasoning, or a level
// it does not offer) it retries once without it and stops sending it to that model.
func (c *Client) postChat(ctx context.Context, base string, body map[string]any, stream bool) (*http.Response, error) {
	key := base + "\x00" + c.cfg.Model
	_, rejected := effortRejected.Load(key)
	withEffort := !rejected
	for {
		if withEffort {
			body["reasoning_effort"] = NormalizeReasoningEffort(c.cfg.ReasoningEffort)
		} else {
			delete(body, "reasoning_effort")
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if stream {
			req.Header.Set("Accept", "text/event-stream")
		}
		if c.cfg.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		if !withEffort || (resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnprocessableEntity) {
			return resp, nil
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		resp.Body.Close()
		low := strings.ToLower(string(msg))
		if !strings.Contains(low, "reasoning") && !strings.Contains(low, "effort") && !strings.Contains(low, "think") {
			return nil, fmt.Errorf("ai: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		effortRejected.Store(key, true)
		withEffort = false
	}
}

// chatCompletionStream requests SSE tokens from an OpenAI-compatible /chat/completions endpoint,
// calling partial with accumulated text on each delta, and falls back gracefully if the server
// replies with a non-streaming JSON body.
func (c *Client) chatCompletionStream(ctx context.Context, prompt string, partial func(string)) (string, error) {
	base := NormalizeOpenAIBaseURL(c.cfg.BaseURL)
	if base == "" {
		return "", ErrUnconfigured
	}
	if err := c.acquireSlot(ctx); err != nil {
		return "", err
	}
	defer c.releaseSlot()
	if !IsLocalEndpoint(base) && strings.TrimSpace(c.cfg.APIKey) == "" {
		return "", ErrUnconfigured
	}
	reqBody := map[string]any{
		"model": c.cfg.Model,
		"messages": []map[string]any{
			{"role": "user", "content": prompt},
		},
		"temperature": 0.1,
		"stream":      true,
	}
	resp, err := c.postChat(ctx, base, reqBody, true)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		return "", fmt.Errorf("ai: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return "", err
		}
		var parsed struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return "", err
		}
		if len(parsed.Choices) == 0 {
			return "", errors.New("ai: empty choices in completion response")
		}
		out := StripReasoningThink(strings.TrimSpace(parsed.Choices[0].Message.Content))
		if partial != nil && out != "" {
			partial(out)
		}
		return out, nil
	}

	var acc strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil || len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta.Content
		if delta == "" {
			delta = chunk.Choices[0].Message.Content
		}
		if delta != "" {
			acc.WriteString(delta)
			if partial != nil {
				cur := StripReasoningThink(acc.String())
				if cur != "" {
					partial(cur)
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	out := StripReasoningThink(strings.TrimSpace(acc.String()))
	if out == "" {
		return "", errors.New("ai: empty streaming completion response")
	}
	return out, nil
}

// ---------- Baidu Fanyi API ----------

func (c *Client) translateBaidu(ctx context.Context, text, from, to string) (string, error) {
	if c.cfg.AppID == "" || c.cfg.AppSecret == "" {
		return "", ErrUnconfigured
	}
	endpoint := c.cfg.BaseURL
	if endpoint == "" || strings.Contains(endpoint, "openai.com") || strings.Contains(endpoint, "deepseek.com") {
		endpoint = "https://fanyi-api.baidu.com/api/trans/vip/translate"
	}
	fromCode := "auto"
	if from != "" && from != "auto" {
		fromCode = LookupLanguage(from).BaiduCode
	}
	toCode := LookupLanguage(to).BaiduCode
	salt := strconv.FormatInt(time.Now().UnixNano(), 10)
	sum := md5.Sum([]byte(c.cfg.AppID + text + salt + c.cfg.AppSecret))
	sign := hex.EncodeToString(sum[:])

	form := url.Values{
		"q":     {text},
		"from":  {fromCode},
		"to":    {toCode},
		"appid": {c.cfg.AppID},
		"salt":  {salt},
		"sign":  {sign},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var res struct {
		ErrorCode   string `json:"error_code"`
		ErrorMsg    string `json:"error_msg"`
		TransResult []struct {
			Dst string `json:"dst"`
		} `json:"trans_result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return "", err
	}
	if res.ErrorCode != "" && res.ErrorCode != "52000" {
		return "", fmt.Errorf("baidu translate error %s: %s", res.ErrorCode, res.ErrorMsg)
	}
	var out []string
	for _, item := range res.TransResult {
		out = append(out, item.Dst)
	}
	return strings.Join(out, "\n"), nil
}

// ---------- Youdao Zhiyun API v3 ----------

func (c *Client) translateYoudao(ctx context.Context, text, from, to string) (string, error) {
	if c.cfg.AppID == "" || c.cfg.AppSecret == "" {
		return "", ErrUnconfigured
	}
	endpoint := c.cfg.BaseURL
	if endpoint == "" || strings.Contains(endpoint, "openai.com") || strings.Contains(endpoint, "deepseek.com") {
		endpoint = "https://openapi.youdao.com/api"
	}
	fromCode := "auto"
	if from != "" && from != "auto" {
		fromCode = LookupLanguage(from).YoudaoCode
	}
	toCode := LookupLanguage(to).YoudaoCode
	salt := strconv.FormatInt(time.Now().UnixNano(), 10)
	curtime := strconv.FormatInt(time.Now().Unix(), 10)
	sign := YoudaoSignV3(c.cfg.AppID, text, salt, curtime, c.cfg.AppSecret)

	form := url.Values{
		"q":        {text},
		"from":     {fromCode},
		"to":       {toCode},
		"appKey":   {c.cfg.AppID},
		"salt":     {salt},
		"sign":     {sign},
		"signType": {"v3"},
		"curtime":  {curtime},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var res struct {
		ErrorCode   string   `json:"errorCode"`
		Translation []string `json:"translation"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return "", err
	}
	if res.ErrorCode != "0" {
		return "", fmt.Errorf("youdao translate error %s", res.ErrorCode)
	}
	return strings.Join(res.Translation, "\n"), nil
}

// YoudaoSignV3 computes Youdao OpenAPI v3 SHA-256 signature.
func YoudaoSignV3(appKey, q, salt, curtime, secret string) string {
	runes := []rune(q)
	input := q
	if len(runes) > 20 {
		input = string(runes[:10]) + strconv.Itoa(len(runes)) + string(runes[len(runes)-10:])
	}
	sum := sha256.Sum256([]byte(appKey + input + salt + curtime + secret))
	return hex.EncodeToString(sum[:])
}

// ---------- Parsing Helpers ----------

func extractJSONPayload(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "```"); idx >= 0 {
		rest := s[idx+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.Index(rest, "```"); end >= 0 {
			s = strings.TrimSpace(rest[:end])
		}
	}
	objIdx := strings.IndexByte(s, '{')
	arrIdx := strings.IndexByte(s, '[')
	start := -1
	var endCh byte
	if arrIdx >= 0 && (objIdx < 0 || arrIdx < objIdx) {
		start, endCh = arrIdx, ']'
	} else if objIdx >= 0 {
		start, endCh = objIdx, '}'
	}
	if start >= 0 {
		if end := strings.LastIndexByte(s, endCh); end > start {
			return s[start : end+1]
		}
	}
	return s
}

func stripLinePrefix(line string) string {
	s := strings.TrimSpace(line)
	if strings.HasPrefix(s, "[") {
		if idx := strings.IndexByte(s, ']'); idx > 0 && idx < 6 {
			s = strings.TrimSpace(s[idx+1:])
		}
	}
	return s
}

func trimMathDelimiters(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```latex")
	s = strings.TrimPrefix(s, "```tex")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	for _, pair := range [][2]string{{"$$", "$$"}, {"\\[", "\\]"}, {"\\(", "\\)"}, {"$", "$"}} {
		if strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) && len(s) > len(pair[0])+len(pair[1]) {
			s = strings.TrimSpace(s[len(pair[0]) : len(s)-len(pair[1])])
		}
	}
	return s
}

func parseMarkdownTable(raw string) TableResult {
	var res TableResult
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, "|") {
			continue
		}
		line = strings.Trim(line, "|")
		parts := strings.Split(line, "|")
		isSep := true
		row := make([]string, len(parts))
		for i, p := range parts {
			cell := strings.TrimSpace(p)
			row[i] = cell
			if strings.Trim(cell, "-: ") != "" {
				isSep = false
			}
		}
		if isSep {
			continue
		}
		res.Rows = append(res.Rows, row)
	}
	return res
}

func normalizeTableRows(res *TableResult) {
	maxCols := 0
	for _, r := range res.Rows {
		if len(r) > maxCols {
			maxCols = len(r)
		}
	}
	for i := range res.Rows {
		for len(res.Rows[i]) < maxCols {
			res.Rows[i] = append(res.Rows[i], "")
		}
	}
}

// NormalizeOpenAIBaseURL trims trailing slashes and strips redundant /chat/completions,
// /completions, or /models suffixes so pasted endpoint URLs work seamlessly.
func NormalizeOpenAIBaseURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	for _, suf := range []string{"/chat/completions", "/completions", "/models"} {
		if strings.HasSuffix(lower, suf) {
			s = strings.TrimRight(s[:len(s)-len(suf)], "/")
			break
		}
	}
	return s
}

// StripReasoningThink removes <think>...</think> reasoning blocks emitted by reasoning models.
func StripReasoningThink(s string) string {
	for {
		i := indexASCIIFold(s, "<think>")
		if i < 0 {
			break
		}
		j := indexASCIIFold(s[i:], "</think>")
		if j < 0 {
			s = s[:i]
			break
		}
		s = s[:i] + s[i+j+len("</think>"):]
	}
	return strings.TrimSpace(s)
}

// indexASCIIFold finds the ASCII tag in s ignoring ASCII case. It works on s's own bytes:
// lowercasing s first can change its length (İ grows, the Kelvin sign shrinks), so offsets
// found in the lowercased copy would cut s in the wrong place.
func indexASCIIFold(s, tag string) int {
	for i := 0; i+len(tag) <= len(s); i++ {
		match := true
		for k := 0; k < len(tag); k++ {
			c := s[i+k]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != tag[k] {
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

func (c *Client) acquireSlot(ctx context.Context) error {
	if c == nil || c.sem == nil {
		return nil
	}
	select {
	case c.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) releaseSlot() {
	if c == nil || c.sem == nil {
		return
	}
	select {
	case <-c.sem:
	default:
	}
}

// FetchModels queries GET <BaseURL>/models on an OpenAI-compatible server and returns sorted model IDs.
func (c *Client) FetchModels(ctx context.Context) ([]string, error) {
	base := NormalizeOpenAIBaseURL(c.cfg.BaseURL)
	if base == "" {
		return nil, ErrUnconfigured
	}
	if !IsLocalEndpoint(base) && strings.TrimSpace(c.cfg.APIKey) == "" {
		return nil, ErrUnconfigured
	}
	if err := c.acquireSlot(ctx); err != nil {
		return nil, err
	}
	defer c.releaseSlot()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("ai models HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		if id := strings.TrimSpace(m.ID); id != "" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}
