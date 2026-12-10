package targets

import (
	"context"
	"strings"
	"testing"

	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/schema"
)

func TestModelTargetSuccessAndRedaction(t *testing.T) {
	fake := &llm.Fake{Replies: []any{"Hello there!"}, ModelName: "qwen2.5", CostPerCall: 0.0025}
	rc := llm.NewRedacting(fake)
	m := NewModel(rc, "You are a helpful assistant.")
	if m.Name() != "model:qwen2.5" {
		t.Errorf("Name() = %q", m.Name())
	}
	res := m.Run(context.Background(), &schema.Case{ID: "c1", Input: "Email me at sam.rivera@example.com"})
	if res.Error != "" {
		t.Fatalf("unexpected error: %s", res.Error)
	}
	if res.Obs.Output != "Hello there!" {
		t.Errorf("output = %q", res.Obs.Output)
	}
	if res.Obs.LatencyMs == nil || *res.Obs.LatencyMs < 0 {
		t.Errorf("latency = %v", res.Obs.LatencyMs)
	}
	if res.Obs.CostUSD == nil || *res.Obs.CostUSD != 0.0025 {
		t.Errorf("cost = %v", res.Obs.CostUSD)
	}
	if len(fake.Calls) != 1 || strings.Contains(fake.Calls[0].Prompt, "sam.rivera@example.com") {
		t.Errorf("PII was not redacted: %+v", fake.Calls)
	}
}

func TestModelTargetError(t *testing.T) {
	fake := llm.NewFake() // no replies -> error
	m := NewModel(fake, "")
	res := m.Run(context.Background(), &schema.Case{ID: "c1", Input: "hi"})
	if res.Error == "" {
		t.Fatal("expected error from empty fake")
	}
}
