// Package grader is the LLM grader for the behaviours deterministic checks cannot capture.
//
// One criterion per case (the rubric), verdict pass or fail with a one-sentence reason.
// Prompt pattern reused from the public eval sample: grade one criterion only, partial
// means fail, tool results are the ground truth for facts.
package grader

import (
	"errors"
	"fmt"
	"strings"

	"github.com/smartywak/evalmint/internal/checks"
	"github.com/smartywak/evalmint/internal/llm"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/schema"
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
func VerdictSchema() *pyc.Object {
	return pyc.NewObject(
		"type", "object",
		"properties", pyc.NewObject(
			"reason", pyc.NewObject("type", "string"),
			"verdict", pyc.NewObject("type", "string", "enum", []any{"pass", "fail"})),
		"required", []any{"reason", "verdict"},
		"additionalProperties", false,
	)
}

// FormatToolResults renders tool calls for the prompt, cut at limit characters.
func FormatToolResults(calls []any, limit int) string {
	if len(calls) == 0 {
		return "(no tools were called)"
	}
	parts := make([]string, len(calls))
	for i, c := range calls {
		o, _ := c.(*pyc.Object)
		tag := "OK"
		if pyc.Truthy(o.GetOr("error", nil)) {
			tag = "ERROR"
		}
		args := o.GetOr("arguments", nil)
		if !pyc.Truthy(args) {
			args = pyc.NewObject()
		}
		parts[i] = fmt.Sprintf("%s(%s) -> [%s] %s", pyc.Str(o.GetOr("name", nil)), pyc.DumpsUnicode(args), tag,
			pyc.Str(o.GetOr("result", nil)))
	}
	return pyc.Slice(strings.Join(parts, "\n"), 0, limit)
}

// BuildPrompt fills the grading template for one case and observation.
func BuildPrompt(c *schema.Case, obs checks.Observation) string {
	rubric := ""
	if c.HasRubric() {
		rubric = pyc.Str(c.Rubric)
	}
	return head + c.Input + "\n</request>\n\n<tool_results>\n" + FormatToolResults(obs.ToolCalls, 3000) +
		"\n</tool_results>\n\n<reply>\n" + obs.Output + "\n</reply>\n\n<rubric>\n" + rubric +
		"\n</rubric>\n\nGive a one-sentence reason first, then the verdict."
}

// LLM grades with a model client.
type LLM struct{ Client llm.Client }

// Grade returns {"verdict", "reason", "cost_usd", "model"}; an unparseable reply gives
// verdict "error". Client errors (such as the spend cap) are returned.
func (g LLM) Grade(c *schema.Case, obs checks.Observation) (*pyc.Object, error) {
	r, err := g.Client.Complete(System, BuildPrompt(c, obs), VerdictSchema())
	if err != nil {
		return nil, err
	}
	data, perr := r.JSON()
	var verdict any
	if perr == nil {
		obj, ok := data.(*pyc.Object)
		if !ok {
			perr = fmt.Errorf("'%s' object has no attribute 'get'", pyc.TypeName(data))
		} else {
			verdict = obj.GetOr("verdict", nil)
			if v, _ := verdict.(string); v != "pass" && v != "fail" {
				perr = errors.New("bad verdict " + pyc.Repr(verdict))
			} else {
				return pyc.NewObject("verdict", v, "reason", obj.GetOr("reason", ""), "cost_usd", r.CostUSD,
					"model", g.Client.Model()), nil
			}
		}
	}
	return pyc.NewObject("verdict", "error", "reason", "unparseable grader output: "+perr.Error(),
		"cost_usd", r.CostUSD, "model", g.Client.Model()), nil
}
