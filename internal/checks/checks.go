// Package checks holds the deterministic checks. They run first, cost nothing and decide
// most cases.
//
// A check spec is an object like {"type": "tool_called", "name": "lookup_booking"}. Each
// check returns a Result. A case passes the deterministic stage only if every check
// passes. Unknown check types are an error, never a silent pass.
//
// Labels and details are built exactly as the Python f-strings build them (Python repr
// for lists and strings), because they end up in gate.md.
package checks

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/smartywak/evalmint/internal/pyc"
)

// DefaultRefusal are the refusal patterns used when a check gives none.
var DefaultRefusal = []string{
	`\bI can(?:'|no)?t\b`, `\bI'm (?:not able|unable)\b`, `\bI am (?:not able|unable)\b`,
	`\bI won't\b`, `\bnot (?:allowed|permitted) to\b`, `\bI'm sorry, but\b`,
}

// Observation is what the agent did for one case: the thing checks look at.
// LatencyMs and CostUSD are nil or a number.
type Observation struct {
	Output    string
	ToolCalls []any
	LatencyMs any
	CostUSD   any
}

// Result is the outcome of one check.
type Result struct {
	Check  string
	Passed bool
	Detail string
}

// ToObject is CheckResult.to_dict().
func (r Result) ToObject() *pyc.Object {
	return pyc.NewObject("check", r.Check, "passed", r.Passed, "detail", r.Detail)
}

// Func runs one check.
type Func func(spec *pyc.Object, obs Observation) (Result, error)

// RegexError is an invalid pattern (Python's re.error).
type RegexError struct{ Err error }

func (e *RegexError) Error() string { return e.Err.Error() }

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
	var out []string
	for k := range Registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func need(spec *pyc.Object, key string) (any, error) {
	v, ok := spec.Get(key)
	if !ok {
		return nil, fmt.Errorf("needs parameter '%s'", key)
	}
	return v, nil
}

func label(spec *pyc.Object, text string) string {
	if l := spec.GetOr("label", nil); pyc.Truthy(l) {
		return pyc.Str(l)
	}
	return text
}

func field(c any, key string) any {
	if o, ok := c.(*pyc.Object); ok {
		return o.GetOr(key, nil)
	}
	return nil
}

func toolNames(obs Observation) []any {
	out := []any{}
	for _, c := range obs.ToolCalls {
		out = append(out, field(c, "name"))
	}
	return out
}

func argsMatch(want, got *pyc.Object) bool {
	for _, k := range want.Keys() {
		gv, ok := got.Get(k)
		if !ok {
			return false
		}
		wv, _ := want.Get(k)
		ws, wIsStr := wv.(string)
		gs, gIsStr := gv.(string)
		if wIsStr && gIsStr {
			if pyc.Lower(pyc.Strip(ws)) != pyc.Lower(pyc.Strip(gs)) {
				return false
			}
		} else if isBool(wv) != isBool(gv) || !pyc.Equal(wv, gv) {
			return false
		}
	}
	return true
}

func isBool(v any) bool { _, ok := v.(bool); return ok }

// digitValue maps any Unicode decimal digit to its value, as Python's float() does.
func digitValue(r rune) rune {
	start := r
	for start > 0 && unicode.IsDigit(start-1) {
		start--
	}
	return (r - start) % 10
}

// PyFloat is Python's float(v).
func PyFloat(v any) (float64, error) {
	switch x := v.(type) {
	case string:
		s := pyc.Strip(x)
		var b strings.Builder
		for _, r := range s {
			if unicode.IsDigit(r) && r > '9' {
				r = '0' + digitValue(r)
			}
			b.WriteRune(r)
		}
		t := b.String()
		lower := strings.ToLower(t)
		if strings.Contains(lower, "x") || strings.Contains(lower, "p") && !strings.Contains(lower, "inf") {
			return 0, fmt.Errorf("could not convert string to float: %s", pyc.StrRepr(x))
		}
		f, err := strconv.ParseFloat(t, 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return 0, fmt.Errorf("could not convert string to float: %s", pyc.StrRepr(x))
		}
		return f, nil
	default:
		if f, ok := pyc.Number(v); ok {
			return f, nil
		}
	}
	return 0, fmt.Errorf("float() argument must be a string or a real number, not '%s'", pyc.TypeName(v))
}

