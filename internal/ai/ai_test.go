package ai

import (
	"context"
	"encoding/json"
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
