package translate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"SnipGlyph/internal/i18n"
)

func TestGoogleTranslateGetCustomLangAndMultiline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/translate_a/single" {
			t.Errorf("path = %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("client") != "dict-chrome-ex" || q.Get("sl") != "auto" || q.Get("tl") != "fa" || q.Get("q") != "Hello\nWorld" {
			t.Errorf("query = %v", q)
		}
		w.Write([]byte(`[[["سلام\n","Hello\n",null,null,1],["دنیا","World",null,null,1]],null,"en"]`))
	}))
	defer srv.Close()

	g := &Google{BaseURL: srv.URL, HTTP: srv.Client()}
	var streamed string
	res, err := g.Translate(context.Background(), Request{
		Text: "Hello\nWorld",
		From: Auto,
		To:   Lang("fa"),
	}, func(s string) { streamed = s })
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "سلام\nدنیا" || res.From != English {
		t.Fatalf("got %+v", res)
	}
	if streamed != res.Text {
		t.Fatalf("partial = %q, want %q", streamed, res.Text)
	}
}

func TestGoogleTranslateFallbackOn429AndTFormats(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			if r.URL.Query().Get("client") != "dict-chrome-ex" {
				t.Errorf("first client = %q, want dict-chrome-ex", r.URL.Query().Get("client"))
			}
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte("<html><title>Sorry...</title></html>"))
			return
		}
		if r.URL.Query().Get("client") != "gtx" {
			t.Errorf("fallback client = %q, want gtx", r.URL.Query().Get("client"))
		}
		w.Write([]byte(`[["سلام दुनिया","en"]]`))
	}))
	defer srv.Close()

	g := &Google{BaseURL: srv.URL + "/translate_a/t", HTTP: srv.Client()}
	res, err := g.Translate(context.Background(), Request{Text: "hello", From: Auto, To: Lang("fa")}, nil)
	if err != nil {
		t.Fatalf("expected fallback to succeed, got err: %v", err)
	}
	if res.Text != "سلام दुनिया" || res.From != English {
		t.Fatalf("got %+v", res)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}

	// Also verify fixed-source /translate_a/t array format `["译文"]`.
	txt, det, err := parseGoogleResponse([]byte(`["你好世界。\n你好吗？"]`))
	if err != nil || txt != "你好世界。\n你好吗？" || det != "" {
		t.Fatalf("parseGoogleResponse fixed-source = (%q, %q, %v)", txt, det, err)
	}
}

func TestGoogleTranslateLongTextUsesPostAndMapsChinese(t *testing.T) {
	longText := strings.Repeat("a ", 900)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Query().Get("tl") != "zh-CN" {
			t.Errorf("tl = %q, want zh-CN", r.URL.Query().Get("tl"))
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if r.PostForm.Get("q") != strings.TrimSpace(longText) {
			t.Errorf("post q length = %d", len(r.PostForm.Get("q")))
		}
		w.Write([]byte(`[[["译文","src"]],null,"zh-CN"]`))
	}))
	defer srv.Close()

	g := &Google{BaseURL: srv.URL + "/translate_a/single", HTTP: srv.Client()}
	res, err := g.Translate(context.Background(), Request{
		Text: longText,
		From: Auto,
		To:   ChineseSimplified,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "译文" || res.From != ChineseSimplified {
		t.Fatalf("got %+v", res)
	}
}

func TestGoogleTranslateErrorsAndEnglishName(t *testing.T) {
	orig := i18n.Active()
	t.Cleanup(func() { i18n.Set(orig) })
	i18n.Set(i18n.En)

	g := &Google{}
	if got := g.Name(); got != "Google Translate" {
		t.Fatalf("Name() = %q, want Google Translate", got)
	}
	if _, err := g.Translate(context.Background(), Request{Text: "hi", To: Auto}, nil); err == nil {
		t.Fatal("expected error for Auto target")
	}

	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{429, "too many requests", "HTTP 429"},
		{200, "not-json", "parse"},
		{200, `[[],null,"en"]`, "empty"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		_, err := (&Google{BaseURL: srv.URL, HTTP: srv.Client()}).Translate(context.Background(), Request{Text: "hi", To: Lang("fa")}, nil)
		srv.Close()
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) {
			t.Errorf("%d %q: err = %v, want %q", tc.status, tc.body, err, tc.want)
		}
	}
}

func TestGoogleCodeNormalizesCaseAndAliases(t *testing.T) {
	cases := map[Lang]string{
		"":              "auto",
		Lang("AUTO"):    "auto",
		Lang("zh-hans"): "zh-CN",
		Lang("ZH-CN"):   "zh-CN",
		Lang("zh-hant"): "zh-TW",
		Lang("zh-hk"):   "zh-TW",
		Lang(" fa "):    "fa",
	}
	for in, want := range cases {
		if got := googleCode(in); got != want {
			t.Errorf("googleCode(%q) = %q, want %q", in, got, want)
		}
	}
}
