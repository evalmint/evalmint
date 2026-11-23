// Package schema holds the normalized records: Trace (a production agent run), Case
// (a test) and RunRecord (a scored result), plus JSONL read and write.
//
// Every From* function returns a *Error with a readable message on bad input. The JSON
// written has the same field names and order as the Python implementation.
package schema

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/smartywak/evalmint/internal/pyc"
)

// Error is a schema validation error (Python's SchemaError).
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errf(format string, a ...any) *Error { return &Error{Msg: fmt.Sprintf(format, a...)} }

func reqStr(d *pyc.Object, key, where string) (string, error) {
	v, _ := d.Get(key)
	s, ok := v.(string)
	if !ok || pyc.Strip(s) == "" {
		return "", errf("%s: '%s' must be a non-empty string", where, key)
	}
	return s, nil
}

func optNum(d *pyc.Object, key, where string) (*float64, error) {
	v, _ := d.Get(key)
	if v == nil {
		return nil, nil
	}
	if !pyc.IsNumber(v) {
		return nil, errf("%s: '%s' must be a number", where, key)
	}
	f := pyc.F(v)
	return &f, nil
}

func numOrNil(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// ToolCall is one tool call inside a trace.
type ToolCall struct {
	Name      string
	Arguments *pyc.Object
	Result    *string
	Error     bool
}

// ToolCallFrom validates one tool call.
func ToolCallFrom(v any, where string) (ToolCall, error) {
	d, ok := v.(*pyc.Object)
	if !ok {
		return ToolCall{}, errf("%s: must be an object", where)
	}
	argsV := d.GetOr("arguments", nil)
	if !pyc.Truthy(argsV) {
		argsV = pyc.NewObject()
	}
	args, ok := argsV.(*pyc.Object)
	if !ok {
		return ToolCall{}, errf("%s: 'arguments' must be an object", where)
	}
	var result *string
	if r, _ := d.Get("result"); r != nil {
		s, ok := r.(string)
		if !ok {
			s = pyc.DumpsUnicode(r)
		}
		result = &s
	}
	name, err := reqStr(d, "name", where)
	if err != nil {
		return ToolCall{}, err
	}
	return ToolCall{Name: name, Arguments: args, Result: result, Error: pyc.Truthy(d.GetOr("error", false))}, nil
}

// ToObject is dataclasses.asdict(ToolCall).
func (t ToolCall) ToObject() *pyc.Object {
	return pyc.NewObject("name", t.Name, "arguments", t.Arguments, "result", strOrNil(t.Result), "error", t.Error)
}

// Trace is one production agent run.
type Trace struct {
	ID           string
	Input        string
	Output       string
	ToolCalls    []ToolCall
	Messages     []any
	Model        any
	Timestamp    any
	LatencyMs    *float64
	CostUSD      *float64
	InputTokens  *float64
	OutputTokens *float64
	Metadata     *pyc.Object
	Source       any
}

// TraceFrom validates a trace object.
func TraceFrom(v any, where string) (*Trace, error) {
	d, ok := v.(*pyc.Object)
	if !ok {
		return nil, errf("%s: must be an object", where)
	}
	tidV, _ := d.Get("id")
	if pyc.IsInt(tidV) {
		tidV, _ = pyc.IntString(tidV)
	}
	tid, ok := tidV.(string)
	if !ok || pyc.Strip(tid) == "" {
		return nil, errf("%s: 'id' must be a non-empty string", where)
	}
	output, ok := d.GetOr("output", nil).(string)
	if !ok {
		return nil, errf("%s: 'output' must be a string", where)
	}
	callsV := d.GetOr("tool_calls", nil)
	if !pyc.Truthy(callsV) {
		callsV = []any{}
	}
	calls, ok := callsV.([]any)
	if !ok {
		return nil, errf("%s: 'tool_calls' must be a list", where)
	}
	metaV := d.GetOr("metadata", nil)
	if !pyc.Truthy(metaV) {
		metaV = pyc.NewObject()
	}
	meta, ok := metaV.(*pyc.Object)
	if !ok {
		return nil, errf("%s: 'metadata' must be an object", where)
	}
	t := &Trace{ID: tid, Output: output, Metadata: meta}
	var err error
	if t.Input, err = reqStr(d, "input", where); err != nil {
		return nil, err
	}
	t.ToolCalls = []ToolCall{}
	for i, c := range calls {
		tc, err := ToolCallFrom(c, fmt.Sprintf("%s.tool_calls[%d]", where, i))
		if err != nil {
			return nil, err
		}
		t.ToolCalls = append(t.ToolCalls, tc)
	}
	msgs := d.GetOr("messages", nil)
	if !pyc.Truthy(msgs) {
		msgs = []any{}
	}
	if t.Messages, err = pyc.List(msgs); err != nil {
		return nil, errf("%s: 'messages': %v", where, err)
	}
	t.Model = d.GetOr("model", nil)
	t.Timestamp = d.GetOr("timestamp", nil)
	for _, f := range []struct {
		key string
		dst **float64
	}{{"latency_ms", &t.LatencyMs}, {"cost_usd", &t.CostUSD}, {"input_tokens", &t.InputTokens}, {"output_tokens", &t.OutputTokens}} {
		if *f.dst, err = optNum(d, f.key, where); err != nil {
			return nil, err
		}
	}
	t.Source = d.GetOr("source", nil)
	if !pyc.Truthy(t.Source) {
		t.Source = "unknown"
	}
	return t, nil
}

// ToObject is dataclasses.asdict(Trace).
func (t *Trace) ToObject() *pyc.Object {
	calls := make([]any, len(t.ToolCalls))
	for i, c := range t.ToolCalls {
		calls[i] = c.ToObject()
	}
	msgs := t.Messages
	if msgs == nil {
		msgs = []any{}
	}
	meta := t.Metadata
	if meta == nil {
		meta = pyc.NewObject()
	}
	return pyc.NewObject(
		"id", t.ID, "input", t.Input, "output", t.Output, "tool_calls", calls, "messages", msgs,
		"model", t.Model, "timestamp", t.Timestamp, "latency_ms", numOrNil(t.LatencyMs),
		"cost_usd", numOrNil(t.CostUSD), "input_tokens", numOrNil(t.InputTokens),
		"output_tokens", numOrNil(t.OutputTokens), "metadata", meta, "source", t.Source)
}

// ToolCallObjects returns the tool calls as plain objects, the shape checks look at.
func (t *Trace) ToolCallObjects() []any {
	out := make([]any, len(t.ToolCalls))
	for i, c := range t.ToolCalls {
		out[i] = c.ToObject()
	}
	return out
}

// Case is one test.
type Case struct {
	ID              string
	Input           string
	Category        string
	Checks          []*pyc.Object
	Rubric          any
	ReferenceOutput any
	SourceTraceIDs  []any
	Tags            []any
	Status          string
	Label           *string
}

// HasRubric is Python's truthiness of case.rubric.
func (c *Case) HasRubric() bool { return pyc.Truthy(c.Rubric) }

// CaseFrom validates a case object.
func CaseFrom(v any, where string) (*Case, error) {
	d, ok := v.(*pyc.Object)
	if !ok {
		return nil, errf("%s: must be an object", where)
	}
	checksV := d.GetOr("checks", nil)
	if !pyc.Truthy(checksV) {
		checksV = []any{}
	}
	badChecks := errf("%s: 'checks' must be a list of objects with a string 'type'", where)
	list, ok := checksV.([]any)
	if !ok {
		return nil, badChecks
	}
	checks := make([]*pyc.Object, 0, len(list))
	for _, c := range list {
		o, ok := c.(*pyc.Object)
		if !ok {
			return nil, badChecks
		}
		if _, ok := o.GetOr("type", nil).(string); !ok {
			return nil, badChecks
		}
		checks = append(checks, o)
	}
	statusV := d.GetOr("status", "draft")
	status, _ := statusV.(string)
	if status != "draft" && status != "approved" {
		return nil, errf("%s: 'status' must be one of ('draft', 'approved')", where)
	}
	var label *string
	if lv := d.GetOr("label", nil); lv != nil {
		s, _ := lv.(string)
		if s != "pass" && s != "fail" {
			return nil, errf("%s: 'label' must be one of ('pass', 'fail') or null", where)
		}
		label = &s
	}
	rubric := d.GetOr("rubric", nil)
	if len(checks) == 0 && !pyc.Truthy(rubric) {
		return nil, errf("%s: a case needs at least one check or a rubric", where)
	}
	c := &Case{Checks: checks, Rubric: rubric, Status: status, Label: label}
	var err error
	if c.ID, err = reqStr(d, "id", where); err != nil {
		return nil, err
	}
	if c.Input, err = reqStr(d, "input", where); err != nil {
		return nil, err
	}
	c.Category = "general"
	if cat := d.GetOr("category", nil); pyc.Truthy(cat) {
		s, ok := cat.(string)
		if !ok {
			return nil, errf("%s: 'category' must be a string", where)
		}
		c.Category = s
	}
	c.ReferenceOutput = d.GetOr("reference_output", nil)
	for _, f := range []struct {
		key string
		dst *[]any
	}{{"source_trace_ids", &c.SourceTraceIDs}, {"tags", &c.Tags}} {
		val := d.GetOr(f.key, nil)
		if !pyc.Truthy(val) {
			val = []any{}
		}
		if *f.dst, err = pyc.List(val); err != nil {
			return nil, errf("%s: '%s': %v", where, f.key, err)
		}
	}
	return c, nil
}

// ToObject is dataclasses.asdict(Case).
func (c *Case) ToObject() *pyc.Object {
	checks := make([]any, len(c.Checks))
	for i, ch := range c.Checks {
		checks[i] = ch
	}
	return pyc.NewObject(
		"id", c.ID, "input", c.Input, "category", c.Category, "checks", checks, "rubric", c.Rubric,
		"reference_output", c.ReferenceOutput, "source_trace_ids", orEmpty(c.SourceTraceIDs),
		"tags", orEmpty(c.Tags), "status", c.Status, "label", strOrNil(c.Label))
}

func orEmpty(a []any) []any {
	if a == nil {
		return []any{}
	}
	return a
}

// RunRecord is one scored result. FailedBy is "error", "checks", "grader" or "" (None).
// LatencyMs and CostUSD keep the number exactly as the target reported it (an integer
// stays an integer), so the files match the Python output byte for byte.
type RunRecord struct {
	CaseID    string
	Category  string
	Passed    bool
	Output    string
	ToolCalls []any
	Checks    []*pyc.Object
	Grader    *pyc.Object
	LatencyMs any
	CostUSD   any
	Error     *string
	Tags      []any
	FailedBy  string
	Skipped   bool
}

// ToObject is dataclasses.asdict(RunRecord).
func (r *RunRecord) ToObject() *pyc.Object {
	checks := make([]any, len(r.Checks))
	for i, c := range r.Checks {
		checks[i] = c
	}
	var grader any
	if r.Grader != nil {
		grader = r.Grader
	}
	var failedBy any
	if r.FailedBy != "" {
		failedBy = r.FailedBy
	}
	return pyc.NewObject(
		"case_id", r.CaseID, "category", r.Category, "passed", r.Passed, "output", r.Output,
		"tool_calls", orEmpty(r.ToolCalls), "checks", checks, "grader", grader,
		"latency_ms", r.LatencyMs, "cost_usd", r.CostUSD, "error", strOrNil(r.Error),
		"tags", orEmpty(r.Tags), "failed_by", failedBy, "skipped", r.Skipped)
}

// RunRecordFrom reads a record written by either implementation. Missing keys take
// their defaults and unknown keys are ignored, as in Python.
func RunRecordFrom(v any) (*RunRecord, error) {
	d, ok := v.(*pyc.Object)
	if !ok {
		return nil, errf("run record must be an object, got %s", pyc.TypeName(v))
	}
	r := &RunRecord{ToolCalls: []any{}, Checks: []*pyc.Object{}, Tags: []any{}}
	bad := func(k string) error { return errf("run record: '%s' has an unexpected type", k) }
	for _, k := range d.Keys() {
		val, _ := d.Get(k)
		var ok bool
		switch k {
		case "case_id":
			r.CaseID, ok = val.(string)
		case "category":
			r.Category, ok = val.(string)
		case "passed":
			r.Passed, ok = val.(bool)
		case "output":
			r.Output, ok = val.(string)
		case "tool_calls":
			r.ToolCalls, ok = val.([]any)
		case "checks":
			var list []any
			if list, ok = val.([]any); ok {
				r.Checks = make([]*pyc.Object, 0, len(list))
				for _, c := range list {
					o, isObj := c.(*pyc.Object)
					if !isObj {
						return nil, bad(k)
					}
					r.Checks = append(r.Checks, o)
				}
			}
		case "grader":
			r.Grader, ok = val.(*pyc.Object)
			ok = ok || val == nil
		case "latency_ms":
			r.LatencyMs, ok = val, val == nil || pyc.IsNumber(val)
		case "cost_usd":
			r.CostUSD, ok = val, val == nil || pyc.IsNumber(val)
		case "error":
			if val == nil {
				r.Error, ok = nil, true
			} else {
				var s string
				s, ok = val.(string)
				r.Error = &s
			}
		case "tags":
			r.Tags, ok = val.([]any)
		case "failed_by":
			if val == nil {
				r.FailedBy, ok = "", true
			} else {
				r.FailedBy, ok = val.(string)
			}
		case "skipped":
			r.Skipped, ok = val.(bool)
		default:
			ok = true
		}
		if !ok {
			return nil, bad(k)
		}
	}
	return r, nil
}

// HasTag reports whether tag is in the record's tags (Python's `tag in r.tags`).
func HasTag(tags []any, tag any) bool {
	for _, t := range tags {
		if pyc.Equal(t, tag) {
			return true
		}
	}
	return false
}

// Line is one parsed JSONL line with its 1-based line number.
type Line struct {
	N   int
	Val any
}

// ReadJSONL parses every non-blank line. Bad JSON is a *Error naming the line.
func ReadJSONL(path string) ([]Line, error) {
	text, err := pyc.ReadText(path)
	if err != nil {
		return nil, err
	}
	var out []Line
	for i, line := range pyc.Lines(text) {
		if pyc.Strip(line) == "" {
			continue
		}
		v, err := pyc.Loads(line)
		if err != nil {
			return nil, errf("%s:%d: invalid JSON (%s)", path, i+1, err.(*pyc.JSONError).Msg)
		}
		out = append(out, Line{N: i + 1, Val: v})
	}
	return out, nil
}

// Row is anything WriteJSONL can write.
type Row interface{ ToObject() *pyc.Object }

// WriteJSONL writes one JSON object per line (Python json.dumps, ensure_ascii=False),
// creating the parent directory.
func WriteJSONL[T Row](path string, rows []T) (int, error) {
	if err := pyc.MkdirAll(filepath.Dir(path)); err != nil {
		return 0, err
	}
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(pyc.DumpsUnicode(r.ToObject()))
		b.WriteByte('\n')
	}
	if err := pyc.WriteText(path, b.String()); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// LoadTraces reads a normalized traces.jsonl.
func LoadTraces(path string) ([]*Trace, error) {
	lines, err := ReadJSONL(path)
	if err != nil {
		return nil, err
	}
	out := make([]*Trace, 0, len(lines))
	for _, l := range lines {
		t, err := TraceFrom(l.Val, fmt.Sprintf("%s:%d", path, l.N))
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// LoadCases reads cases.jsonl and rejects duplicate ids.
func LoadCases(path string) ([]*Case, error) {
	lines, err := ReadJSONL(path)
	if err != nil {
		return nil, err
	}
	out := make([]*Case, 0, len(lines))
	for _, l := range lines {
		c, err := CaseFrom(l.Val, fmt.Sprintf("%s:%d", path, l.N))
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	seen := map[string]bool{}
	for _, c := range out {
		if seen[c.ID] {
			return nil, errf("%s: duplicate case id '%s'", path, c.ID)
		}
		seen[c.ID] = true
	}
	return out, nil
}
