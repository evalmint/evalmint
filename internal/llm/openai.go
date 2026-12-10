// OpenAI-compatible chat/completions client over net/http: no SDK, so it talks to
// vLLM, Ollama, LM Studio, OpenRouter and hosted OpenAI alike. A local, self-hosted
// endpoint needs no key, so a run can stay entirely on your own machine. Structured
// output (response_format) is deliberately not sent: support varies across these
// servers, and the grader prompt already demands bare JSON, which the grader parses
// and treats as "error" when it does not.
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

var defaultHTTPClient = &http.Client{Timeout: 60 * time.Second}

// OpenAI is an OpenAI-compatible chat/completions client. BaseURL is the API base ending
// in /v1 (e.g. https://api.openai.com/v1 or http://localhost:11434/v1); "/chat/completions"
// is appended. APIKey may be empty for a local endpoint. InPricePer1K and OutPricePer1K
// price usage tokens; zero means the reported cost is zero (advisory).
type OpenAI struct {
	BaseURL       string
	ModelName     string
	APIKey        string
	InPricePer1K  float64
	OutPricePer1K float64
	MaxTokens     int // output-token cap per call; bounds the worst-case spend of one call
	HTTP          *http.Client
}

// NewOpenAI builds a client with a default 60s HTTP timeout and a 512-token output cap.
// The grader reply is a verdict and one sentence, so a small cap bounds per-call spend
// without truncating a real answer.
func NewOpenAI(baseURL, model, apiKey string) *OpenAI {
	return &OpenAI{BaseURL: baseURL, ModelName: model, APIKey: apiKey, MaxTokens: 512,
		HTTP: &http.Client{Timeout: 60 * time.Second}}
}

// Model returns the model name.
func (c *OpenAI) Model() string { return c.ModelName }

type oaMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type oaRequest struct {
	Model     string      `json:"model"`
	Messages  []oaMessage `json:"messages"`
	MaxTokens int         `json:"max_tokens,omitempty"`
}

type oaResponse struct {
	Choices []struct {
		Message oaMessage `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// endpoint joins the base URL and the chat/completions path, tolerating a trailing slash.
func (c *OpenAI) endpoint() string {
	return strings.TrimRight(c.BaseURL, "/") + "/chat/completions"
}

func (c *OpenAI) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTPClient
}

// Complete sends one chat completion. schema is ignored (see the package note). A non-2xx
// reply or an empty choices list is an error.
func (c *OpenAI) Complete(ctx context.Context, system, prompt string, schema Schema) (Response, error) {
	body, err := json.Marshal(oaRequest{
		Model:     c.ModelName,
		Messages:  []oaMessage{{"system", system}, {"user", prompt}},
		MaxTokens: c.MaxTokens,
	})
	if err != nil {
		return Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(), bytes.NewReader(body))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.httpClient().Do(req)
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
	var r oaResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return Response{}, fmt.Errorf("%s: bad response: %w", c.ModelName, err)
	}
	if len(r.Choices) == 0 {
		return Response{}, fmt.Errorf("%s: response had no choices", c.ModelName)
	}
	in, out := r.Usage.PromptTokens, r.Usage.CompletionTokens
	return Response{
		Text:         r.Choices[0].Message.Content,
		InputTokens:  in,
		OutputTokens: out,
		CostUSD:      float64(in)/1000*c.InPricePer1K + float64(out)/1000*c.OutPricePer1K,
	}, nil
}

func truncate(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}
