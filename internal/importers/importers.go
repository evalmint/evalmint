// Package importers turns trace exports into normalized Trace records behind one
// interface. Each importer reports bad entries with their location instead of failing
// the whole file. Week 2 adds otel, langfuse and langsmith.
package importers

import (
	"fmt"
	"sort"
	"strings"

	"github.com/smartywak/evalmint/internal/pyc"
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

// Registry returns every importer by name.
func Registry() map[string]Importer {
	out := map[string]Importer{}
	for _, i := range []Importer{JSONL{}} {
		out[i.Name()] = i
	}
	return out
}

// Names returns the sorted importer names.
func Names() []string {
	var names []string
	for n := range Registry() {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Get returns the importer for name.
func Get(name string) (Importer, error) {
	reg := Registry()
	i, ok := reg[name]
	if !ok {
		return nil, fmt.Errorf("unknown trace format '%s'; available: %s", name, strings.Join(Names(), ", "))
	}
	return i, nil
}

type alias struct {
	canon string
	keys  []string
}

// aliases and toolAliases keep the Python dict order, which decides the output key order.
var aliases = []alias{
	{"input", []string{"input", "prompt", "question", "user_input", "query"}},
	{"output", []string{"output", "response", "answer", "completion", "final_output"}},
	{"tool_calls", []string{"tool_calls", "tools", "tool_use", "steps"}},
	{"id", []string{"id", "trace_id", "run_id"}},
	{"latency_ms", []string{"latency_ms", "duration_ms"}},
	{"timestamp", []string{"timestamp", "ts", "created_at", "start_time"}},
}

var toolAliases = []alias{
	{"name", []string{"name", "tool", "tool_name"}},
	{"arguments", []string{"arguments", "args", "input", "parameters"}},
	{"result", []string{"result", "output", "observation", "content"}},
}

func pick(d *pyc.Object, keys []string) any {
	for _, k := range keys {
		if v, ok := d.Get(k); ok && v != nil {
			return v
		}
	}
	return nil
}

func lastUser(messages []any) (string, bool) {
	for i := len(messages) - 1; i >= 0; i-- {
		m, ok := messages[i].(*pyc.Object)
		if !ok {
			continue
		}
		if role, _ := m.GetOr("role", nil).(string); role != "user" {
			continue
		}
		if s, ok := m.GetOr("content", nil).(string); ok {
			return s, true
		}
	}
	return "", false
}

// Normalize maps alias fields onto the canonical Trace fields.
func Normalize(raw *pyc.Object) *pyc.Object {
	all := map[string]bool{}
	for _, a := range aliases {
		for _, k := range a.keys {
			all[k] = true
		}
	}
	out := pyc.NewObject()
	for _, k := range raw.Keys() {
		if !all[k] {
			v, _ := raw.Get(k)
			out.Set(k, v)
		}
	}
	for _, a := range aliases {
		if v := pick(raw, a.keys); v != nil {
			out.Set(a.canon, v)
		}
	}
	if !out.Has("input") {
		if msgs, ok := raw.GetOr("messages", nil).([]any); ok {
			if u, ok := lastUser(msgs); ok {
				out.Set("input", u)
			}
		}
	}
	if !out.Has("latency_ms") {
		if s := raw.GetOr("latency_s", nil); pyc.IsNumber(s) || isBool(s) {
			out.Set("latency_ms", scale1000(s))
		}
	}
	var calls []any
	callsV := out.GetOr("tool_calls", nil)
	if pyc.Truthy(callsV) {
		list, _ := pyc.List(callsV)
		for _, c := range list {
			co, ok := c.(*pyc.Object)
			if !ok {
				calls = append(calls, c)
				continue
			}
			nc := pyc.NewObject()
			for _, a := range toolAliases {
				nc.Set(a.canon, pick(co, a.keys))
			}
			if s, ok := nc.GetOr("arguments", nil).(string); ok {
				if v, err := pyc.Loads(s); err == nil {
					nc.Set("arguments", v)
				} else {
					nc.Set("arguments", pyc.NewObject("_raw", s))
				}
			}
			nc.Set("error", pyc.Truthy(co.GetOr("error", nil)) || pyc.Truthy(co.GetOr("is_error", nil)))
			calls = append(calls, nc)
		}
	}
	if len(calls) > 0 {
		out.Set("tool_calls", calls)
	}
	return out
}

func isBool(v any) bool { _, ok := v.(bool); return ok }

// scale1000 is Python's `x * 1000` for an int, float or bool.
func scale1000(v any) any {
	if b, ok := v.(bool); ok {
		if b {
			return int64(1000)
		}
		return int64(0)
	}
	if s, ok := pyc.IntString(v); ok {
		var n int64
		fmt.Sscan(s, &n)
		return n * 1000
	}
	return pyc.F(v) * 1000
}

// JSONL imports one agent run per line, accepting the canonical fields plus common aliases.
type JSONL struct{}

// Name is the format name.
func (JSONL) Name() string { return "jsonl" }

// Load reads path. Only an unreadable file is an error; bad lines go to Result.Errors.
func (j JSONL) Load(path string) (*Result, error) {
	text, err := pyc.ReadText(path)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	seen := map[string]bool{}
	shown := pyc.Path(path)
	for i, line := range pyc.Lines(text) {
		if pyc.Strip(line) == "" {
			continue
		}
		where := fmt.Sprintf("%s:%d", shown, i+1)
		raw, err := pyc.Loads(line)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: invalid JSON (%s)", where, err.(*pyc.JSONError).Msg))
			continue
		}
		obj, ok := raw.(*pyc.Object)
		if !ok {
			res.Errors = append(res.Errors, where+": each line must be a JSON object")
			continue
		}
		t, err := schema.TraceFrom(Normalize(obj), where)
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			continue
		}
		if seen[t.ID] {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: duplicate trace id '%s'", where, t.ID))
			continue
		}
		seen[t.ID] = true
		t.Source = j.Name()
		res.Traces = append(res.Traces, t)
	}
	return res, nil
}