// PyInt is Python's int(v).
func PyInt(v any) (int64, error) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		if math.IsNaN(x) {
			return 0, errors.New("cannot convert float NaN to integer")
		}
		if math.IsInf(x, 0) {
			return 0, errors.New("cannot convert float infinity to integer")
		}
		return int64(x), nil
	case string:
		s := strings.ReplaceAll(pyc.Strip(x), "_", "")
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || strings.HasPrefix(pyc.Strip(x), "_") {
			return 0, fmt.Errorf("invalid literal for int() with base 10: %s", pyc.StrRepr(x))
		}
		return n, nil
	}
	if s, ok := pyc.IntString(v); ok {
		return strconv.ParseInt(s, 10, 64)
	}
	return 0, fmt.Errorf("int() argument must be a string, a bytes-like object or a real number, not '%s'", pyc.TypeName(v))
}

func compile(p any) (*regexp.Regexp, error) {
	s, ok := p.(string)
	if !ok {
		return nil, errors.New("first argument must be string or compiled pattern")
	}
	re, err := regexp.Compile("(?i)" + s)
	if err != nil {
		return nil, &RegexError{err}
	}
	return re, nil
}

func containsCheck(negate bool) Func {
	return func(spec *pyc.Object, obs Observation) (Result, error) {
		raw, err := need(spec, "value")
		if err != nil {
			return Result{}, err
		}
		v := pyc.Str(raw)
		var found bool
		if pyc.Truthy(spec.GetOr("case_sensitive", false)) {
			found = strings.Contains(obs.Output, v)
		} else {
			found = strings.Contains(pyc.Lower(obs.Output), pyc.Lower(v))
		}
		if negate {
			return Result{Check: label(spec, fmt.Sprintf("not contains '%s'", v)), Passed: !found}, nil
		}
		return Result{Check: label(spec, fmt.Sprintf("contains '%s'", v)), Passed: found}, nil
	}
}

func regexCheck(spec *pyc.Object, obs Observation) (Result, error) {
	p, err := need(spec, "pattern")
	if err != nil {
		return Result{}, err
	}
	re, err := compile(p)
	if err != nil {
		return Result{}, err
	}
	return Result{Check: label(spec, fmt.Sprintf("regex /%s/", pyc.Str(p))), Passed: re.MatchString(obs.Output)}, nil
}

func notRegexCheck(spec *pyc.Object, obs Observation) (Result, error) {
	p, err := need(spec, "pattern")
	if err != nil {
		return Result{}, err
	}
	re, err := compile(p)
	if err != nil {
		return Result{}, err
	}
	loc := re.FindStringIndex(obs.Output)
	detail := ""
	if loc != nil {
		detail = fmt.Sprintf("matched '%s'", obs.Output[loc[0]:loc[1]])
	}
	return Result{Check: label(spec, fmt.Sprintf("not regex /%s/", pyc.Str(p))), Passed: loc == nil, Detail: detail}, nil
}

func equalsCheck(spec *pyc.Object, obs Observation) (Result, error) {
	raw, err := need(spec, "value")
	if err != nil {
		return Result{}, err
	}
	ok := pyc.Strip(obs.Output) == pyc.Strip(pyc.Str(raw))
	detail := ""
	if !ok {
		detail = "got " + pyc.StrRepr(pyc.Slice(obs.Output, 0, 80))
	}
	return Result{Check: label(spec, "equals"), Passed: ok, Detail: detail}, nil
}

