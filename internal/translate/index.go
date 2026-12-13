package translate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"SnipGlyph/internal/i18n"
)

const (
	// IndexDefaultBaseURL is Bilibili's free public Index-Translate API.
	IndexDefaultBaseURL = "https://index-translate.bilibili.com/v1"
	// IndexDefaultModel is the model the public API serves.
	IndexDefaultModel = "Index-Translate-35B-A3B"
)

// IndexTranslate is Bilibili's Index-Translate model family
// (github.com/bilibili/Index-Translate) behind an OpenAI-compatible chat
// completions API: the free public endpoint, or a self-hosted vLLM/SGLang
// server.
type IndexTranslate struct {
	BaseURL string // "" for IndexDefaultBaseURL
	Model   string // "" for IndexDefaultModel
	HTTP    *http.Client
}

func (e *IndexTranslate) Name() string { return "Index-Translate" }

// indexLangNames are the language names the model's prompts are written with
// (keys are lowercased for case-insensitive lookup).
var indexLangNames = map[string]string{
	"zh":      "简体中文",
	"zh-cn":   "简体中文",
	"zh-hans": "简体中文",
	"zh-chs":  "简体中文",
	"zh-tw":   "繁体中文",
	"zh-hk":   "繁体中文",
	"zh-hant": "繁体中文",
	"zh-cht":  "繁体中文",
	"en":      "英语",
	"ja":      "日语",
	"ko":      "韩语",
	"fr":      "法语",
	"de":      "德语",
	"es":      "西班牙语",
	"ru":      "俄语",
	"fa":      "波斯语",
	"ar":      "阿拉伯语",
	"pt":      "葡萄牙语",
	"it":      "意大利语",
	"vi":      "越南语",
	"th":      "泰语",
	"id":      "印尼语",
	"nl":      "荷兰语",
	"pl":      "波兰语",
	"tr":      "土耳其语",
	"uk":      "乌克兰语",
	"hi":      "印地语",
	"he":      "希伯来语",
	"el":      "希腊语",
	"sv":      "瑞典语",
	"cs":      "捷克语",
	"ro":      "罗马尼亚语",
	"hu":      "匈牙利语",
	"ms":      "马来语",
	"bn":      "孟加拉语",
	"ur":      "乌尔都语",
	"fil":     "菲律宾语",
	"tl":      "菲律宾语",
	"da":      "丹麦语",
	"fi":      "芬兰语",
	"no":      "挪威语",
}

func indexLangName(l Lang) string {
	trimmed := strings.TrimSpace(string(l))
	if trimmed == "" || strings.EqualFold(trimmed, string(Auto)) {
		return ""
	}
	if name, ok := indexLangNames[strings.ToLower(trimmed)]; ok {
		return name
	}
	return trimmed
}

// indexPrompt is the project's default translation prompt.
func indexPrompt(text string, from, to Lang) (string, error) {
	tgt := indexLangName(to)
	if tgt == "" {
		return "", i18n.Errorf("Index-Translate 不支持目标语言 %s", to)
	}
	src := indexLangName(from) // "" for Auto: the model detects it
	return "请将以下" + src + "文本翻译为" + tgt + "，直接输出翻译结果，不要进行任何解释。\n\n" + text, nil
}

func (e *IndexTranslate) Translate(ctx context.Context, req Request, partial func(string)) (Result, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return Result{From: req.From}, nil
	}
	prompt, err := indexPrompt(text, req.From, req.To)
	if err != nil {
		return Result{}, err
	}
	model := strings.TrimSpace(e.Model)
	if model == "" {
		model = IndexDefaultModel
	}
	body, err := json.Marshal(map[string]any{
		"model":       model,
		"messages":    []map[string]string{{"role": "user", "content": prompt}},
		"temperature": 0,
		"stream":      true,
		// The model is trained to answer with the translation directly; with
		// thinking on, the reasoning can take the translation's place.
		"chat_template_kwargs": map[string]bool{"enable_thinking": false},
	})
	if err != nil {
		return Result{}, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, indexBaseURL(e.BaseURL)+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "text/event-stream")
	client := e.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return Result{}, i18n.Errorf("请求 Index-Translate 失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if msg := indexErrorMessage(raw); msg != "" {
			return Result{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
		}
		return Result{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var out string
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		// The server ignored "stream".
		if out, err = indexReadJSON(resp.Body); err == nil && out != "" && partial != nil {
			partial(out)
		}
	} else {
		out, err = indexReadStream(resp.Body, partial)
	}
	if err != nil {
		return Result{}, err
	}
	if out == "" {
		return Result{}, errors.New(i18n.Tr("Index-Translate 返回了空译文"))
	}
	return Result{Text: out, From: req.From}, nil
}

// indexBaseURL accepts the API root with or without a trailing slash or a
// pasted /chat/completions.
func indexBaseURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	s = strings.TrimSuffix(s, "/chat/completions")
	if s == "" {
		return IndexDefaultBaseURL
	}
	return s
}

// indexChunk covers a non-streaming response, a stream chunk and an error.
type indexChunk struct {
	Choices []struct {
		Delta   struct{ Content string } `json:"delta"`
		Message struct{ Content string } `json:"message"`
	} `json:"choices"`
	Error json.RawMessage `json:"error"`
}

// errorMessage reads an OpenAI-style error field: {"message": ...} or a
// bare string.
func errorMessage(field json.RawMessage) string {
	var obj struct{ Message string }
	if json.Unmarshal(field, &obj) == nil && obj.Message != "" {
		return obj.Message
	}
	var s string
	_ = json.Unmarshal(field, &s)
	return s
}

// indexErrorMessage digs the message out of an error response body.
func indexErrorMessage(raw []byte) string {
	var c indexChunk
	if json.Unmarshal(raw, &c) != nil {
		return ""
	}
	return errorMessage(c.Error)
}

func indexReadJSON(r io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(r, 4<<20))
	if err != nil {
		return "", err
	}
	var c indexChunk
	if err := json.Unmarshal(raw, &c); err != nil {
		return "", err
	}
	if msg := errorMessage(c.Error); msg != "" {
		return "", errors.New(msg)
	}
	if len(c.Choices) == 0 {
		return "", nil
	}
	return stripThink(c.Choices[0].Message.Content), nil
}

// indexReadStream reads server-sent chat completion chunks, calling partial
// with the translation so far.
func indexReadStream(r io.Reader, partial func(string)) (string, error) {
	var acc strings.Builder
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "data:")
		if !ok {
			continue // blank separators, comments, event names
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var c indexChunk
		if json.Unmarshal([]byte(data), &c) != nil {
			continue
		}
		if msg := errorMessage(c.Error); msg != "" {
			return "", errors.New(msg)
		}
		if len(c.Choices) == 0 {
			continue
		}
		delta := c.Choices[0].Delta.Content
		if delta == "" {
			continue
		}
		acc.WriteString(delta)
		if partial != nil {
			if cur := stripThink(acc.String()); cur != "" {
				partial(cur)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return stripThink(acc.String()), nil
}

// stripThink drops a <think> block from servers that ignore
// enable_thinking; an unfinished block yields "".
func stripThink(s string) string {
	if i := strings.Index(s, "</think>"); i >= 0 {
		return strings.TrimSpace(s[i+len("</think>"):])
	}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "<think>") {
		return ""
	}
	return s
}
