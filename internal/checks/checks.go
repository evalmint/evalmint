// Package checks holds the deterministic checks. They run first, cost nothing and decide
// most cases.
//
// A check spec is an object like {"type": "tool_called", "name": "lookup_booking"}. Each
// check returns a Result. A case passes the deterministic stage only if every check
// passes. Unknown check types are an error, never a silent pass.
package checks

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/evalmint/evalmint/internal/schema"
)

// DefaultRefusal are the refusal patterns used when a check gives none.
var DefaultRefusal = []string{
	`\bI can(?:'|no)?t\b`, `\bI'm (?:not able|unable)\b`, `\bI am (?:not able|unable)\b`,
	`\bI won't\b`, `\bnot (?:allowed|permitted) to\b`, `\bI'm sorry, but\b`,
}

var defaultRefusalRE = mustCompileAll(DefaultRefusal)

func mustCompileAll(pats []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(pats))
	for i, p := range pats {
		out[i] = regexp.MustCompile("(?i)" + p)
	}
	return out
}

// Observation is what the agent did for one case: the thing checks look at.
type Observation struct {
	Output    string
	ToolCalls []schema.ToolCall
	LatencyMs *float64
	CostUSD   *float64
}

// Result is the outcome of one check.
type Result = schema.CheckResult

// Func runs one check.
type Func func(spec schema.Check, obs Observation) (Result, error)

// RegexError is an invalid pattern.
type RegexError struct{ Err error }

func (e *RegexError) Error() string { return "invalid regex (" + e.Err.Error() + ")" }
func (e *RegexError) Unwrap() error { return e.Err }

// Registry maps check type to its function.
var Registry = map[string]Func{
	"contains":        containsCheck(false),
	"not_contains":    containsCheck(true),
	"regex":           regexCheck,
	"not_regex":       notRegexCheck,
	"equals":          equalsCheck,
	"tool_called":     toolCalled,
	"tool_not_called": toolNotCalled,
	"tool_order":      toolOrder,
	"max_tool_calls":  maxToolCalls,
	"number":          numberCheck,
	"json_valid":      jsonValid,
	"json_keys":       jsonKeys,
	"max_length":      maxLength,
	"refusal":         refusalCheck(true),
	"no_refusal":      refusalCheck(false),
	"max_latency_ms":  maxLatency,
	"max_cost_usd":    maxCost,
}

// Names returns the registered check types, sorted.
func Names() []string {
	return slices.Sorted(maps.Keys(Registry))
}

// Parameter accessors. A missing parameter is "needs parameter 'x'"; the caller adds
// the check name.

func need(spec schema.Check, key string) (any, error) {
	v, ok := spec[key]
	if !ok {
		return nil, fmt.Errorf("needs parameter '%s'", key)
	}
	return v, nil
}

// text returns a parameter as text; a number is written in its shortest form.
func text(spec schema.Check, key string) (string, error) {
	v, err := need(spec, key)
	if s, ok := v.(string); ok || err != nil {
		return s, err
	}
	return fmt.Sprint(v), nil
}

func number(spec schema.Check, key string, def *float64) (float64, error) {
	v, ok := spec[key]
	if !ok && def != nil {
		return *def, nil
	}
	if !ok {
		return 0, fmt.Errorf("needs parameter '%s'", key)
	}
	f, isNum := v.(float64)
	if !isNum {
		return 0, fmt.Errorf("parameter '%s' must be a number", key)
	}
	return f, nil
}

func strList(spec schema.Check, key string, required bool) ([]string, error) {
	v, ok := spec[key]
	if !ok && !required {
		return nil, nil
	}
	if !ok {
		return nil, fmt.Errorf("needs parameter '%s'", key)
	}
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, e := range list {
		s, isStr := e.(string)
		if !isStr {
			return nil, fmt.Errorf("parameter '%s' must be a list of strings", key)
		}
		out[i] = s
	}
	return out, nil
}

func label(spec schema.Check, def string) string {
	if l, ok := spec["label"].(string); ok && l != "" {
		return l
	}
	return def
}

func fmtNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func toolNames(obs Observation) []string {
	out := []string{}
	for _, c := range obs.ToolCalls {
		out = append(out, c.Name)
	}
	return out
}

