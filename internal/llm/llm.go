// Package llm is the LLM client interface used by case generation and the grader.
//
// Real clients (Anthropic Messages API, OpenAI-compatible chat completions) arrive in
// week 2 and 3. Everything is tested through Fake. Every client used by the product is
// wrapped in RedactingClient, so PII redaction before a model call is enforced in code,
// not by convention. API keys are read from the environment by real clients and never
// logged or stored.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/evalmint/evalmint/internal/redact"
)

// Response is one model reply.
type Response struct {
	Text         string
	InputTokens  int
	OutputTokens int
	CostUSD      float64
}

// JSON parses the reply text.
func (r Response) JSON() (any, error) {
	var v any
	err := json.Unmarshal([]byte(r.Text), &v)
	return v, err
}

// Schema is a JSON schema sent with a completion request.
type Schema = map[string]any

// Client is anything that completes a prompt. schema may be nil.
type Client interface {
	Model() string
	Complete(ctx context.Context, system, prompt string, schema Schema) (Response, error)
}

// BudgetExceeded is returned when the spend cap is reached.
type BudgetExceeded struct{ Msg string }

func (e *BudgetExceeded) Error() string { return e.Msg }

// Call is one recorded Fake call.
type Call struct {
	System string
	Prompt string
	Schema Schema
}

// Fake replies with scripted answers in order (strings as is, anything else
// JSON-encoded) and records every call.
type Fake struct {
	Replies     []any
	ModelName   string
	CostPerCall float64
	Calls       []Call
}

// NewFake returns a Fake with model name "fake".
func NewFake(replies ...any) *Fake { return &Fake{Replies: replies, ModelName: "fake"} }

// Model returns the model name.
func (f *Fake) Model() string {
	if f.ModelName == "" {
		return "fake"
	}
	return f.ModelName
}

// Complete returns the next scripted reply.
func (f *Fake) Complete(ctx context.Context, system, prompt string, schema Schema) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	f.Calls = append(f.Calls, Call{system, prompt, schema})
	if len(f.Replies) == 0 {
		return Response{}, errors.New("FakeLLM has no scripted reply left")
	}
	r := f.Replies[0]
	f.Replies = f.Replies[1:]
	text, ok := r.(string)
	if !ok {
		b, err := json.Marshal(r)
		if err != nil {
			return Response{}, err
		}
		text = string(b)
	}
	return Response{Text: text, InputTokens: utf8.RuneCountInString(prompt) / 4,
		OutputTokens: utf8.RuneCountInString(text) / 4, CostUSD: f.CostPerCall}, nil
}

// RedactingClient wraps any client: it redacts system and prompt text, and stops at a
// spend cap.
type RedactingClient struct {
	Inner    Client
	Redactor redact.Redactor
	MaxUSD   float64
	SpentUSD float64
}

// NewRedacting wraps inner with the default redactor and a 1.00 USD cap.
func NewRedacting(inner Client) *RedactingClient {
	return &RedactingClient{Inner: inner, Redactor: redact.Default, MaxUSD: 1.0}
}

// Model returns the inner model name.
func (c *RedactingClient) Model() string { return c.Inner.Model() }

// Complete redacts and forwards one call.
func (c *RedactingClient) Complete(ctx context.Context, system, prompt string, schema Schema) (Response, error) {
	if c.SpentUSD >= c.MaxUSD {
		return Response{}, &BudgetExceeded{fmt.Sprintf("spend cap $%.2f reached ($%.4f spent)", c.MaxUSD, c.SpentUSD)}
	}
	r := c.Redactor
	if r == nil {
		r = redact.Default
	}
	resp, err := c.Inner.Complete(ctx, r(system), r(prompt), schema)
	if err != nil {
		return resp, err
	}
	c.SpentUSD += resp.CostUSD
	return resp, nil
}
