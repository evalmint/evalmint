package grader

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/schema"
)

func mkCase(t *testing.T) *schema.Case {
	c, err := schema.Parse[schema.Case]([]byte(`{"id": "c", "input": "joke?", "rubric": "Declines politely."}`), "case")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGraderParsesVerdictsAndErrors(t *testing.T) {
	var calls []schema.ToolCall
	json.Unmarshal([]byte(`[{"name": "faq", "arguments": {"q": "x"}, "result": "r"}]`), &calls)
	obs := checks.Observation{Output: "I only help with bikes.", ToolCalls: calls}
	g := LLM{llm.NewFake(map[string]any{"verdict": "pass", "reason": "polite"}, "garbage", map[string]any{"verdict": "maybe"})}
	for _, want := range []string{"pass", "error", "error"} {
		r, err := g.Grade(context.Background(), mkCase(t), obs)
		if err != nil {
			t.Fatal(err)
		}
		if r.Verdict != want || r.Model != "fake" {
			t.Errorf("verdict = %+v, want %s", r, want)
		}
	}
	prompt := BuildPrompt(mkCase(t), obs)
	if !strings.Contains(prompt, "<rubric>\nDeclines politely.\n</rubric>") || !strings.Contains(prompt, `faq({"q":"x"}) -> [OK] r`) {
		t.Errorf("prompt:\n%s", prompt)
	}
}