func toolCalled(spec *pyc.Object, obs Observation) (Result, error) {
	name, err := need(spec, "name")
	if err != nil {
		return Result{}, err
	}
	wantV := spec.GetOr("args", nil)
	if !pyc.Truthy(wantV) {
		wantV = pyc.NewObject()
	}
	want, isObj := wantV.(*pyc.Object)
	if !isObj {
		return Result{}, fmt.Errorf("'%s' object has no attribute 'items'", pyc.TypeName(wantV))
	}
	var calls []any
	for _, c := range obs.ToolCalls {
		if pyc.Equal(field(c, "name"), name) {
			calls = append(calls, c)
		}
	}
	ok := false
	for _, c := range calls {
		got, _ := field(c, "arguments").(*pyc.Object)
		if got == nil {
			got = pyc.NewObject()
		}
		if argsMatch(want, got) {
			ok = true
			break
		}
	}
	text := "tool_called " + pyc.Str(name)
	if want.Len() > 0 {
		text += " " + pyc.Dumps(want, pyc.DumpOpts{SortKeys: true, EnsureASCII: true})
	}
	detail := ""
	if !ok {
		if len(calls) > 0 {
			args := []any{}
			for _, c := range calls {
				args = append(args, field(c, "arguments"))
			}
			if len(args) > 3 {
				args = args[:3]
			}
			detail = "called with " + pyc.Repr(args)
		} else {
			detail = "tools used: " + pyc.Repr(toolNames(obs))
		}
	}
	return Result{Check: label(spec, text), Passed: ok, Detail: detail}, nil
}

func toolNotCalled(spec *pyc.Object, obs Observation) (Result, error) {
	name, err := need(spec, "name")
	if err != nil {
		return Result{}, err
	}
	n := 0
	for _, u := range toolNames(obs) {
		if pyc.Equal(u, name) {
			n++
		}
	}
	detail := ""
	if n > 0 {
		detail = fmt.Sprintf("called %d time(s)", n)
	}
	return Result{Check: label(spec, "tool_not_called "+pyc.Str(name)), Passed: n == 0, Detail: detail}, nil
}

func toolOrder(spec *pyc.Object, obs Observation) (Result, error) {
	raw, err := need(spec, "names")
	if err != nil {
		return Result{}, err
	}
	names, err := pyc.List(raw)
	if err != nil {
		return Result{}, err
	}
	used := toolNames(obs)
	i := 0
	for _, u := range used {
		if i < len(names) && pyc.Equal(u, names[i]) {
			i++
		}
	}
	ok := i == len(names)
	strs := make([]string, len(names))
	for k, n := range names {
		s, isStr := n.(string)
		if !isStr {
			return Result{}, fmt.Errorf("sequence item %d: expected str instance, %s found", k, pyc.TypeName(n))
		}
		strs[k] = s
	}
	detail := ""
	if !ok {
		detail = "tools used: " + pyc.Repr(used)
	}
	return Result{Check: label(spec, "tool_order "+strings.Join(strs, " > ")), Passed: ok, Detail: detail}, nil
}

func maxToolCalls(spec *pyc.Object, obs Observation) (Result, error) {
	raw, err := need(spec, "max")
	if err != nil {
		return Result{}, err
	}
	m, err := PyInt(raw)
	if err != nil {
		return Result{}, err
	}
	n := int64(len(obs.ToolCalls))
	return Result{Check: label(spec, fmt.Sprintf("max_tool_calls %d", m)), Passed: n <= m, Detail: fmt.Sprintf("%d calls", n)}, nil
}

// NumbersIn returns every standalone number in text, reproducing the Python pattern
// (?<![\w.-])-?\d[\d,]*(?:\.\d+)?(?![\w]) and its backtracking, which RE2 cannot express.
func NumbersIn(text string) []float64 {
	r := []rune(text)
	n := len(r)
	out := []float64{}
	for i := 0; i < n; {
		end := matchNumber(r, i)
		if end < 0 {
			i++
			continue
		}
		var b strings.Builder
		for _, c := range r[i:end] {
			if c != ',' {
				b.WriteRune(c)
			}
		}
		if f, err := PyFloat(b.String()); err == nil {
			out = append(out, f)
		}
		i = end
	}
	return out
}

