package llm

import (
	"errors"
	"strings"
	"testing"
)

// These tests port the privacy and spend part of tests/test_llm_parts.py.

func TestRedactingClientNeverForwardsPII(t *testing.T) {
	fake := NewFake("ok")
	if _, err := NewRedacting(fake).Complete("sys jane@example.com", "call +34 612 345 678 or mail jane@example.com", nil); err != nil {
		t.Fatal(err)
	}
	sent := fake.Calls[0].System + fake.Calls[0].Prompt
	if strings.Contains(sent, "jane@example.com") || strings.Contains(sent, "612 345 678") {
		t.Errorf("PII forwarded: %q", sent)
	}
}

func TestBudgetCapStopsCalls(t *testing.T) {
	fake := NewFake("a", "b", "c")
	fake.CostPerCall = 0.6
	c := NewRedacting(fake)
	c.MaxUSD = 1.0
	for i := 0; i < 2; i++ {
		if _, err := c.Complete("s", "p", nil); err != nil {
			t.Fatal(err)
		}
	}
	_, err := c.Complete("s", "p", nil)
	var be *BudgetExceeded
	if !errors.As(err, &be) {
		t.Fatalf("err = %v", err)
	}
}
