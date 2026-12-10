package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const anthropicReply = `{"content":[{"type":"text","text":"{\"verdict\":\"pass\"}"}],` +
	`"usage":{"input_tokens":1000,"output_tokens":500}}`

func TestAnthropicCompleteRequestAndCost(t *testing.T) {
	var gotPath, gotKey, gotVer, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-api-key")
		gotVer = r.Header.Get("anthropic-version")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Write([]byte(anthropicReply))
	}))
	defer srv.Close()

	c := NewAnthropic(srv.URL, "claude-haiku", "sk-ant-test")
	c.InPricePer1K, c.OutPricePer1K = 0.001, 0.004
	resp, err := c.Complete(context.Background(), "sys prompt", "user prompt", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Model() != "claude-haiku" {
		t.Errorf("Model() = %q", c.Model())
	}
	if gotPath != "/v1/messages" {
		t.Errorf("path = %q, want /v1/messages", gotPath)
	}
	if gotKey != "sk-ant-test" {
		t.Errorf("x-api-key = %q", gotKey)
	}
	if gotVer != DefaultAnthropicVersion {
		t.Errorf("anthropic-version = %q", gotVer)
	}
	var req anRequest
	if err := json.Unmarshal([]byte(gotBody), &req); err != nil {
		t.Fatal(err)
	}
	if req.Model != "claude-haiku" || req.System != "sys prompt" || req.MaxTokens != 512 ||
		len(req.Messages) != 1 || req.Messages[0].Role != "user" || req.Messages[0].Content != "user prompt" {
		t.Errorf("request body = %+v", req)
	}
	if resp.Text != `{"verdict":"pass"}` {
		t.Errorf("text = %q", resp.Text)
	}
	if resp.InputTokens != 1000 || resp.OutputTokens != 500 {
		t.Errorf("usage = %d/%d", resp.InputTokens, resp.OutputTokens)
	}
	// 1000/1000*0.001 + 500/1000*0.004 = 0.001 + 0.002 = 0.003
	if resp.CostUSD != 0.003 {
		t.Errorf("cost = %v, want 0.003", resp.CostUSD)
	}
}

func TestAnthropicEndpointV1SuffixAndTrailingSlash(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Write([]byte(anthropicReply))
	}))
	defer srv.Close()

	for _, base := range []string{srv.URL + "/", srv.URL + "/v1", srv.URL + "/v1/"} {
		if _, err := NewAnthropic(base, "m", "k").Complete(context.Background(), "", "u", nil); err != nil {
			t.Fatalf("base %q: %v", base, err)
		}
		if gotPath != "/v1/messages" {
			t.Errorf("base %q gave path %q", base, gotPath)
		}
	}
}

func TestAnthropicNoKeySendsNoAPIKeyHeader(t *testing.T) {
	seen := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, seen = r.Header["X-Api-Key"]
		w.Write([]byte(anthropicReply))
	}))
	defer srv.Close()
	if _, err := NewAnthropic(srv.URL, "m", "").Complete(context.Background(), "s", "u", nil); err != nil {
		t.Fatal(err)
	}
	if seen {
		t.Error("x-api-key header sent with an empty key")
	}
}

func TestAnthropicNon2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "invalid api key", http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := NewAnthropic(srv.URL, "m", "bad").Complete(context.Background(), "s", "u", nil)
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid api key") {
		t.Errorf("err = %v, want 401 + body", err)
	}
}

func TestAnthropicNoTextContentIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"content":[{"type":"tool_use"}]}`))
	}))
	defer srv.Close()
	_, err := NewAnthropic(srv.URL, "m", "k").Complete(context.Background(), "s", "u", nil)
	if err == nil || !strings.Contains(err.Error(), "no text content") {
		t.Errorf("err = %v, want no-text-content error", err)
	}
}

func TestAnthropicWrappedByRedactingClient(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Write([]byte(anthropicReply))
	}))
	defer srv.Close()

	a := NewAnthropic(srv.URL, "claude-haiku", "k")
	a.InPricePer1K, a.OutPricePer1K = 0.001, 0.002
	rc := NewRedacting(a)
	resp, err := rc.Complete(context.Background(), "contact support@example.com", "my email is sam.rivera@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotBody, "sam.rivera@example.com") || strings.Contains(gotBody, "support@example.com") {
		t.Errorf("PII leaked to Anthropic API: %s", gotBody)
	}
	if !strings.Contains(gotBody, "[EMAIL]") {
		t.Errorf("expected [EMAIL] redaction marker in %s", gotBody)
	}
	if rc.SpentUSD != resp.CostUSD || rc.SpentUSD <= 0 {
		t.Errorf("SpentUSD = %v, resp.CostUSD = %v", rc.SpentUSD, resp.CostUSD)
	}
}