// valuesMatch compares argument values: strings ignore case and surrounding space, and
// everything else must be equal with the same JSON type (true never equals 1).
func valuesMatch(want, got any) bool {
	ws, wIsStr := want.(string)
	gs, gIsStr := got.(string)
	if wIsStr && gIsStr {
		return strings.EqualFold(strings.TrimSpace(ws), strings.TrimSpace(gs))
	}
	return reflect.DeepEqual(want, got)
}

func argsMatch(want, got map[string]any) bool {
	for k, wv := range want {
		gv, ok := got[k]
		if !ok || !valuesMatch(wv, gv) {
			return false
		}
	}
	return true
}

func compile(p string) (*regexp.Regexp, error) {
	re, err := regexp.Compile("(?i)" + p)
	if err != nil {
		return nil, &RegexError{err}
	}
	return re, nil
}

func containsCheck(negate bool) Func {
	return func(spec schema.Check, obs Observation) (Result, error) {
		v, err := text(spec, "value")
		if err != nil {
			return Result{}, err
		}
		var found bool
		if cs, _ := spec["case_sensitive"].(bool); cs {
			found = strings.Contains(obs.Output, v)
		} else {
			found = strings.Contains(strings.ToLower(obs.Output), strings.ToLower(v))
		}
		if negate {
			return Result{Check: label(spec, fmt.Sprintf("not contains '%s'", v)), Passed: !found}, nil
		}
		return Result{Check: label(spec, fmt.Sprintf("contains '%s'", v)), Passed: found}, nil
	}
}

func pattern(spec schema.Check) (string, *regexp.Regexp, error) {
	p, err := text(spec, "pattern")
	if err != nil {
		return "", nil, err
	}
	re, err := compile(p)
	return p, re, err
}

func regexCheck(spec schema.Check, obs Observation) (Result, error) {
	p, re, err := pattern(spec)
	if err != nil {
		return Result{}, err
	}
	return Result{Check: label(spec, "regex /"+p+"/"), Passed: re.MatchString(obs.Output)}, nil
}

func notRegexCheck(spec schema.Check, obs Observation) (Result, error) {
	p, re, err := pattern(spec)
	if err != nil {
		return Result{}, err
	}
	loc := re.FindStringIndex(obs.Output)
	detail := ""
	if loc != nil {
		detail = fmt.Sprintf("matched '%s'", obs.Output[loc[0]:loc[1]])
	}
	return Result{Check: label(spec, "not regex /"+p+"/"), Passed: loc == nil, Detail: detail}, nil
}

func equalsCheck(spec schema.Check, obs Observation) (Result, error) {
	v, err := text(spec, "value")
	if err != nil {
		return Result{}, err
	}
	ok := strings.TrimSpace(obs.Output) == strings.TrimSpace(v)
	detail := ""
	if !ok {
		detail = fmt.Sprintf("got %q", truncate(obs.Output, 80))
	}
	return Result{Check: label(spec, "equals"), Passed: ok, Detail: detail}, nil
}