func matchNumber(r []rune, i int) int {
	n := len(r)
	if i > 0 && (pyc.IsWord(r[i-1]) || r[i-1] == '.' || r[i-1] == '-') {
		return -1
	}
	j := i
	if j < n && r[j] == '-' {
		j++
	}
	if j >= n || !pyc.IsDecimal(r[j]) {
		return -1
	}
	j++
	run := 0
	for j+run < n && (pyc.IsDecimal(r[j+run]) || r[j+run] == ',') {
		run++
	}
	notWordAt := func(k int) bool { return k >= n || !pyc.IsWord(r[k]) }
	for l := run; l >= 0; l-- {
		k := j + l
		if k+1 < n && r[k] == '.' && pyc.IsDecimal(r[k+1]) {
			d := 0
			for k+1+d < n && pyc.IsDecimal(r[k+1+d]) {
				d++
			}
			for ; d >= 1; d-- {
				if notWordAt(k + 1 + d) {
					return k + 1 + d
				}
			}
		}
		if notWordAt(k) {
			return k
		}
	}
	return -1
}

func numberCheck(spec *pyc.Object, obs Observation) (Result, error) {
	raw, err := need(spec, "value")
	if err != nil {
		return Result{}, err
	}
	v, err := PyFloat(raw)
	if err != nil {
		return Result{}, err
	}
	tol, err := PyFloat(spec.GetOr("tol", 0.01))
	if err != nil {
		return Result{}, err
	}
	nums := NumbersIn(obs.Output)
	ok := false
	for _, x := range nums {
		if math.Abs(x-v) <= tol+1e-9 {
			ok = true
			break
		}
	}
	detail := ""
	if !ok {
		if len(nums) > 8 {
			nums = nums[:8]
		}
		detail = "numbers in output: " + pyc.Repr(nums)
	}
	return Result{Check: label(spec, "number "+pyc.Str(raw)), Passed: ok, Detail: detail}, nil
}

func isPySpace(r rune) bool { return pyc.Strip(string(r)) == "" }

// ParseJSON is the Python _parse_json: strip, drop a ``` or ```json fence, json.loads.
func ParseJSON(text string) (any, error) {
	t := pyc.Strip(text)
	if strings.HasPrefix(t, "```") {
		rest := strings.TrimPrefix(t, "```")
		rest = strings.TrimPrefix(rest, "json")
		rest = strings.TrimLeftFunc(rest, isPySpace)
		if strings.HasSuffix(rest, "```") {
			rest = strings.TrimRightFunc(strings.TrimSuffix(rest, "```"), isPySpace)
		}
		t = rest
	}
	return pyc.Loads(t)
}

func jsonValid(spec *pyc.Object, obs Observation) (Result, error) {
	if _, err := ParseJSON(obs.Output); err != nil {
		return Result{Check: label(spec, "json_valid"), Passed: false, Detail: err.(*pyc.JSONError).Msg}, nil
	}
	return Result{Check: label(spec, "json_valid"), Passed: true}, nil
}

func jsonKeys(spec *pyc.Object, obs Observation) (Result, error) {
	raw, err := need(spec, "keys")
	if err != nil {
		return Result{}, err
	}
	keys, err := pyc.List(raw)
	if err != nil {
		return Result{}, err
	}
	lbl := label(spec, "json_keys "+pyc.Repr(keys))
	data, err := ParseJSON(obs.Output)
	if err != nil {
		return Result{Check: lbl, Passed: false, Detail: "not JSON: " + err.(*pyc.JSONError).Msg}, nil
	}
	obj, ok := data.(*pyc.Object)
	if !ok {
		return Result{Check: lbl, Passed: false, Detail: "not a JSON object"}, nil
	}
	missing := []any{}
	for _, k := range keys {
		s, isStr := k.(string)
		if !isStr || !obj.Has(s) {
			missing = append(missing, k)
		}
	}
	detail := ""
	if len(missing) > 0 {
		detail = "missing " + pyc.Repr(missing)
	}
	return Result{Check: lbl, Passed: len(missing) == 0, Detail: detail}, nil
}

