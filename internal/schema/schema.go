// Package schema holds the normalized records: Trace (a production agent run), Case
// (a test) and RunRecord (a scored result), plus JSONL read and write.
//
// Records are plain structs read with encoding/json; each has a short Validate method
// for the rules a struct tag cannot express. Field order in the structs is the key order
// in the files.
package schema

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// Error is a schema validation error.
type Error struct {
	Msg string
	Err error
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Err }

func errf(format string, a ...any) *Error {
	err := fmt.Errorf(format, a...)
	return &Error{Msg: err.Error(), Err: errors.Unwrap(err)}
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// ToolCall is one tool call inside a trace or an agent reply.
type ToolCall struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	Result    *string        `json:"result"`
	Error     bool           `json:"error"`
}

// UnmarshalJSON accepts a result of any JSON type; a non-string result is kept as its
// JSON text.
func (t *ToolCall) UnmarshalJSON(b []byte) error {
	type plain ToolCall
	var aux struct {
		plain
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	*t = ToolCall(aux.plain)
	t.Result = nil
	if len(aux.Result) == 0 || string(aux.Result) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(aux.Result, &s) != nil {
		s = string(aux.Result)
	}
	t.Result = &s
	return nil
}

func validateCalls(calls []ToolCall, where string) error {
	for i := range calls {
		if blank(calls[i].Name) {
			return errf("%s.tool_calls[%d]: 'name' must be a non-empty string", where, i)
		}
		if calls[i].Arguments == nil {
			calls[i].Arguments = map[string]any{}
		}
	}
	return nil
}

// Trace is one production agent run.
type Trace struct {
	ID           string           `json:"id"`
	Input        string           `json:"input"`
	Output       string           `json:"output"`
	ToolCalls    []ToolCall       `json:"tool_calls"`
	Messages     []map[string]any `json:"messages"`
	Model        string           `json:"model,omitempty"`
	Timestamp    string           `json:"timestamp,omitempty"`
	LatencyMs    *float64         `json:"latency_ms"`
	CostUSD      *float64         `json:"cost_usd"`
	InputTokens  *int             `json:"input_tokens"`
	OutputTokens *int             `json:"output_tokens"`
	Metadata     map[string]any   `json:"metadata"`
	Source       string           `json:"source"`
}

// Validate checks the required fields and fills in empty lists and maps.
func (t *Trace) Validate(where string) error {
	if blank(t.ID) {
		return errf("%s: 'id' must be a non-empty string", where)
	}
	if blank(t.Input) {
		return errf("%s: 'input' must be a non-empty string", where)
	}
	if t.ToolCalls == nil {
		t.ToolCalls = []ToolCall{}
	}
	if t.Messages == nil {
		t.Messages = []map[string]any{}
	}
	if t.Metadata == nil {
		t.Metadata = map[string]any{}
	}
	if t.Source == "" {
		t.Source = "unknown"
	}
	return validateCalls(t.ToolCalls, where)
}

// ToolFixture is one recorded tool call a replaying agent answers from: when the agent
// calls Name with exactly Args, it gets Result instead of running the tool.
type ToolFixture struct {
	Name   string         `json:"name"`
	Args   map[string]any `json:"args"`
	Result *string        `json:"result"`
}

// Fixtures turns recorded tool calls into fixtures.
func Fixtures(calls []ToolCall) []ToolFixture {
	out := []ToolFixture{}
	for _, c := range calls {
		out = append(out, ToolFixture{Name: c.Name, Args: c.Arguments, Result: c.Result})
	}
	return out
}

// Matches reports whether call has the fixture's name and exactly its arguments.
func (f ToolFixture) Matches(call ToolCall) bool {
	if f.Name != call.Name || len(f.Args) != len(call.Arguments) {
		return false
	}
	return len(f.Args) == 0 || reflect.DeepEqual(f.Args, call.Arguments)
}

// OffTrace reports whether any call has no matching fixture.
func OffTrace(fixtures []ToolFixture, calls []ToolCall) bool {
	for _, c := range calls {
		if !slices.ContainsFunc(fixtures, func(f ToolFixture) bool { return f.Matches(c) }) {
			return true
		}
	}
	return false
}

// Check is one check spec: {"type": "contains", "value": "x"}. Parameters depend on the type.
type Check map[string]any

// Type is the check type, or "" when missing.
func (c Check) Type() string {
	s, _ := c["type"].(string)
	return s
}

// Case is one test.
type Case struct {
	ID              string        `json:"id"`
	Input           string        `json:"input"`
	Category        string        `json:"category"`
	Checks          []Check       `json:"checks"`
	Rubric          string        `json:"rubric,omitempty"`
	ReferenceOutput string        `json:"reference_output,omitempty"`
	SourceTraceIDs  []string      `json:"source_trace_ids"`
	ToolFixtures    []ToolFixture `json:"tool_fixtures,omitempty"`
	Tags            []string      `json:"tags"`
	Status          string        `json:"status"`
	Label           string        `json:"label,omitempty"`
}

// Validate checks the required fields and fills in defaults.
func (c *Case) Validate(where string) error {
	if err := c.check(where); err != nil {
		return err
	}
	if c.Category == "" {
		c.Category = "general"
	}
	if c.Status == "" {
		c.Status = "draft"
	}
	if c.SourceTraceIDs == nil {
		c.SourceTraceIDs = []string{}
	}
	if c.Tags == nil {
		c.Tags = []string{}
	}
	return nil
}

func (c *Case) check(where string) error {
	switch {
	case blank(c.ID):
		return errf("%s: 'id' must be a non-empty string", where)
	case blank(c.Input):
		return errf("%s: 'input' must be a non-empty string", where)
	case len(c.Checks) == 0 && c.Rubric == "":
		return errf("%s: a case needs at least one check or a rubric", where)
	case c.Status != "" && c.Status != "draft" && c.Status != "approved":
		return errf("%s: 'status' must be draft or approved", where)
	case c.Label != "" && c.Label != "pass" && c.Label != "fail":
		return errf("%s: 'label' must be pass, fail or null", where)
	}
	for _, ch := range c.Checks {
		if ch.Type() == "" {
			return errf("%s: every check needs a string 'type'", where)
		}
	}
	return nil
}

// HasTag reports whether the case carries tag.
func (c *Case) HasTag(tag string) bool { return slices.Contains(c.Tags, tag) }

// CheckResult is the outcome of one check.
type CheckResult struct {
	Check  string `json:"check"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// Verdict is the LLM grader's verdict: "pass", "fail" or "error".
type Verdict struct {
	Verdict string  `json:"verdict"`
	Reason  string  `json:"reason"`
	CostUSD float64 `json:"cost_usd"`
	Model   string  `json:"model"`
}

// RunRecord is one scored result. FailedBy is "error", "checks", "grader" or "".
type RunRecord struct {
	CaseID    string        `json:"case_id"`
	Category  string        `json:"category"`
	Passed    bool          `json:"passed"`
	Output    string        `json:"output"`
	ToolCalls []ToolCall    `json:"tool_calls"`
	Checks    []CheckResult `json:"checks"`
	Grader    *Verdict      `json:"grader,omitempty"`
	LatencyMs *float64      `json:"latency_ms"`
	CostUSD   *float64      `json:"cost_usd"`
	Error     string        `json:"error,omitempty"`
	Tags      []string      `json:"tags"`
	FailedBy  string        `json:"failed_by,omitempty"`
	Skipped   bool          `json:"skipped"`
	OffTrace  bool          `json:"off_trace,omitempty"`
}

// HasTag reports whether the record carries tag.
func (r *RunRecord) HasTag(tag string) bool { return slices.Contains(r.Tags, tag) }

// ReadLines reads a text file and calls fn for every non-blank line with its 1-based
// number. Lines are split on "\n" only.
func ReadLines(path string, fn func(n int, line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, readErr := r.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		if len(line) > 0 {
			line = bytes.TrimSuffix(line, []byte("\n"))
			line = bytes.TrimSuffix(line, []byte("\r"))
			if len(bytes.TrimSpace(line)) > 0 {
				if err := fn(n, line); err != nil {
					return err
				}
			}
		}
		if readErr == io.EOF {
			return nil
		}
	}
}

// Marshal is json.Marshal without HTML escaping, so "<id>" stays readable.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// WriteJSONL writes one JSON object per line, creating the parent directory. It
// writes a temp file in the same directory and renames it into place, so a failed
// or interrupted write leaves any existing file untouched (no truncated output).
func WriteJSONL[T any](path string, rows []T) (n int, err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	f, err := os.CreateTemp(dir, ".jsonl-*.tmp")
	if err != nil {
		return 0, err
	}
	tmp := f.Name()
	// ponytail: remove the temp file on any error path; after a successful rename
	// err is nil so this is a no-op and tmp no longer exists at its old name.
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0o644); err != nil {
		return 0, err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, r := range rows {
		if err = enc.Encode(r); err != nil {
			return 0, err
		}
	}
	if err = w.Flush(); err != nil {
		return 0, err
	}
	if err = f.Close(); err != nil {
		return 0, err
	}
	err = os.Rename(tmp, path)
	return len(rows), err
}

// Validator is a record with a Validate method.
type Validator[T any] interface {
	*T
	Validate(where string) error
}

// Parse decodes one JSON record and validates it. where prefixes error messages.
func Parse[T any, P Validator[T]](data []byte, where string) (*T, error) {
	row := new(T)
	if err := json.Unmarshal(data, row); err != nil {
		return nil, errf("%s: invalid JSON (%w)", where, err)
	}
	return row, P(row).Validate(where)
}

// load reads a JSONL file of T, validating each row.
func load[T any, P Validator[T]](path string) ([]*T, error) {
	var out []*T
	err := ReadLines(path, func(n int, line []byte) error {
		row, err := Parse[T, P](line, fmt.Sprintf("%s:%d", path, n))
		out = append(out, row)
		return err
	})
	return out, err
}

// LoadTraces reads a normalized traces.jsonl.
func LoadTraces(path string) ([]*Trace, error) { return load[Trace](path) }

// LoadCases reads cases.jsonl and rejects duplicate ids.
func LoadCases(path string) ([]*Case, error) {
	cases, err := load[Case](path)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if seen[c.ID] {
			return nil, errf("%s: duplicate case id '%s'", path, c.ID)
		}
		seen[c.ID] = true
	}
	return cases, nil
}
