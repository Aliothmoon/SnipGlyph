package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsLocalEndpoint(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"http://localhost:11434/v1", true},
		{"http://127.0.0.1:1234/v1", true},
		{"http://[::1]:8080/v1", true},
		{"http://192.168.1.42:1234/v1", true},
		{"http://10.0.0.5:8000/v1", true},
		{"http://172.16.4.9:11434/v1", true},
		{"http://macmini.local:11434/v1", true},
		{"http://llm.localhost:8000/v1", true},
		{"https://api.openai.com/v1", false},
		{"https://api.deepseek.com/v1", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsLocalEndpoint(tc.url); got != tc.want {
			t.Errorf("IsLocalEndpoint(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestTranslateTextStreamSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"choices":[{"delta":{"content":"你好"}}]}`,
			`data: {"choices":[{"delta":{"content":"，"}}]}`,
			`data: {"choices":[{"delta":{"content":"世界"}}]}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			fmt.Fprintf(w, "%s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	c := NewClient(Config{
		Provider: ProviderOpenAI,
		BaseURL:  srv.URL,
		Model:    "local-test",
		HTTP:     srv.Client(),
	})

	var partials []string
	out, err := c.TranslateTextStream(context.Background(), "hello world", "auto", "zh-CN", func(s string) {
		partials = append(partials, s)
	})
	if err != nil {
		t.Fatalf("TranslateTextStream failed: %v", err)
	}
	if out != "你好，世界" {
		t.Fatalf("out = %q, want %q", out, "你好，世界")
	}
	if len(partials) != 3 || partials[0] != "你好" || partials[1] != "你好，" || partials[2] != "你好，世界" {
		t.Fatalf("unexpected partials: %#v", partials)
	}
}

func TestTranslateTextStreamJSONFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Hello World"}}]}`))
	}))
	defer srv.Close()

	c := NewClient(Config{
		Provider: ProviderOpenAI,
		BaseURL:  srv.URL,
		Model:    "local-test",
		HTTP:     srv.Client(),
	})

	var gotPartial string
	out, err := c.TranslateTextStream(context.Background(), "你好世界", "auto", "en", func(s string) {
		gotPartial = s
	})
	if err != nil {
		t.Fatalf("TranslateTextStream JSON fallback failed: %v", err)
	}
	if out != "Hello World" || gotPartial != "Hello World" {
		t.Fatalf("out=%q partial=%q, want Hello World", out, gotPartial)
	}
}
