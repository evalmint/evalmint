package targets

import (
	"context"
	"time"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/schema"
)

// Model runs a case directly against an llm.Client (typically wrapped in llm.RedactingClient).
type Model struct {
	Client llm.Client
	System string
}

// NewModel returns a Target backed by client.
func NewModel(client llm.Client, system string) *Model {
	return &Model{Client: client, System: system}
}

// Name returns "model:<model-name>".
func (m *Model) Name() string { return "model:" + m.Client.Model() }

// Run sends the case input to the model and records its output, wall latency, and cost.
func (m *Model) Run(ctx context.Context, c *schema.Case) Result {
	start := time.Now()
	resp, err := m.Client.Complete(ctx, m.System, c.Input, nil)
	wallMs := float64(time.Since(start).Microseconds()) / 1000
	if err != nil {
		return failed(err.Error())
	}
	cost := resp.CostUSD
	return Result{
		Obs: checks.Observation{
			Output:    resp.Text,
			ToolCalls: []schema.ToolCall{},
			LatencyMs: &wallMs,
			CostUSD:   &cost,
		},
	}
}
