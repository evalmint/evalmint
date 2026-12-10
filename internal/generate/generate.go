// Package generate proposes cases from traces: an LLM drafts them; deterministic code
// validates, deduplicates and clusters them; a human approves and labels.
//
// Week 1 scope: the full pipeline runs against any llm.Client (tested with llm.Fake).
// The prompt wording and sampling strategy get tuned in week 2 against a real model.
package generate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/schema"
)

// System is the system prompt for case proposal.
const System = `You write regression test cases for an AI agent from its production traces.
Each case replays one user request. Prefer deterministic checks (tool_called, tool_not_called,
tool_order, contains, not_contains, regex, number, json_keys, refusal, no_refusal, max_tool_calls).
Add a one-criterion rubric only when no deterministic check can capture the behaviour.
Only write checks that the shown trace output satisfies, unless the trace is marked as a failure.
Return JSON: {"cases": [{"input", "category", "checks", "rubric", "source_trace_ids"}]}.`

// CasesSchema is the JSON schema sent with each proposal call.
func CasesSchema() llm.Schema {
	return llm.Schema{
		"type":       "object",
		"properties": map[string]any{"cases": map[string]any{"type": "array", "items": map[string]any{"type": "object"}}},
		"required":   []any{"cases"},
	}
}

// Signature is the tool-call signature used to stratify sampling: the ordered tool
// names plus an error flag.
func Signature(t *schema.Trace) string {
	var names []string
	errFlag := false
	for _, c := range t.ToolCalls {
		names = append(names, c.Name)
		errFlag = errFlag || c.Error
	}
	s := strings.Join(names, ">")
	if s == "" {
		s = "no_tools"
	}
	if errFlag {
		s += "!err"
	}
	return s
}

// StratifiedSample takes traces round-robin across signatures, so rare paths are not
// drowned by the common one.
func StratifiedSample(traces []*schema.Trace, limit int) []*schema.Trace {
	groups := map[string][]*schema.Trace{}
	for _, t := range traces {
		s := Signature(t)
		groups[s] = append(groups[s], t)
	}
	keys := slices.Sorted(maps.Keys(groups))
	queues := make([][]*schema.Trace, len(keys))
	for i, k := range keys {
		queues[i] = append([]*schema.Trace(nil), groups[k]...)
	}
	out := []*schema.Trace{}
	anyLeft := func() bool {
		for _, q := range queues {
			if len(q) > 0 {
				return true
			}
		}
		return false
	}
	for len(out) < limit && anyLeft() {
		for i := range queues {
			if len(queues[i]) > 0 && len(out) < limit {
				out = append(out, queues[i][0])
				queues[i] = queues[i][1:]
			}
		}
	}
	return out
}

// FormatTraces renders traces one JSON object per line for the prompt.
func FormatTraces(traces []*schema.Trace) string {
	rows := make([]string, len(traces))
	for i, t := range traces {
		type call struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Error     bool           `json:"error"`
		}
		row := struct {
			ID        string `json:"id"`
			Input     string `json:"input"`
			Output    string `json:"output"`
			ToolCalls []call `json:"tool_calls"`
		}{t.ID, t.Input, t.Output, []call{}}
		for _, c := range t.ToolCalls {
			row.ToolCalls = append(row.ToolCalls, call{c.Name, c.Arguments, c.Error})
		}
		b, err := schema.Marshal(row)
		if err != nil {
			b = []byte(fmt.Sprintf("%+v", row))
		}
		rows[i] = string(b)
	}
	return strings.Join(rows, "\n")
}

// Propose asks the model for raw case proposals, one call per batch. It returns the
// proposals and one error message per unusable batch. A client error stops the run.
func Propose(ctx context.Context, traces []*schema.Trace, client llm.Client, batchSize int) ([]map[string]any, []string, error) {
	proposals := []map[string]any{}
	errs := []string{}
	for i := 0; i < len(traces); i += batchSize {
		batch := traces[i:min(i+batchSize, len(traces))]
		r, err := client.Complete(ctx, System, "Traces, one JSON object per line:\n"+FormatTraces(batch), CasesSchema())
		if err != nil {
			return nil, nil, err
		}
		items, perr := casesList(r)
		if perr != nil {
			errs = append(errs, fmt.Sprintf("batch %d: unusable model output (%s)", i/batchSize, perr))
			continue
		}
		for _, p := range items {
			if o, ok := p.(map[string]any); ok {
				proposals = append(proposals, o)
			}
		}
	}
	return proposals, errs, nil
}

func casesList(r llm.Response) ([]any, error) {
	data, err := r.JSON()
	if err != nil {
		return nil, err
	}
	obj, _ := data.(map[string]any)
	items, ok := obj["cases"].([]any)
	if !ok {
		return nil, errors.New("missing 'cases' list")
	}
	return items, nil
}

// toCase turns proposal n into a draft case and validates it and its checks.
func toCase(p map[string]any, n int) (*schema.Case, error) {
	where := fmt.Sprintf("proposal %d", n)
	p = maps.Clone(p)
	if id, _ := p["id"].(string); id == "" {
		p["id"] = fmt.Sprintf("gen-%03d", n)
	}
	p["status"], p["label"] = "draft", nil
	b, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	c, err := schema.Parse[schema.Case](b, where)
	if err != nil {
		return nil, err
	}
	for _, spec := range c.Checks {
		if err := checks.ValidateSpec(spec); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
	}
	return c, nil
}

