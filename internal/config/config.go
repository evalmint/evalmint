// Package config loads evalmint.toml. Unknown keys are errors, so a typo cannot silently
// switch a gate rule off. Tables keep their document order, as Python's tomllib does,
// because the gate reports per-category floors in that order.
package config

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/smartywak/evalmint/internal/pyc"
)

// Error is a configuration error (Python's ConfigError).
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errf(format string, a ...any) *Error { return &Error{Msg: fmt.Sprintf(format, a...)} }

type section struct {
	name    string
	allowed []string // nil means free-form
}

// schema keeps the Python dict order, which decides which error is reported first.
var schema = []section{
	{"gate.absolute", []string{"min_pass_rate", "max_p95_latency_ms", "max_mean_cost_usd"}},
	{"gate.relative", []string{"max_pass_rate_drop_pp", "max_category_cases_lost", "max_newly_failing",
		"max_cost_increase_pct", "max_p95_latency_increase_pct"}},
	{"gate.floors", nil},
	{"gate.critical", []string{"tag"}},
	{"gate.grader", []string{"min_agreement", "min_kappa"}},
	{"redact", []string{"hook", "on_import"}},
	{"switch", []string{"min_savings_pct", "min_speedup_pct", "wait_gap_pp"}},
	{"run", []string{"timeout_s", "only_approved"}},
}

var top = []string{"gate", "project", "redact", "run", "switch"}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func sortedCopy(list []string) []string {
	out := append([]string(nil), list...)
	sort.Strings(out)
	return out
}

// Validate checks section and key names and the floor values.
func Validate(cfg *pyc.Object) error {
	for _, k := range cfg.Keys() {
		if !contains(top, k) {
			return errf("unknown section [%s]; known: %s", k, strings.Join(top, ", "))
		}
	}
	if gate := cfg.Obj("gate"); gate != nil {
		for _, k := range gate.Keys() {
			found := false
			for _, s := range schema {
				if s.name == "gate."+k {
					found = true
				}
			}
			if !found {
				return errf("unknown section [gate.%s]", k)
			}
		}
	}
	for _, s := range schema {
		var node any = cfg
		for _, part := range strings.Split(s.name, ".") {
			if o, ok := node.(*pyc.Object); ok {
				node = o.GetOr(part, pyc.NewObject())
			} else {
				node = pyc.NewObject()
			}
		}
		obj, ok := node.(*pyc.Object)
		if !ok {
			return errf("[%s] must be a table", s.name)
		}
		if s.name == "gate.floors" {
			for _, cat := range obj.Keys() {
				v, _ := obj.Get(cat)
				_, isBool := v.(bool)
				f, isNum := pyc.Number(v)
				if !(isNum || isBool) || !(f >= 0 && f <= 1) {
					return errf("[gate.floors] %s must be a pass rate between 0 and 1", cat)
				}
			}
			continue
		}
		for _, key := range obj.Keys() {
			if s.allowed != nil && !contains(s.allowed, key) {
				return errf("unknown key '%s' in [%s]; known: %s", key, s.name, strings.Join(sortedCopy(s.allowed), ", "))
			}
		}
	}
	return nil
}

// Load reads and validates a config file. An empty path means no config.
func Load(path string) (*pyc.Object, error) {
	if path == "" {
		return pyc.NewObject(), nil
	}
	p := pyc.Path(path)
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errf("config file %s not found", p)
		}
		return nil, &pyc.FileError{Err: err, Name: path}
	}
	cfg, err := Parse(string(b))
	if err != nil {
		return nil, errf("%s: %v", p, err)
	}
	if err := Validate(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Parse decodes TOML text into ordered objects.
func Parse(text string) (*pyc.Object, error) {
	raw := map[string]any{}
	md, err := toml.Decode(text, &raw)
	if err != nil {
		return nil, err
	}
	root := pyc.NewObject()
	for _, key := range md.Keys() {
		node := root
		var cur any = raw
		for i, part := range key {
			m, ok := cur.(map[string]any)
			if !ok {
				break
			}
			cur = m[part]
			if sub, isTable := cur.(map[string]any); isTable {
				child := node.Obj(part)
				if child == nil {
					child = pyc.NewObject()
					node.Set(part, child)
				}
				node = child
				_ = sub
				continue
			}
			if i == len(key)-1 {
				node.Set(part, convert(cur))
			}
			break
		}
	}
	fill(root, raw)
	return root, nil
}

// fill adds anything md.Keys() did not list (defensive; values keep sorted order).
func fill(o *pyc.Object, m map[string]any) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if sub, ok := m[k].(map[string]any); ok {
			child := o.Obj(k)
			if child == nil {
				child = pyc.NewObject()
				o.Set(k, child)
			}
			fill(child, sub)
		} else if !o.Has(k) {
			o.Set(k, convert(m[k]))
		}
	}
}

func convert(v any) any {
	switch x := v.(type) {
	case map[string]any:
		o := pyc.NewObject()
		fill(o, x)
		return o
	case []map[string]any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = convert(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = convert(e)
		}
		return out
	case time.Time:
		return x.Format(time.RFC3339Nano)
	}
	return v
}