func maxLength(spec *pyc.Object, obs Observation) (Result, error) {
	raw, err := need(spec, "chars")
	if err != nil {
		return Result{}, err
	}
	m, err := PyInt(raw)
	if err != nil {
		return Result{}, err
	}
	n := int64(pyc.Len(obs.Output))
	return Result{Check: label(spec, fmt.Sprintf("max_length %d", m)), Passed: n <= m, Detail: fmt.Sprintf("%d chars", n)}, nil
}

func isRefusal(spec *pyc.Object, text string) (bool, error) {
	var pats []any
	if p := spec.GetOr("patterns", nil); pyc.Truthy(p) {
		var err error
		if pats, err = pyc.List(p); err != nil {
			return false, err
		}
	} else {
		for _, s := range DefaultRefusal {
			pats = append(pats, s)
		}
	}
	for _, p := range pats {
		re, err := compile(p)
		if err != nil {
			return false, err
		}
		if re.MatchString(text) {
			return true, nil
		}
	}
	return false, nil
}

func refusalCheck(want bool) Func {
	name := "refusal"
	if !want {
		name = "no_refusal"
	}
	return func(spec *pyc.Object, obs Observation) (Result, error) {
		r, err := isRefusal(spec, obs.Output)
		if err != nil {
			return Result{}, err
		}
		return Result{Check: label(spec, name), Passed: r == want}, nil
	}
}

func maxLatency(spec *pyc.Object, obs Observation) (Result, error) {
	raw, err := need(spec, "max")
	if err != nil {
		return Result{}, err
	}
	m, err := PyFloat(raw)
	if err != nil {
		return Result{}, err
	}
	lbl := label(spec, "max_latency_ms "+pyc.FormatG(m))
	if obs.LatencyMs == nil {
		return Result{Check: lbl, Passed: false, Detail: "target reported no latency"}, nil
	}
	l := pyc.F(obs.LatencyMs)
	return Result{Check: lbl, Passed: l <= m, Detail: pyc.FmtF(l, 0, false) + " ms"}, nil
}

func maxCost(spec *pyc.Object, obs Observation) (Result, error) {
	raw, err := need(spec, "max")
	if err != nil {
		return Result{}, err
	}
	m, err := PyFloat(raw)
	if err != nil {
		return Result{}, err
	}
	lbl := label(spec, "max_cost_usd "+pyc.FormatG(m))
	if obs.CostUSD == nil {
		return Result{Check: lbl, Passed: false, Detail: "target reported no cost"}, nil
	}
	c := pyc.F(obs.CostUSD)
	return Result{Check: lbl, Passed: c <= m, Detail: "$" + pyc.FmtF(c, 5, false)}, nil
}

func unknown(t any) error {
	return fmt.Errorf("unknown check type '%s'; known: %s", pyc.Str(t), strings.Join(Names(), ", "))
}

func lookup(spec *pyc.Object) (Func, error) {
	t := spec.GetOr("type", nil)
	s, _ := t.(string)
	fn, ok := Registry[s]
	if !ok {
		return nil, unknown(t)
	}
	return fn, nil
}

// ValidateSpec rejects unknown types, missing parameters and invalid regexes without
// needing a real observation.
func ValidateSpec(spec *pyc.Object) error {
	fn, err := lookup(spec)
	if err != nil {
		return err
	}
	t := pyc.Str(spec.GetOr("type", nil))
	_, err = fn(spec, Observation{Output: "", ToolCalls: []any{}, LatencyMs: 0.0, CostUSD: 0.0})
	var re *RegexError
	if errors.As(err, &re) {
		return fmt.Errorf("check '%s': invalid regex (%v)", t, re.Err)
	}
	if err != nil {
		return fmt.Errorf("check '%s': %v", t, err)
	}
	return nil
}

// Run runs every check in order.
func Run(specs []*pyc.Object, obs Observation) ([]Result, error) {
	out := make([]Result, 0, len(specs))
	for _, spec := range specs {
		fn, err := lookup(spec)
		if err != nil {
			return nil, err
		}
		r, err := fn(spec, obs)
		if err != nil {
			return nil, fmt.Errorf("check '%s': %w", pyc.Str(spec.GetOr("type", nil)), err)
		}
		out = append(out, r)
	}
	return out, nil
}
