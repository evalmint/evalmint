package redact

import (
	"strings"
	"testing"

	"github.com/smartywak/evalmint/internal/schema"
)

func TestRedactsEmailPhoneCardIBAN(t *testing.T) {
	text := "Mail jane.doe@example.com or call +34 612 345 678. Card 4111 1111 1111 1111, " +
		"IBAN ES91 2100 0418 4502 0005 1332."
	out := Default(text)
	for _, secret := range []string{"jane.doe@example.com", "612 345 678", "4111 1111 1111 1111", "ES91 2100"} {
		if strings.Contains(out, secret) {
			t.Errorf("%q still in %q", secret, out)
		}
	}
	for _, tag := range []string{"[EMAIL]", "[PHONE]", "[CARD]", "[IBAN]"} {
		if !strings.Contains(out, tag) {
			t.Errorf("%s missing from %q", tag, out)
		}
	}
}

func TestKeepsOrdinaryNumbersAndIDs(t *testing.T) {
	text := "Booking BK-1042 costs 45.50 EUR for 3 days, order 2026-11-22."
	if got := Default(text); got != text {
		t.Errorf("got %q", got)
	}
}

func TestNonLuhnLongNumberIsNotACard(t *testing.T) {
	if strings.Contains(Default("ref 1234 5678 9012 3456"), "[CARD]") {
		t.Error("non-Luhn number redacted as a card")
	}
}

func TestRedactTraceCoversAllTextFields(t *testing.T) {
	tr, err := schema.Parse[schema.Trace]([]byte(`{
		"id": "t", "input": "I am a@b.io", "output": "Sent to a@b.io",
		"messages": [{"role": "user", "content": "a@b.io"}],
		"tool_calls": [{"name": "email", "arguments": {"to": "a@b.io", "n": 1}, "result": "ok a@b.io"}]}`), "trace")
	if err != nil {
		t.Fatal(err)
	}
	Trace(tr, Default)
	if b, _ := schema.Marshal(tr); strings.Contains(string(b), "a@b.io") {
		s := string(b)
		t.Errorf("email left in %s", s)
	}
	if n := tr.ToolCalls[0].Arguments["n"]; n != 1.0 {
		t.Errorf("n = %v", n)
	}
}

// Custom hooks are not supported yet; they are rejected with a clear error.
func TestLoadHookDefaultAndCustom(t *testing.T) {
	r, err := LoadHook("")
	if err != nil || r("a@b.io") != "[EMAIL]" {
		t.Fatalf("default hook: %v", err)
	}
	if _, err := LoadHook("builtins:str"); err == nil || !strings.Contains(err.Error(), "not supported yet") {
		t.Errorf("custom hook err = %v", err)
	}
	if _, err := LoadHook("nocolon"); err == nil || !strings.Contains(err.Error(), "package.module:function") {
		t.Errorf("malformed hook err = %v", err)
	}
}
