package ai

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLanguageFallbackAndYoudaoSign(t *testing.T) {
	if len(SupportedLanguages) != 17 {
		t.Fatalf("expected 17 supported languages, got %d", len(SupportedLanguages))
	}
	// Chinese source with primary target "zh" must switch to fallback "en"!
	from, to := ResolveTargetLanguage("你好世界，这是一个测试", "zh", "en")
	if from != "zh" || to != "en" {
		t.Fatalf("expected (zh -> en), got (%s -> %s)", from, to)
	}
	// English source with primary target "zh" stays "zh".
	from2, to2 := ResolveTargetLanguage("Hello world screenshot test", "zh", "en")
	if from2 != "en" || to2 != "zh" {
		t.Fatalf("expected (en -> zh), got (%s -> %s)", from2, to2)
	}
	// Youdao v3 sign for >20 rune input must produce 64-char SHA-256 hex.
	sig := YoudaoSignV3("app1", "This is a long input string exceeding twenty characters!", "salt1", "1700000000", "sec1")
	if len(sig) != 64 {
		t.Fatalf("expected 64-char SHA256 hex, got %d", len(sig))
	}
}

func TestOpenAICompatibleMultimodalProviders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		s := string(raw)

		var reply string
		switch {
		case strings.Contains(s, "Extract the table"):
			reply = "```json\n{\"rows\":[[\"Name\",\"Score\"],[\"Alice\",\"98\"]],\"merges\":[]}\n```"
		case strings.Contains(s, "mathematical formulas"):
			reply = `[{"latex":"$$E=mc^2$$","display":true},{"latex":"\\frac{1}{2}","display":false}]`
		case strings.Contains(s, "GitHub-flavored Markdown"):
			reply = "```markdown\n# Title\n\nEnergy is $E=mc^2$.\n```"
		case strings.Contains(s, "JSON string array"):
			reply = `["你好","世界"]`
		default:
			reply = "翻译结果"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": reply}},
			},
		})
	}))
	defer srv.Close()

	client := NewClient(Config{
		Provider: ProviderOpenAI,
		BaseURL:  srv.URL,
		APIKey:   "test-key",
		Model:    "gpt-4o-mini",
	})
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	ctx := context.Background()

	tbl, err := client.RecognizeTable(ctx, img)
	if err != nil || len(tbl.Rows) != 2 || tbl.Rows[1][0] != "Alice" {
		t.Fatalf("RecognizeTable failed: err=%v tbl=%+v", err, tbl)
	}

	forms, err := client.RecognizeFormulas(ctx, img)
	if err != nil || len(forms) != 2 || forms[0].LaTeX != "E=mc^2" {
		t.Fatalf("RecognizeFormulas failed: err=%v forms=%+v", err, forms)
	}

	doc, err := client.RecognizeDocument(ctx, img)
	if err != nil || !strings.Contains(doc.Markdown, "# Title") {
		t.Fatalf("RecognizeDocument failed: err=%v doc=%+v", err, doc)
	}

	blocks, err := client.TranslateBlocks(ctx, []TranslateBlock{
		{Box: image.Rect(0, 0, 20, 10), Source: "Hello"},
		{Box: image.Rect(0, 12, 20, 22), Source: "World"},
	}, "en", "zh")
	if err != nil || len(blocks) != 2 || blocks[0].Translated != "你好" || blocks[1].Translated != "世界" {
		t.Fatalf("TranslateBlocks failed: err=%v blocks=%+v", err, blocks)
	}
}

func TestResolveTargetLanguageWithConfidenceThreshold(t *testing.T) {
	_, to := ResolveTargetLanguageWithThreshold("Settings Config Window 按钮", "zh", "en", 0.60)
	if to != "zh" {
		t.Fatalf("expected low-Han technical text to stay target 'zh', got %q", to)
	}
	from, to2 := ResolveTargetLanguageWithThreshold("这是一个全中文界面截图段落测试", "zh", "en", 0.60)
	if from != "zh" || to2 != "en" {
		t.Fatalf("expected pure Chinese to flip to 'en', got (%q -> %q)", from, to2)
	}
}

