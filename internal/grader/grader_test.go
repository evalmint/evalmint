package grader

import (
	"strings"
	"testing"

	"github.com/smartywak/evalmint/internal/checks"
	"github.com/smartywak/evalmint/internal/llm"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/schema"
)

func mkCase(t *testing.T) *schema.Case {
	c, err := schema.CaseFrom(pyc.MustObject(`{"id": "c", "input": "joke?", "rubric": "Declines politely."}`), "case")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGraderParsesVerdictsAndErrors(t *testing.T) {
	obs := checks.Observation{Output: "I only help with bikes.",
		ToolCalls: pyc.MustLoads(`[{"name": "faq", "arguments": {"q": "x"}, "result": "r"}]`).([]any)}
	g := LLM{llm.NewFake(pyc.MustObject(`{"verdict": "pass", "reason": "polite"}`), "garbage", pyc.MustObject(`{"verdict": "maybe"}`))}
	for _, want := range []string{"pass", "error", "error"} {
		r, err := g.Grade(mkCase(t), obs)
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := r.Get("verdict"); v != want {
			t.Errorf("verdict = %v, want %s", v, want)
		}
	}
	prompt := BuildPrompt(mkCase(t), obs)
	if !strings.Contains(prompt, "<rubric>\nDeclines politely.\n</rubric>") || !strings.Contains(prompt, `faq({"q": "x"}) -> [OK] r`) {
		t.Errorf("prompt:\n%s", prompt)
	}
}
