package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

// reply is a minimal OpenAI-compatible chat completion.
const reply = `{"choices":[{"message":{"role":"assistant","content":"{\"verdict\":\"pass\"}"}}],` +
	`"usage":{"prompt_tokens":1000,"completion_tokens":500}}`

func TestOpenAICompleteRequestAndCost(t *testing.T) {
	var gotPath, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Write([]byte(reply))
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL+"/v1", "m", "k")
	c.InPricePer1K, c.OutPricePer1K = 0.001, 0.002
	resp, err := c.Complete(context.Background(), "sys", "user prompt", nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer k" {
		t.Errorf("auth = %q", gotAuth)
	}
	var req oaRequest
	if err := json.Unmarshal([]byte(gotBody), &req); err != nil {
		t.Fatal(err)
	}
	if req.Model != "m" || len(req.Messages) != 2 ||
		req.Messages[0].Role != "system" || req.Messages[0].Content != "sys" ||
		req.Messages[1].Role != "user" || req.Messages[1].Content != "user prompt" {
		t.Errorf("request body = %+v", req)
	}
	if req.MaxTokens != 512 {
		t.Errorf("max_tokens = %d, want 512 (bounds per-call spend)", req.MaxTokens)
	}
	if resp.Text != `{"verdict":"pass"}` {
		t.Errorf("text = %q", resp.Text)
	}
	// 1000/1000*0.001 + 500/1000*0.002 = 0.001 + 0.001 = 0.002
	if resp.CostUSD != 0.002 {
		t.Errorf("cost = %v, want 0.002", resp.CostUSD)
	}
}

func TestOpenAIEndpointTrailingSlash(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Write([]byte(reply))
	}))
	defer srv.Close()
	if _, err := NewOpenAI(srv.URL+"/v1/", "m", "k").Complete(context.Background(), "s", "u", nil); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("trailing slash gave path %q", gotPath)
	}
}

func TestOpenAINoKeySendsNoAuth(t *testing.T) {
	seen := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, seen = r.Header["Authorization"]
		w.Write([]byte(reply))
	}))
	defer srv.Close()
	if _, err := NewOpenAI(srv.URL+"/v1", "m", "").Complete(context.Background(), "s", "u", nil); err != nil {
		t.Fatal(err)
	}
	if seen {
		t.Error("Authorization header sent with an empty key")
	}
}

func TestOpenAINon2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model not found", http.StatusNotFound)
	}))
	defer srv.Close()
	_, err := NewOpenAI(srv.URL+"/v1", "m", "k").Complete(context.Background(), "s", "u", nil)
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "model not found") {
		t.Errorf("err = %v, want 404 + body", err)
	}
}

func TestOpenAIEmptyChoicesIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[]}`))
	}))
	defer srv.Close()
	_, err := NewOpenAI(srv.URL+"/v1", "m", "k").Complete(context.Background(), "s", "u", nil)
	if err == nil || !strings.Contains(err.Error(), "no choices") {
		t.Errorf("err = %v, want no-choices error", err)
	}
}

func TestOpenAINilHTTPClientFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(reply))
	}))
	defer srv.Close()
	c := &OpenAI{BaseURL: srv.URL + "/v1", ModelName: "m"}
	resp, err := c.Complete(context.Background(), "s", "u", nil)
	if err != nil || resp.Text != `{"verdict":"pass"}` {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
}

func TestOpenAIMalformedJSONIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{not valid json`))
	}))
	defer srv.Close()
	_, err := NewOpenAI(srv.URL+"/v1", "m", "k").Complete(context.Background(), "s", "u", nil)
	var syn *json.SyntaxError
	if !errors.As(err, &syn) || !strings.Contains(err.Error(), "bad response") {
		t.Fatalf("err = %v, want wrapped *json.SyntaxError", err)
	}
}

func TestOpenAIErrorTruncationRuneSafe(t *testing.T) {
	longBody := strings.Repeat("é", 600)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, longBody, http.StatusInternalServerError)
	}))
	defer srv.Close()
	_, err := NewOpenAI(srv.URL+"/v1", "m", "k").Complete(context.Background(), "s", "u", nil)
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !utf8.ValidString(msg) {
		t.Errorf("truncated error message is invalid UTF-8: %q", msg)
	}
	if !strings.HasSuffix(msg, "...") {
		t.Errorf("expected truncated suffix '...', got %q", msg[max(0, len(msg)-20):])
	}
	if got := truncate([]byte("αβγδε"), 3); got != "αβγ..." {
		t.Errorf("truncate = %q, want %q", got, "αβγ...")
	}
}

func TestOpenAIRespectsCanceledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(reply))
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := NewOpenAI(srv.URL+"/v1", "m", "k").Complete(ctx, "s", "u", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