func TestNormalizeOpenAIBaseURLAndStripThinkAndFetchModels(t *testing.T) {
	cases := map[string]string{
		"https://api.openai.com/v1/chat/completions":  "https://api.openai.com/v1",
		"https://api.openai.com/v1/chat/completions/": "https://api.openai.com/v1",
		"http://127.0.0.1:11434/v1/models":            "http://127.0.0.1:11434/v1",
		"https://openrouter.ai/api/v1/":               "https://openrouter.ai/api/v1",
	}
	for in, want := range cases {
		if got := NormalizeOpenAIBaseURL(in); got != want {
			t.Fatalf("NormalizeOpenAIBaseURL(%q) = %q, want %q", in, got, want)
		}
	}

	if got := StripReasoningThink("<think>internal chain</think>\nFinal Answer"); got != "Final Answer" {
		t.Fatalf("StripReasoningThink = %q", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Fatalf("unexpected models path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen2.5-vl"},{"id":"gpt-4o-mini"}]}`))
	}))
	defer srv.Close()

	cli := NewClient(Config{Provider: ProviderOpenAI, BaseURL: srv.URL + "/v1/chat/completions", APIKey: "k", MaxConcurrency: 2})
	models, err := cli.FetchModels(context.Background())
	if err != nil || len(models) != 2 || models[0] != "gpt-4o-mini" || models[1] != "qwen2.5-vl" {
		t.Fatalf("FetchModels got (%v, %v)", models, err)
	}
}

func TestVisionDisabledGuardAndStreamingThinkStrip(t *testing.T) {
	cli := NewClient(Config{
		Provider:      ProviderOpenAI,
		BaseURL:       "http://127.0.0.1:11434/v1",
		Model:         "qwen2.5",
		DisableVision: true,
	})
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	if _, err := cli.chatCompletion(context.Background(), "describe", img); !errors.Is(err, ErrVisionDisabled) {
		t.Fatalf("expected ErrVisionDisabled, got %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			"data: {\"choices\":[{\"delta\":{\"content\":\"<think>step 1\"}}]}\n\n",
			"data: {\"choices\":[{\"delta\":{\"content\":\" step 2</think>\"}}]}\n\n",
			"data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n",
			"data: {\"choices\":[{\"delta\":{\"content\":\"World\"}}]}\n\n",
			"data: [DONE]\n\n",
		}
		for _, ch := range chunks {
			_, _ = w.Write([]byte(ch))
		}
	}))
	defer srv.Close()

	scli := NewClient(Config{
		Provider: ProviderOpenAI,
		BaseURL:  srv.URL + "/v1",
		APIKey:   "k",
		Model:    "r1",
	})
	var partials []string
	out, err := scli.chatCompletionStream(context.Background(), "hi", func(s string) {
		partials = append(partials, s)
	})
	if err != nil {
		t.Fatalf("chatCompletionStream err: %v", err)
	}
	if out != "Hello World" {
		t.Fatalf("expected stripped output 'Hello World', got %q", out)
	}
	for _, p := range partials {
		if strings.Contains(strings.ToLower(p), "<think>") || strings.Contains(p, "step 1") {
			t.Fatalf("partial leaked think block: %q", p)
		}
	}
}

// Text whose lowercase form has a different byte length (İ grows, the Kelvin sign shrinks)
// is cut at the tags, not at shifted offsets.
func TestStripReasoningThinkKeepsTextAroundResizingRunes(t *testing.T) {
	cases := map[string]string{
		"İİİ<think>plan</think>Answer":       "İİİAnswer",
		"KKK<THINK>plan</Think>Answer":       "KKKAnswer",
		"Answer İİ<think>cut off":            "Answer İİ",
		"<think>a</think>x<think>b</think>y": "xy",
	}
	for in, want := range cases {
		if got := StripReasoningThink(in); got != want {
			t.Errorf("StripReasoningThink(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultEndpointIsDeepSeek(t *testing.T) {
	def := DefaultConfig()
	if def.Provider != ProviderOpenAI || def.BaseURL != DefaultBaseURL || def.Model != DefaultModel {
		t.Fatalf("DefaultConfig() = %+v, want openai/%s/%s", def, DefaultBaseURL, DefaultModel)
	}

	cDef := NewClient(Config{})
	if cDef.cfg.Provider != ProviderOpenAI || cDef.cfg.BaseURL != DefaultBaseURL || cDef.cfg.Model != DefaultModel {
		t.Fatalf("NewClient(zero) = %+v", cDef.cfg)
	}

	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if m, ok := body["model"].(string); ok {
			gotModel = m
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": `["你好","世界"]`}},
			},
		})
	}))
	defer srv.Close()

	cli := NewClient(Config{
		Provider: ProviderOpenAI,
		BaseURL:  srv.URL,
		APIKey:   "sk-ds-test",
	})
	blocks, err := cli.TranslateBlocks(context.Background(), []TranslateBlock{
		{Box: image.Rect(0, 0, 20, 10), Source: "Hello"},
		{Box: image.Rect(0, 12, 20, 22), Source: "World"},
	}, "en", "zh")
	if err != nil || len(blocks) != 2 || blocks[0].Translated != "你好" || blocks[1].Translated != "世界" {
		t.Fatalf("TranslateBlocks failed: err=%v blocks=%+v", err, blocks)
	}
	if gotModel != DefaultModel {
		t.Fatalf("default model sent = %q, want %q", gotModel, DefaultModel)
	}
}

func TestLookupLanguageHandlesChineseTagsAndCustomCodes(t *testing.T) {
	if got := LookupLanguage("zh-Hans"); got.Code != "zh" || got.BaiduCode != "zh" {
		t.Fatalf("LookupLanguage(zh-Hans) = %+v, want zh", got)
	}
	if got := LookupLanguage("zh-Hant"); got.Code != "zh-TW" || got.BaiduCode != "cht" {
		t.Fatalf("LookupLanguage(zh-Hant) = %+v, want zh-TW", got)
	}
	if got := LookupLanguage("fa"); got.Code != "fa" || got.Name != "fa" || got.BaiduCode != "per" {
		t.Fatalf("LookupLanguage(fa) = %+v, want custom code fa with BaiduCode per", got)
	}
	if got := LookupLanguage(""); got.Code != "en" {
		t.Fatalf("LookupLanguage(empty) = %+v, want en fallback", got)
	}
}

func TestClientFreeGoogleAndIndexProviders(t *testing.T) {
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tl") != "fa" {
			t.Errorf("google tl = %q, want fa", r.URL.Query().Get("tl"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[[["سلام\nدنیا","Hello\nWorld",null,null,1]],null,"en"]`))
	}))
	defer googleSrv.Close()

	gc := NewClient(Config{Provider: ProviderGoogle, BaseURL: googleSrv.URL, HTTP: googleSrv.Client()})
	blks, err := gc.TranslateBlocks(context.Background(), []TranslateBlock{
		{Source: "Hello"},
		{Source: "World"},
	}, "auto", "fa")
	if err != nil {
		t.Fatalf("Google TranslateBlocks: %v", err)
	}
	if len(blks) != 2 || blks[0].Translated != "سلام" || blks[1].Translated != "دنیا" {
		t.Fatalf("Google blocks = %+v", blks)
	}

	indexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body.Messages) != 1 || !strings.Contains(body.Messages[0].Content, "波斯语") {
			t.Errorf("index prompt = %+v, want 波斯语", body.Messages)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"سلام"}}]}`))
	}))
	defer indexSrv.Close()

	ic := NewClient(Config{Provider: ProviderIndex, BaseURL: indexSrv.URL, HTTP: indexSrv.Client()})
	got, err := ic.TranslateText(context.Background(), "Hello", "auto", "FA")
	if err != nil || got != "سلام" {
		t.Fatalf("Index TranslateText = (%q, %v), want (سلام, nil)", got, err)
	}
}