func jsonText(v any) string {
	b, err := schema.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func toolCalled(spec schema.Check, obs Observation) (Result, error) {
	name, err := text(spec, "name")
	if err != nil {
		return Result{}, err
	}
	want, isMap := spec["args"].(map[string]any)
	if a, ok := spec["args"]; ok && a != nil && !isMap {
		return Result{}, errors.New("parameter 'args' must be an object")
	}
	var calledWith []map[string]any
	for _, c := range obs.ToolCalls {
		if c.Name != name {
			continue
		}
		if argsMatch(want, c.Arguments) {
			return Result{Check: label(spec, toolCalledText(name, want)), Passed: true}, nil
		}
		calledWith = append(calledWith, c.Arguments)
	}
	detail := fmt.Sprintf("tools used: %v", toolNames(obs))
	if len(calledWith) > 0 {
		detail = "called with " + jsonText(calledWith[:min(3, len(calledWith))])
	}
	return Result{Check: label(spec, toolCalledText(name, want)), Detail: detail}, nil
}

func toolCalledText(name string, want map[string]any) string {
	if len(want) == 0 {
		return "tool_called " + name
	}
	return "tool_called " + name + " " + jsonText(want)
}

func toolNotCalled(spec schema.Check, obs Observation) (Result, error) {
	name, err := text(spec, "name")
	if err != nil {
		return Result{}, err
	}
	n := 0
	for _, u := range toolNames(obs) {
		if u == name {
			n++
		}
	}
	detail := ""
	if n > 0 {
		detail = fmt.Sprintf("called %d time(s)", n)
	}
	return Result{Check: label(spec, "tool_not_called "+name), Passed: n == 0, Detail: detail}, nil
}

func toolOrder(spec schema.Check, obs Observation) (Result, error) {
	names, err := strList(spec, "names", true)
	if err != nil {
		return Result{}, err
	}
	used := toolNames(obs)
	i := 0
	for _, u := range used {
		if i < len(names) && u == names[i] {
			i++
		}
	}
	ok := i == len(names)
	detail := ""
	if !ok {
		detail = fmt.Sprintf("tools used: %v", used)
	}
	return Result{Check: label(spec, "tool_order "+strings.Join(names, " > ")), Passed: ok, Detail: detail}, nil
}

func maxToolCalls(spec schema.Check, obs Observation) (Result, error) {
	m, err := number(spec, "max", nil)
	if err != nil {
		return Result{}, err
	}
	n := len(obs.ToolCalls)
	return Result{Check: label(spec, "max_tool_calls "+fmtNum(m)), Passed: float64(n) <= m, Detail: fmt.Sprintf("%d calls", n)}, nil
}

// numberRE finds a number followed by a non-word character or the end. The group is the
// number; RE2 has no lookarounds, so NumbersIn checks the character before by hand.
var numberRE = regexp.MustCompile(`(-?[0-9][0-9,]*(?:\.[0-9]+)?)(?:[^\pL\pN_]|$)`)

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

// NumbersIn returns every standalone number in text: not part of a word, an id such as
// BK-1042, or a version such as v2.0. Thousands separators are ignored.
func NumbersIn(text string) []float64 {
	out := []float64{}
	for pos := 0; pos < len(text); {
		m := numberRE.FindStringSubmatchIndex(text[pos:])
		if m == nil {
			break
		}
		start, end := pos+m[2], pos+m[3]
		prev, _ := utf8.DecodeLastRuneInString(text[:start])
		if start > 0 && (isWord(prev) || prev == '.' || prev == '-') {
			pos = start + 1
			continue
		}
		if f, err := strconv.ParseFloat(strings.ReplaceAll(text[start:end], ",", ""), 64); err == nil {
			out = append(out, f)
		}
		pos = end
	}
	return out
}

var defaultTol = 0.01

func numberCheck(spec schema.Check, obs Observation) (Result, error) {
	v, err := number(spec, "value", nil)
	if err != nil {
		return Result{}, err
	}
	tol, err := number(spec, "tol", &defaultTol)
	if err != nil {
		return Result{}, err
	}
	nums := NumbersIn(obs.Output)
	for _, x := range nums {
		if math.Abs(x-v) <= tol+1e-9 {
			return Result{Check: label(spec, "number "+fmtNum(v)), Passed: true}, nil
		}
	}
	detail := fmt.Sprintf("numbers in output: %v", nums[:min(8, len(nums))])
	return Result{Check: label(spec, "number "+fmtNum(v)), Detail: detail}, nil
}

// ParseJSON parses text as JSON after dropping surrounding space and a ``` or ```json fence.
func ParseJSON(text string) (any, error) {
	t := strings.TrimSpace(text)
	if rest, ok := strings.CutPrefix(t, "```"); ok {
		rest = strings.TrimPrefix(rest, "json")
		t = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "```"))
	}
	var v any
	err := json.Unmarshal([]byte(t), &v)
	return v, err
}

func jsonValid(spec schema.Check, obs Observation) (Result, error) {
	if _, err := ParseJSON(obs.Output); err != nil {
		return Result{Check: label(spec, "json_valid"), Detail: err.Error()}, nil
	}
	return Result{Check: label(spec, "json_valid"), Passed: true}, nil
}

