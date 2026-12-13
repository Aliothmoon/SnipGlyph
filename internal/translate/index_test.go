package translate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIndexTranslateStreamsAndBuildsRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var body struct {
			Model    string
			Stream   bool
			Messages []struct{ Role, Content string }
			Kwargs   map[string]bool `json:"chat_template_kwargs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		want := "请将以下文本翻译为简体中文，直接输出翻译结果，不要进行任何解释。\n\nHello, world."
		if body.Model != IndexDefaultModel || !body.Stream || len(body.Messages) != 1 ||
			body.Messages[0].Content != want || body.Kwargs["enable_thinking"] {
			t.Errorf("body = %+v", body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, d := range []string{"", "你好", "，", "世界。"} {
			w.Write([]byte(`data: {"choices":[{"delta":{"content":"` + d + `"}}]}` + "\n\n"))
		}
		w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	e := &IndexTranslate{BaseURL: srv.URL + "/v1/"}
	var partials []string
	res, err := e.Translate(context.Background(), Request{Text: " Hello, world.\n", From: Auto, To: ChineseSimplified},
		func(s string) { partials = append(partials, s) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "你好，世界。" {
		t.Fatalf("text = %q", res.Text)
	}
	if got := strings.Join(partials, "|"); got != "你好|你好，|你好，世界。" {
		t.Errorf("partials = %s", got)
	}
}

func TestIndexTranslateJSONFallbackAndThink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"<think>\nhmm\n</think>\n\n軟體"}}]}`))
	}))
	defer srv.Close()

	var streamed string
	e := &IndexTranslate{BaseURL: srv.URL + "/chat/completions", Model: "Index-Translate-2B"}
	res, err := e.Translate(context.Background(), Request{Text: "software", To: ChineseTraditional}, func(s string) { streamed = s })
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "軟體" || streamed != "軟體" {
		t.Fatalf("text = %q, streamed = %q", res.Text, streamed)
	}
}

func TestIndexTranslateErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		ctype  string
		body   string
		want   string
	}{
		{400, "application/json", `{"error":{"message":"请求参数或格式有误","type":"invalid_request"}}`, "HTTP 400: 请求参数或格式有误"},
		{502, "text/plain", `bad gateway`, "HTTP 502"},
		{200, "text/event-stream", `data: {"error":{"message":"overloaded"}}` + "\n\n", "overloaded"},
		{200, "text/event-stream", "data: [DONE]\n\n", "空译文"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.ctype)
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		_, err := (&IndexTranslate{BaseURL: srv.URL}).Translate(context.Background(), Request{Text: "x", To: English}, nil)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d %s: err = %v, want %q", tc.status, tc.body, err, tc.want)
		}
	}
}

func TestIndexPromptNamesSourceAndCustomTargets(t *testing.T) {
	p, err := indexPrompt("こんにちは", Japanese, English)
	if err != nil || !strings.HasPrefix(p, "请将以下日语文本翻译为英语，") {
		t.Fatalf("prompt = %q, err = %v", p, err)
	}
	pFA, err := indexPrompt("hello", Auto, Lang("FA"))
	if err != nil || !strings.HasPrefix(pFA, "请将以下文本翻译为波斯语，") {
		t.Fatalf("uppercase fa prompt = %q, err = %v", pFA, err)
	}
	pCustom, err := indexPrompt("hello", Auto, Lang("sw"))
	if err != nil || !strings.HasPrefix(pCustom, "请将以下文本翻译为sw，") {
		t.Fatalf("fallback custom prompt = %q, err = %v", pCustom, err)
	}
	if _, err := indexPrompt("x", Auto, ""); err == nil {
		t.Fatal("empty target accepted")
	}
	if _, err := indexPrompt("x", Auto, Auto); err == nil {
		t.Fatal("auto target accepted")
	}
}
