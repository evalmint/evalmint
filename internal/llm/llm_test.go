package llm

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// These tests port the privacy and spend part of tests/test_llm_parts.py.

func TestRedactingClientNeverForwardsPII(t *testing.T) {
	fake := NewFake("ok")
	if _, err := NewRedacting(fake).Complete(context.Background(), "sys jane@example.com", "call +34 612 345 678 or mail jane@example.com", nil); err != nil {
		t.Fatal(err)
	}
	sent := fake.Calls[0].System + fake.Calls[0].Prompt
	if strings.Contains(sent, "jane@example.com") || strings.Contains(sent, "612 345 678") {
		t.Errorf("PII forwarded: %q", sent)
	}
}

func TestRedactingClientNilRedactorUsesDefault(t *testing.T) {
	fake := NewFake("ok")
	c := &RedactingClient{Inner: fake, Redactor: nil, MaxUSD: 1.0}
	if _, err := c.Complete(context.Background(), "sys jane@example.com", "prompt", nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fake.Calls[0].System, "jane@example.com") {
		t.Errorf("nil redactor did not fall back to default: %q", fake.Calls[0].System)
	}
}

func TestBudgetCapStopsCalls(t *testing.T) {
	fake := NewFake("a", "b", "c")
	fake.CostPerCall = 0.6
	c := NewRedacting(fake)
	c.MaxUSD = 1.0
	for i := 0; i < 2; i++ {
		if _, err := c.Complete(context.Background(), "s", "p", nil); err != nil {
			t.Fatal(err)
		}
	}
	_, err := c.Complete(context.Background(), "s", "p", nil)
	var be *BudgetExceeded
	if !errors.As(err, &be) {
		t.Fatalf("err = %v", err)
	}
}

func TestFakeRespectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewFake("ok").Complete(ctx, "s", "p", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