func jsonKeys(spec schema.Check, obs Observation) (Result, error) {
	keys, err := strList(spec, "keys", true)
	if err != nil {
		return Result{}, err
	}
	lbl := label(spec, fmt.Sprintf("json_keys %v", keys))
	data, err := ParseJSON(obs.Output)
	if err != nil {
		return Result{Check: lbl, Detail: "not JSON: " + err.Error()}, nil
	}
	obj, ok := data.(map[string]any)
	if !ok {
		return Result{Check: lbl, Detail: "not a JSON object"}, nil
	}
	var missing []string
	for _, k := range keys {
		if _, ok := obj[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return Result{Check: lbl, Detail: fmt.Sprintf("missing %v", missing)}, nil
	}
	return Result{Check: lbl, Passed: true}, nil
}

func maxLength(spec schema.Check, obs Observation) (Result, error) {
	m, err := number(spec, "chars", nil)
	if err != nil {
		return Result{}, err
	}
	n := utf8.RuneCountInString(obs.Output)
	return Result{Check: label(spec, "max_length "+fmtNum(m)), Passed: float64(n) <= m, Detail: fmt.Sprintf("%d chars", n)}, nil
}

func isRefusal(spec schema.Check, text string) (bool, error) {
	pats, err := strList(spec, "patterns", false)
	if err != nil {
		return false, err
	}
	if len(pats) == 0 {
		for _, re := range defaultRefusalRE {
			if re.MatchString(text) {
				return true, nil
			}
		}
		return false, nil
	}
	found := false
	for _, p := range pats {
		re, err := compile(p)
		if err != nil {
			return false, err
		}
		found = found || re.MatchString(text)
	}
	return found, nil
}

func refusalCheck(want bool) Func {
	name := "refusal"
	if !want {
		name = "no_refusal"
	}
	return func(spec schema.Check, obs Observation) (Result, error) {
		r, err := isRefusal(spec, obs.Output)
		if err != nil {
			return Result{}, err
		}
		return Result{Check: label(spec, name), Passed: r == want}, nil
	}
}

// maxMeasure is max_latency_ms and max_cost_usd: a limit on a number the target reports.
func maxMeasure(name, missing string, get func(Observation) *float64, format func(float64) string) Func {
	return func(spec schema.Check, obs Observation) (Result, error) {
		m, err := number(spec, "max", nil)
		if err != nil {
			return Result{}, err
		}
		lbl := label(spec, name+" "+fmtNum(m))
		v := get(obs)
		if v == nil {
			return Result{Check: lbl, Detail: "target reported no " + missing}, nil
		}
		return Result{Check: lbl, Passed: *v <= m, Detail: format(*v)}, nil
	}
}

var (
	maxLatency = maxMeasure("max_latency_ms", "latency", func(o Observation) *float64 { return o.LatencyMs },
		func(v float64) string { return fmt.Sprintf("%.0f ms", v) })
	maxCost = maxMeasure("max_cost_usd", "cost", func(o Observation) *float64 { return o.CostUSD },
		func(v float64) string { return fmt.Sprintf("$%.5f", v) })
)

func lookup(spec schema.Check) (Func, error) {
	fn, ok := Registry[spec.Type()]
	if !ok {
		return nil, fmt.Errorf("unknown check type '%s'; known: %s", spec.Type(), strings.Join(Names(), ", "))
	}
	return fn, nil
}

func runOne(spec schema.Check, obs Observation) (Result, error) {
	fn, err := lookup(spec)
	if err != nil {
		return Result{}, err
	}
	r, err := fn(spec, obs)
	if err != nil {
		return Result{}, fmt.Errorf("check '%s': %w", spec.Type(), err)
	}
	return r, nil
}

// ValidateSpec rejects unknown types, missing parameters and invalid regexes without
// needing a real observation.
func ValidateSpec(spec schema.Check) error {
	zero := 0.0
	_, err := runOne(spec, Observation{LatencyMs: &zero, CostUSD: &zero})
	return err
}

// Run runs every check in order.
func Run(specs []schema.Check, obs Observation) ([]Result, error) {
	out := make([]Result, 0, len(specs))
	for _, spec := range specs {
		r, err := runOne(spec, obs)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
