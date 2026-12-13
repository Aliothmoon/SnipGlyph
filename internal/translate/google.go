package translate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"SnipGlyph/internal/i18n"
)

const (
	// GoogleDefaultBaseURL is the free public Google Translate host.
	GoogleDefaultBaseURL  = "https://translate.googleapis.com"
	googleFallbackBaseURL = "https://clients5.google.com"
	googleSinglePath      = "/translate_a/single"
	googleTPath           = "/translate_a/t"
	googleMaxGetBytes     = 1500
	googleUserAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// Google calls the free Google Translate web endpoints without requiring an API key.
// Using client=dict-chrome-ex (with automatic fallback to clients5.google.com/translate_a/t
// on HTTP 429/403/5xx) avoids the strict HTTP 429 rate-limit Google applies to Go TLS
// fingerprints on client=gtx.
type Google struct {
	BaseURL string // "" for GoogleDefaultBaseURL
	HTTP    *http.Client
}

func (g *Google) Name() string { return i18n.Tr("Google 翻译") }

func googleCode(l Lang) string {
	trimmed := strings.TrimSpace(string(l))
	switch strings.ToLower(trimmed) {
	case "", "auto":
		return "auto"
	case "zh", "zh-cn", "zh-hans", "zh-chs":
		return "zh-CN"
	case "zh-tw", "zh-hk", "zh-hant", "zh-cht":
		return "zh-TW"
	default:
		return trimmed
	}
}

func fromGoogleCode(code string) Lang {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "", "auto":
		return Auto
	case "zh-cn", "zh-hans", "zh":
		return ChineseSimplified
	case "zh-tw", "zh-hk", "zh-hant":
		return ChineseTraditional
	default:
		return Lang(strings.TrimSpace(code))
	}
}

type googleTarget struct {
	endpoint string
	clientID string
	single   bool // true for /translate_a/single (adds dt=t), false for /translate_a/t
}

func googleEndpoint(base string) (endpoint string, isSingle bool) {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if b == "" {
		return GoogleDefaultBaseURL + googleSinglePath, true
	}
	lower := strings.ToLower(b)
	if strings.HasSuffix(lower, googleSinglePath) {
		return b, true
	}
	if strings.HasSuffix(lower, googleTPath) {
		return b, false
	}
	return b + googleSinglePath, true
}

func (g *Google) targets() []googleTarget {
	if strings.TrimSpace(g.BaseURL) != "" {
		ep, single := googleEndpoint(g.BaseURL)
		return []googleTarget{
			{endpoint: ep, clientID: "dict-chrome-ex", single: single},
			{endpoint: ep, clientID: "gtx", single: single},
		}
	}
	return []googleTarget{
		{endpoint: GoogleDefaultBaseURL + googleSinglePath, clientID: "dict-chrome-ex", single: true},
		{endpoint: googleFallbackBaseURL + googleTPath, clientID: "dict-chrome-ex", single: false},
		{endpoint: GoogleDefaultBaseURL + googleSinglePath, clientID: "gtx", single: true},
	}
}

func (g *Google) Translate(ctx context.Context, req Request, partial func(string)) (Result, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return Result{From: req.From}, nil
	}
	to := googleCode(req.To)
	if to == "" || strings.EqualFold(to, "auto") {
		return Result{}, i18n.Errorf("Google 翻译不支持目标语言 %s", req.To)
	}
	from := googleCode(req.From)

	client := g.HTTP
	if client == nil {
		client = http.DefaultClient
	}

	var lastErr error
	targets := g.targets()
	for i, tgt := range targets {
		out, detected, statusCode, err := g.doRequest(ctx, client, tgt, text, from, to)
		if err == nil {
			if partial != nil {
				partial(out)
			}
			resFrom := req.From
			if detected != "" {
				resFrom = fromGoogleCode(detected)
			}
			return Result{Text: out, From: resFrom}, nil
		}
		lastErr = err
		// Retry on fallback endpoints when rate-limited/blocked/server-error (or parse failure on HTML sorry page).
		if i+1 < len(targets) && shouldFallbackGoogle(statusCode) && ctx.Err() == nil {
			continue
		}
		break
	}
	return Result{}, lastErr
}

