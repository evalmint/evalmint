// Anthropic Messages API client over net/http: no SDK, zero external dependencies.
// Talks to api.anthropic.com or any compatible proxy. Every client used by the product
// is wrapped in RedactingClient so PII is redacted before leaving the process.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultAnthropicBaseURL is the hosted Anthropic API base URL.
const DefaultAnthropicBaseURL = "https://api.anthropic.com"

// DefaultAnthropicVersion is the Messages API version header.
const DefaultAnthropicVersion = "2023-06-01"

// Anthropic is an Anthropic Messages API client. BaseURL defaults to
// DefaultAnthropicBaseURL if empty; "/v1/messages" is appended (or "/messages" when
// BaseURL already ends in "/v1"). APIKey is sent via x-api-key when non-empty.
type Anthropic struct {
	BaseURL       string
	ModelName     string
	APIKey        string
	Version       string
	InPricePer1K  float64
	OutPricePer1K float64
	MaxTokens     int // required by Messages API; defaults to 512 when <= 0
	HTTP          *http.Client
}

// NewAnthropic builds a client with a default 60s HTTP timeout and a 512-token output cap.
func NewAnthropic(baseURL, model, apiKey string) *Anthropic {
	if baseURL == "" {
		baseURL = DefaultAnthropicBaseURL
	}
	return &Anthropic{
		BaseURL:   baseURL,
		ModelName: model,
		APIKey:    apiKey,
		Version:   DefaultAnthropicVersion,
		MaxTokens: 512,
		HTTP:      &http.Client{Timeout: 60 * time.Second},
	}
}

// Model returns the model name.
func (c *Anthropic) Model() string { return c.ModelName }

type anMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type anRequest struct {
	Model     string      `json:"model"`
	MaxTokens int         `json:"max_tokens"`
	System    string      `json:"system,omitempty"`
	Messages  []anMessage `json:"messages"`
}

type anResponse struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// endpoint joins BaseURL and the Messages API path, accepting either ".../v1" or a bare host.
func (c *Anthropic) endpoint() string {
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = DefaultAnthropicBaseURL
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

func (c *Anthropic) maxTokens() int {
	if c.MaxTokens <= 0 {
		return 512
	}
	return c.MaxTokens
}

func (c *Anthropic) apiVersion() string {
	if c.Version == "" {
		return DefaultAnthropicVersion
	}
	return c.Version
}

func (c *Anthropic) httpClient() *http.Client {
	if c.HTTP == nil {
		return &http.Client{Timeout: 60 * time.Second}
	}
	return c.HTTP
}

func (c *Anthropic) buildRequest(system, prompt string) (*http.Request, error) {
	body, err := json.Marshal(anRequest{
		Model:     c.ModelName,
		MaxTokens: c.maxTokens(),
		System:    system,
		Messages:  []anMessage{{Role: "user", Content: prompt}},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, c.endpoint(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", c.apiVersion())
	if c.APIKey != "" {
		req.Header.Set("x-api-key", c.APIKey)
	}
	return req, nil
}

func extractAnthropicText(r *anResponse) (string, bool) {
	var parts []string
	for _, block := range r.Content {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, ""), true
}

// Complete sends one Messages API request. schema is ignored (see the OpenAI client note).
// A non-2xx reply or a response with no text content block is an error.
func (c *Anthropic) Complete(ctx context.Context, system, prompt string, schema Schema) (Response, error) {
	req, err := c.buildRequest(system, prompt)
	if err != nil {
		return Response{}, err
	}
	resp, err := c.httpClient().Do(req.WithContext(ctx))
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Response{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, fmt.Errorf("%s: %s: %s", c.ModelName, resp.Status, truncate(raw, 500))
	}
	var r anResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return Response{}, fmt.Errorf("%s: bad response: %w", c.ModelName, err)
	}
	text, ok := extractAnthropicText(&r)
	if !ok {
		return Response{}, fmt.Errorf("%s: response had no text content", c.ModelName)
	}
	in, out := r.Usage.InputTokens, r.Usage.OutputTokens
	return Response{
		Text:         text,
		InputTokens:  in,
		OutputTokens: out,
		CostUSD:      float64(in)/1000*c.InPricePer1K + float64(out)/1000*c.OutPricePer1K,
	}, nil
}