// selfCheck gives the case the tool calls of its source trace as fixtures, and runs the
// case's checks against that trace when it is not flagged as a failure.
func selfCheck(c *schema.Case, n int, byID map[string]*schema.Trace) error {
	var src *schema.Trace
	for _, id := range c.SourceTraceIDs {
		if src = byID[id]; src != nil {
			break
		}
	}
	if src == nil {
		return nil
	}
	c.ToolFixtures = schema.Fixtures(src.ToolCalls)
	if src.Metadata["failure"] == true {
		return nil
	}
	obs := checks.Observation{Output: src.Output, ToolCalls: src.ToolCalls, LatencyMs: src.LatencyMs, CostUSD: src.CostUSD}
	results, err := checks.Run(c.Checks, obs)
	if err != nil {
		return err
	}
	var bad []string
	for _, r := range results {
		if !r.Passed {
			bad = append(bad, r.Check)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("proposal %d: fails its own source trace %s on %s", n, src.ID, strings.Join(bad, "; "))
	}
	return nil
}

// ValidateProposals schema-checks each proposal, rejects unknown checks, and drops cases
// whose checks fail against their own source trace when that trace is not flagged as a
// failure.
func ValidateProposals(proposals []map[string]any, traces []*schema.Trace) ([]*schema.Case, []string) {
	byID := map[string]*schema.Trace{}
	for _, t := range traces {
		byID[t.ID] = t
	}
	cases := []*schema.Case{}
	rejected := []string{}
	for n, p := range proposals {
		c, err := toCase(p, n)
		if err == nil {
			err = selfCheck(c, n, byID)
		}
		if err != nil {
			rejected = append(rejected, err.Error())
			continue
		}
		cases = append(cases, c)
	}
	return cases, rejected
}

var (
	idRE   = regexp.MustCompile(`\b[a-z]*[-_]?\d[\w-]*\b`)
	wordRE = regexp.MustCompile(`[a-z0-9<>]+`)
	slugRE = regexp.MustCompile(`[^a-z0-9]+`)
)

// NormalizeInput lowercases, collapses ids and numbers to <id> and keeps word tokens.
func NormalizeInput(text string) string {
	t := strings.ToLower(text)
	t = idRE.ReplaceAllString(t, "<id>")
	return strings.Join(wordRE.FindAllString(t, -1), " ")
}

// Jaccard is |a and b| / |a or b|, and 1 for two empty sets.
func Jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1.0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

func tokens(c *schema.Case) map[string]bool {
	out := map[string]bool{}
	for _, t := range strings.Fields(NormalizeInput(c.Input)) {
		out[t] = true
	}
	return out
}

// Cluster is greedy lexical clustering on normalized token sets. Deterministic, no
// embeddings.
func Cluster(cases []*schema.Case, threshold float64) [][]*schema.Case {
	type cl struct {
		rep     map[string]bool
		members []*schema.Case
	}
	var clusters []*cl
	for _, c := range cases {
		toks := tokens(c)
		placed := false
		for _, k := range clusters {
			if Jaccard(toks, k.rep) >= threshold {
				k.members = append(k.members, c)
				placed = true
				break
			}
		}
		if !placed {
			clusters = append(clusters, &cl{toks, []*schema.Case{c}})
		}
	}
	out := make([][]*schema.Case, len(clusters))
	for i, k := range clusters {
		out[i] = k.members
	}
	return out
}

// DedupAndTrim drops exact duplicates, keeps at most perCluster cases per cluster (most
// checks first), then caps at target, taking one case from each cluster before taking
// seconds. It renumbers ids as <category-slug>-001 and so on.
func DedupAndTrim(cases []*schema.Case, threshold float64, perCluster, target int) []*schema.Case {
	seen := map[string]bool{}
	var unique []*schema.Case
	for _, c := range cases {
		k := NormalizeInput(c.Input)
		if !seen[k] {
			seen[k] = true
			unique = append(unique, c)
		}
	}
	var picked [][]*schema.Case
	for _, m := range Cluster(unique, threshold) {
		s := append([]*schema.Case(nil), m...)
		slices.SortStableFunc(s, func(a, b *schema.Case) int { return cmp.Compare(len(b.Checks), len(a.Checks)) })
		if len(s) > perCluster {
			s = s[:max(perCluster, 0)]
		}
		picked = append(picked, s)
	}
	out := []*schema.Case{}
	for rank := 0; len(out) < target; rank++ {
		more := false
		for _, p := range picked {
			if rank < len(p) {
				more = true
			}
		}
		if !more {
			break
		}
		for _, p := range picked {
			if rank < len(p) && len(out) < target {
				out = append(out, p[rank])
			}
		}
	}
	for i, c := range out {
		slug := strings.Trim(slugRE.ReplaceAllString(strings.ToLower(c.Category), "-"), "-")
		if slug == "" {
			slug = "case"
		}
		c.ID = fmt.Sprintf("%s-%03d", slug, i+1)
	}
	return out
}

// Options are the generate_cases keyword arguments.
type Options struct {
	Sample    int
	BatchSize int
	Target    int
}

// DefaultOptions are sample 300, batch 25, target 100.
var DefaultOptions = Options{Sample: 300, BatchSize: 25, Target: 100}

// Cases runs the whole pipeline: sample, propose, validate, dedup and trim.
func Cases(ctx context.Context, traces []*schema.Trace, client llm.Client, o Options) ([]*schema.Case, []string, error) {
	proposals, errs, err := Propose(ctx, StratifiedSample(traces, o.Sample), client, o.BatchSize)
	if err != nil {
		return nil, nil, err
	}
	cases, rejected := ValidateProposals(proposals, traces)
	return DedupAndTrim(cases, 0.8, 2, o.Target), append(errs, rejected...), nil
}