func shouldFallbackGoogle(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests ||
		statusCode == http.StatusForbidden ||
		statusCode == http.StatusBadRequest ||
		statusCode >= 500
}

func (g *Google) doRequest(ctx context.Context, client *http.Client, tgt googleTarget, text, from, to string) (string, string, int, error) {
	params := url.Values{
		"client": {tgt.clientID},
		"sl":     {from},
		"tl":     {to},
	}
	if tgt.single {
		params.Set("dt", "t")
	}

	var hreq *http.Request
	var err error
	if len(text) <= googleMaxGetBytes {
		params.Set("q", text)
		hreq, err = http.NewRequestWithContext(ctx, http.MethodGet, tgt.endpoint+"?"+params.Encode(), nil)
	} else {
		body := url.Values{"q": {text}}.Encode()
		hreq, err = http.NewRequestWithContext(ctx, http.MethodPost, tgt.endpoint+"?"+params.Encode(), strings.NewReader(body))
		if err == nil {
			hreq.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
		}
	}
	if err != nil {
		return "", "", 0, err
	}
	hreq.Header.Set("User-Agent", googleUserAgent)

	resp, err := client.Do(hreq)
	if err != nil {
		return "", "", 0, i18n.Errorf("请求 Google 翻译失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", "", resp.StatusCode, i18n.Errorf("读取 Google 翻译响应失败：%w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	out, detected, err := parseGoogleResponse(raw)
	if err != nil {
		return "", "", resp.StatusCode, err
	}
	if out == "" {
		return "", "", resp.StatusCode, errors.New(i18n.Tr("Google 翻译返回了空译文"))
	}
	return out, detected, resp.StatusCode, nil
}

// parseGoogleResponse extracts translated text and detected source language from:
//  1. /translate_a/single: [ [ [translatedChunk, origChunk, ...], ... ], null, "en", ... ]
//  2. /translate_a/t (sl=auto): [ [ "translatedText", "en" ] ]
//  3. /translate_a/t (fixed sl): [ "translatedText" ]
func parseGoogleResponse(raw []byte) (string, string, error) {
	var top []any
	if err := json.Unmarshal(raw, &top); err != nil || len(top) == 0 {
		return "", "", errors.New(i18n.Tr("解析 Google 翻译响应失败"))
	}
	// Format 3: ["translatedText", ...]
	if _, ok := top[0].(string); ok {
		var sb strings.Builder
		for _, item := range top {
			if s, ok := item.(string); ok {
				sb.WriteString(s)
			}
		}
		return sb.String(), "", nil
	}

	first, ok := top[0].([]any)
	if !ok {
		return "", "", errors.New(i18n.Tr("解析 Google 翻译响应失败"))
	}
	if len(first) == 0 {
		return "", "", nil
	}

	// Format 2: [["translatedText", "detectedLang"], ...]
	if _, ok := first[0].(string); ok {
		var sb strings.Builder
		var detected string
		for _, item := range top {
			pair, ok := item.([]any)
			if !ok || len(pair) == 0 {
				continue
			}
			if part, ok := pair[0].(string); ok {
				sb.WriteString(part)
			}
			if detected == "" && len(pair) > 1 {
				if lang, ok := pair[1].(string); ok {
					detected = lang
				}
			}
		}
		return sb.String(), detected, nil
	}

	// Format 1: [[[translatedChunk, origChunk, ...], ...], null, "detectedLang", ...]
	var sb strings.Builder
	for _, seg := range first {
		pair, ok := seg.([]any)
		if !ok || len(pair) == 0 {
			continue
		}
		if part, ok := pair[0].(string); ok {
			sb.WriteString(part)
		}
	}
	var detected string
	if len(top) > 2 {
		if s, ok := top[2].(string); ok {
			detected = s
		}
	}
	return sb.String(), detected, nil
}
