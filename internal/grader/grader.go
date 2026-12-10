// Package grader is the LLM grader for the behaviours deterministic checks cannot capture.
//
// One criterion per case (the rubric), verdict pass or fail with a one-sentence reason.
// Prompt pattern reused from the public eval sample: grade one criterion only, partial
// means fail, tool results are the ground truth for facts.
package grader

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/schema"
)

// System is the grader system prompt.
const System = "You grade one reply from an AI agent against one criterion. Answer only with the JSON requested."

const head = `Grade ONE criterion only, written below as the rubric. Ignore style, length and tone unless
the rubric mentions them. Tool calls, numbers and formats were already checked by code.

Decide "pass" if the reply fully meets the rubric, otherwise "fail". When it partly meets it, choose "fail".
Base the decision only on the request, the tool results and the reply. Tool results are the ground truth.

<request>
`

// VerdictSchema is the JSON schema for the grader reply.
func VerdictSchema() llm.Schema {
	return llm.Schema{
		"type": "object",
		"properties": map[string]any{
			"reason":  map[string]any{"type": "string"},
			"verdict": map[string]any{"type": "string", "enum": []any{"pass", "fail"}},
		},
		"required":             []any{"reason", "verdict"},
		"additionalProperties": false,
	}
}

// FormatToolResults renders tool calls for the prompt, cut at limit characters.
func FormatToolResults(calls []schema.ToolCall, limit int) string {
	if len(calls) == 0 {
		return "(no tools were called)"
	}
	parts := make([]string, len(calls))
	for i, c := range calls {
		tag := map[bool]string{false: "OK", true: "ERROR"}[c.Error]
		args, err := schema.Marshal(c.Arguments)
		if err != nil {
			args = []byte(fmt.Sprint(c.Arguments))
		}
		result := "null"
		if c.Result != nil {
			result = *c.Result
		}
		parts[i] = fmt.Sprintf("%s(%s) -> [%s] %s", c.Name, args, tag, result)
	}
	r := []rune(strings.Join(parts, "\n"))
	return string(r[:min(limit, len(r))])
}

// BuildPrompt fills the grading template for one case and observation.
func BuildPrompt(c *schema.Case, obs checks.Observation) string {
	return head + c.Input + "\n</request>\n\n<tool_results>\n" + FormatToolResults(obs.ToolCalls, 3000) +
		"\n</tool_results>\n\n<reply>\n" + obs.Output + "\n</reply>\n\n<rubric>\n" + c.Rubric +
		"\n</rubric>\n\nGive a one-sentence reason first, then the verdict."
}

// LLM grades with a model client.
type LLM struct{ Client llm.Client }

// Grade returns the verdict; an unparseable reply gives verdict "error". Client errors
// (such as the spend cap) are returned.
func (g LLM) Grade(ctx context.Context, c *schema.Case, obs checks.Observation) (*schema.Verdict, error) {
	r, err := g.Client.Complete(ctx, System, BuildPrompt(c, obs), VerdictSchema())
	if err != nil {
		return nil, err
	}
	v := &schema.Verdict{CostUSD: r.CostUSD, Model: g.Client.Model()}
	if err := json.Unmarshal([]byte(r.Text), v); err != nil {
		v.Verdict, v.Reason = "error", "unparseable grader output: "+err.Error()
	} else if v.Verdict != "pass" && v.Verdict != "fail" {
		v.Verdict, v.Reason = "error", fmt.Sprintf("unparseable grader output: bad verdict %q", v.Verdict)
	}
	v.CostUSD, v.Model = r.CostUSD, g.Client.Model()
	return v, nil
}
