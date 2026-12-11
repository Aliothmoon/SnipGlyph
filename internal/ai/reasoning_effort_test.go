package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// chatRecorder is a /chat/completions stub that records the reasoning_effort of every
// request and, when reject is set, answers requests carrying it with a 400.
type chatRecorder struct {
	mu      sync.Mutex
	efforts []string // "" when the request had no reasoning_effort
	reject  bool
}

func (rec *chatRecorder) serve(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	effort, _ := body["reasoning_effort"].(string)
	rec.mu.Lock()
	rec.efforts = append(rec.efforts, effort)
	rec.mu.Unlock()
	if rec.reject && effort != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'reasoning_effort' is not supported with this model."}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<think>plan</think>ok"}}]}`))
}

func (rec *chatRecorder) got() []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]string(nil), rec.efforts...)
}

func TestChatCompletionSendsReasoningEffort(t *testing.T) {
	rec := &chatRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(rec.serve))
	defer srv.Close()

	for _, effort := range []string{"", "high", "none"} {
		cli := NewClient(Config{Provider: ProviderOpenAI, BaseURL: srv.URL + "/v1", APIKey: "k", Model: "m", ReasoningEffort: effort})
		out, err := cli.chatCompletion(context.Background(), "hi", nil)
		if err != nil || out != "ok" {
			t.Fatalf("effort %q: got (%q, %v)", effort, out, err)
		}
		if _, err := cli.chatCompletionStream(context.Background(), "hi", nil); err != nil {
			t.Fatalf("effort %q stream: %v", effort, err)
		}
	}
	want := []string{"low", "low", "high", "high", "none", "none"}
	if got := rec.got(); len(got) != len(want) {
		t.Fatalf("efforts sent %v, want %v", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("efforts sent %v, want %v", got, want)
			}
		}
	}
}

// A model that refuses reasoning_effort still answers: the request is retried without
// it once, and later requests to the same model leave it out from the start.
func TestChatCompletionDropsRejectedReasoningEffort(t *testing.T) {
	rec := &chatRecorder{reject: true}
	srv := httptest.NewServer(http.HandlerFunc(rec.serve))
	defer srv.Close()

	cfg := Config{Provider: ProviderOpenAI, BaseURL: srv.URL + "/v1", APIKey: "k", Model: "gpt-4o"}
	out, err := NewClient(cfg).chatCompletion(context.Background(), "hi", nil)
	if err != nil || out != "ok" {
		t.Fatalf("first request: got (%q, %v)", out, err)
	}
	if _, err := NewClient(cfg).chatCompletionStream(context.Background(), "hi", nil); err != nil {
		t.Fatalf("second request: %v", err)
	}
	got := rec.got()
	if len(got) != 3 || got[0] != "low" || got[1] != "" || got[2] != "" {
		t.Fatalf("efforts sent %v, want [low  ]", got)
	}

	// Other errors are reported as they are, without a retry.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid model"}}`))
	}))
	defer other.Close()
	if _, err := NewClient(Config{Provider: ProviderOpenAI, BaseURL: other.URL, APIKey: "k", Model: "x"}).chatCompletion(context.Background(), "hi", nil); err == nil {
		t.Fatal("a 400 unrelated to reasoning was swallowed")
	}
}

func TestNormalizeReasoningEffort(t *testing.T) {
	cases := map[string]string{"": "low", "LOW": "low", "medium": "medium", "max": "high", "off": "none", "bogus": "low"}
	for in, want := range cases {
		if got := NormalizeReasoningEffort(in); got != want {
			t.Errorf("NormalizeReasoningEffort(%q) = %q, want %q", in, got, want)
		}
	}
}
