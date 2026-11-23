// Package importers turns trace exports into normalized Trace records behind one
// interface. Each importer reports bad entries with their location instead of failing
// the whole file. Later: otel, langfuse and langsmith.
package importers

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/smartywak/evalmint/internal/schema"
)

// Result holds the traces that imported cleanly and one message per bad entry.
type Result struct {
	Traces []*schema.Trace
	Errors []string
}

// Importer loads one source format.
type Importer interface {
	Name() string
	Load(path string) (*Result, error)
}

var registry = map[string]Importer{"jsonl": JSONL{}}

// Names returns the sorted importer names.
func Names() []string {
	var names []string
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Get returns the importer for name.
func Get(name string) (Importer, error) {
	i, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unknown trace format '%s'; available: %s", name, strings.Join(Names(), ", "))
	}
	return i, nil
}

// traceAliases and toolAliases map an alias to its canonical field. A canonical field
// that is present always wins over its aliases.
var traceAliases = map[string]string{
	"prompt": "input", "question": "input", "user_input": "input", "query": "input",
	"response": "output", "answer": "output", "completion": "output", "final_output": "output",
	"tools": "tool_calls", "tool_use": "tool_calls", "steps": "tool_calls",
	"trace_id": "id", "run_id": "id",
	"duration_ms": "latency_ms",
	"ts":          "timestamp", "created_at": "timestamp", "start_time": "timestamp",
}

var toolAliases = map[string]string{
	"tool": "name", "tool_name": "name",
	"args": "arguments", "input": "arguments", "parameters": "arguments",
	"output": "result", "observation": "result", "content": "result",
	"is_error": "error",
}

// rename returns raw with aliases renamed to their canonical field. Aliases are applied
// in sorted order, so the first alias alphabetically wins when several are present.
func rename(raw map[string]any, aliases map[string]string) map[string]any {
	out := map[string]any{}
	keys := make([]string, 0, len(raw))
	for k, v := range raw {
		if _, isAlias := aliases[k]; !isAlias && v != nil {
			out[k] = v
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		canon, isAlias := aliases[k]
		if _, taken := out[canon]; isAlias && !taken && raw[k] != nil {
			out[canon] = raw[k]
		}
	}
	return out
}

func lastUser(messages any) (string, bool) {
	list, _ := messages.([]any)
	for i := len(list) - 1; i >= 0; i-- {
		m, _ := list[i].(map[string]any)
		if s, ok := m["content"].(string); ok && m["role"] == "user" {
			return s, true
		}
	}
	return "", false
}

func normalizeTool(c any) any {
	raw, ok := c.(map[string]any)
	if !ok {
		return c
	}
	t := rename(raw, toolAliases)
	if s, ok := t["arguments"].(string); ok {
		var args map[string]any
		if json.Unmarshal([]byte(s), &args) != nil {
			args = map[string]any{"_raw": s}
		}
		t["arguments"] = args
	}
	t["error"] = t["error"] != nil && t["error"] != false
	return t
}

// Normalize maps alias fields onto the canonical Trace fields.
func Normalize(raw map[string]any) map[string]any {
	t := rename(raw, traceAliases)
	if id, ok := t["id"].(float64); ok {
		t["id"] = fmt.Sprint(id)
	}
	if u, ok := lastUser(t["messages"]); ok && t["input"] == nil {
		t["input"] = u
	}
	if s, ok := t["latency_s"].(float64); ok && t["latency_ms"] == nil {
		t["latency_ms"] = s * 1000
	}
	if calls, ok := t["tool_calls"].([]any); ok {
		for i, c := range calls {
			calls[i] = normalizeTool(c)
		}
	}
	return t
}

// JSONL imports one agent run per line, accepting the canonical fields plus common aliases.
type JSONL struct{}

// Name is the format name.
func (JSONL) Name() string { return "jsonl" }

func parseLine(line []byte, where string) (*schema.Trace, error) {
	var raw any
	if err := json.Unmarshal(line, &raw); err != nil {
		return nil, fmt.Errorf("%s: invalid JSON (%v)", where, err)
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: each line must be a JSON object", where)
	}
	b, err := json.Marshal(Normalize(obj))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", where, err)
	}
	return schema.Parse[schema.Trace](b, where)
}

// Load reads path. Only an unreadable file is an error; bad lines go to Result.Errors.
func (j JSONL) Load(path string) (*Result, error) {
	res := &Result{}
	seen := map[string]bool{}
	err := schema.ReadLines(path, func(n int, line []byte) error {
		where := fmt.Sprintf("%s:%d", path, n)
		t, err := parseLine(line, where)
		switch {
		case err != nil:
			res.Errors = append(res.Errors, err.Error())
		case seen[t.ID]:
			res.Errors = append(res.Errors, fmt.Sprintf("%s: duplicate trace id '%s'", where, t.ID))
		default:
			seen[t.ID] = true
			t.Source = j.Name()
			res.Traces = append(res.Traces, t)
		}
		return nil
	})
	return res, err
}
