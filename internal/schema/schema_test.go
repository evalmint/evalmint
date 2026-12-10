package schema

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const baseTrace = `{"id": "t1", "input": "hi", "output": "hello", "tool_calls": [{"name": "lookup", "arguments": {"id": 1}, "result": {"ok": true}}]}`

// merge returns base with the keys of extra set.
func merge(t *testing.T, base, extra string) []byte {
	t.Helper()
	var b, e map[string]any
	if err := json.Unmarshal([]byte(base), &b); err != nil {
		t.Fatal(err)
	}
	if extra != "" {
		if err := json.Unmarshal([]byte(extra), &e); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range e {
		b[k] = v
	}
	out, _ := json.Marshal(b)
	return out
}

func parse[T any, P interface {
	*T
	Validate(string) error
}](js []byte) (*T, error) {
	v := new(T)
	if err := json.Unmarshal(js, v); err != nil {
		return nil, err
	}
	return v, P(v).Validate("x")
}

func TestTraceRoundTrip(t *testing.T) {
	tr, err := parse[Trace](merge(t, baseTrace, `{"latency_ms": 120}`))
	if err != nil {
		t.Fatal(err)
	}
	if tr.ToolCalls[0].Name != "lookup" || *tr.LatencyMs != 120 {
		t.Errorf("trace = %+v", tr)
	}
	if got := *tr.ToolCalls[0].Result; got != `{"ok":true}` { // non-string results are kept as JSON text
		t.Errorf("result = %q", got)
	}
	b, _ := Marshal(tr)
	back, err := parse[Trace](b)
	if err != nil || !reflect.DeepEqual(tr, back) {
		t.Errorf("round trip differs:\n%+v\n%+v (%v)", tr, back, err)
	}
}

func TestTraceValidationErrors(t *testing.T) {
	for _, tc := range []struct{ bad, msg string }{
		{`{"input": ""}`, "'input'"},
		{`{"tool_calls": "x"}`, "tool_calls"},
		{`{"tool_calls": [{"arguments": {}}]}`, "tool_calls[0]"},
		{`{"latency_ms": "fast"}`, "latency_ms"},
		{`{"latency_ms": true}`, "latency_ms"},
	} {
		if _, err := parse[Trace](merge(t, baseTrace, tc.bad)); err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err = %v, want one containing %q", tc.bad, err, tc.msg)
		}
	}
}

const baseCase = `{"id": "c1", "input": "x", "checks": [{"type": "contains", "value": "a"}]}`

func TestCaseRequiresCheckOrRubric(t *testing.T) {
	_, err := parse[Case]([]byte(`{"id": "c1", "input": "x"}`))
	if err == nil || !strings.Contains(err.Error(), "at least one check or a rubric") {
		t.Fatalf("err = %v", err)
	}
	c, err := parse[Case]([]byte(`{"id": "c1", "input": "x", "rubric": "polite"}`))
	if err != nil || c.Rubric != "polite" || c.Category != "general" || c.Status != "draft" {
		t.Fatalf("c = %+v, err = %v", c, err)
	}
}

func TestCaseValidationErrors(t *testing.T) {
	for _, bad := range []string{`{"status": "live"}`, `{"label": "maybe"}`, `{"checks": [{"value": 1}]}`} {
		_, err := parse[Case](merge(t, baseCase, bad))
		if _, ok := err.(*Error); !ok {
			t.Errorf("%s: err = %v (%T), want *Error", bad, err, err)
		}
	}
}

func TestLoadCasesRejectsDuplicateIDs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cases.jsonl")
	if err := os.WriteFile(p, []byte(baseCase+"\n"+baseCase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCases(p); err == nil || !strings.Contains(err.Error(), "duplicate case id") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadLinesSplitsOnNewlineOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.jsonl")
	os.WriteFile(p, []byte("a b\u0085c\r\n\n  \nd"), 0o644)
	var got []string
	ReadLines(p, func(n int, line []byte) error { got = append(got, string(line)); return nil })
	if strings.Join(got, "|") != "a b\u0085c|d" {
		t.Errorf("lines = %q", got)
	}
}

func TestWriteJSONLAndRunRecordRoundTrip(t *testing.T) {
	lat := 12.5
	r := &RunRecord{CaseID: "c1", Category: "x", Passed: true, ToolCalls: []ToolCall{}, LatencyMs: &lat,
		Checks: []CheckResult{{Check: "a", Passed: true}}, Tags: []string{"<critical>"}}
	p := filepath.Join(t.TempDir(), "r.jsonl")
	if _, err := WriteJSONL(p, []*RunRecord{r}); err != nil {
		t.Fatal(err)
	}
	text, _ := os.ReadFile(p)
	if !strings.Contains(string(text), `"<critical>"`) {
		t.Errorf("HTML characters were escaped: %s", text)
	}
	back := &RunRecord{}
	if err := json.Unmarshal(text, back); err != nil || !reflect.DeepEqual(r, back) {
		t.Errorf("round trip differs:\n%+v\n%+v (%v)", r, back, err)
	}
}

// failRow fails to marshal when Fail is set, to exercise WriteJSONL's error path.
type failRow struct{ Fail bool }

func (f failRow) MarshalJSON() ([]byte, error) {
	if f.Fail {
		return nil, errors.New("boom")
	}
	return []byte(`{"ok":true}`), nil
}

func TestWriteJSONLAtomicOnError(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cases.jsonl")
	if err := os.WriteFile(p, []byte("ORIGINAL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Second row fails mid-write; the existing file must be left untouched.
	if _, err := WriteJSONL(p, []failRow{{}, {Fail: true}}); err == nil {
		t.Fatal("expected a marshal error")
	}
	if got, _ := os.ReadFile(p); string(got) != "ORIGINAL\n" {
		t.Errorf("failed write corrupted the existing file: %q", got)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("temp file left behind: %d entries in dir", len(ents))
	}
}

func TestFixtureMatchingIsExact(t *testing.T) {
	r := "ok"
	fx := []ToolFixture{{Name: "refund", Args: map[string]any{"id": "BK-1", "amount": 40.0, "confirm": true}, Result: &r},
		{Name: "ping"}}
	call := func(name string, args map[string]any) ToolCall { return ToolCall{Name: name, Arguments: args} }
	for _, tc := range []struct {
		c    ToolCall
		want bool
	}{
		{call("refund", map[string]any{"id": "BK-1", "amount": 40.0, "confirm": true}), false},
		{call("refund", map[string]any{"id": "bk-1", "amount": 40.0, "confirm": true}), true}, // case matters
		{call("refund", map[string]any{"id": "BK-1", "amount": 40.0, "confirm": 1.0}), true},  // bool is not 1
		{call("refund", map[string]any{"id": "BK-1", "amount": 40.0}), true},                  // subset is not enough
		{call("ping", nil), false}, // nil and {} are the same
		{call("ping", map[string]any{}), false},
		{call("other", nil), true},
	} {
		if got := OffTrace(fx, []ToolCall{tc.c}); got != tc.want {
			t.Errorf("%+v: off-trace = %v, want %v", tc.c, got, tc.want)
		}
	}
	if OffTrace(nil, nil) {
		t.Error("no calls is never off-trace")
	}
}

func TestParseErrorUnwrap(t *testing.T) {
	_, err := Parse[Trace]([]byte("{not json"), "test:1")
	var schemaErr *Error
	if !errors.As(err, &schemaErr) {
		t.Fatalf("err = %v, want *Error", err)
	}
	var synErr *json.SyntaxError
	if !errors.As(err, &synErr) {
		t.Fatalf("err = %v, want wrapped *json.SyntaxError", err)
	}
}

func TestReadLinesLargeLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.jsonl")
	big := strings.Repeat("a", 128*1024)
	if err := os.WriteFile(p, []byte(big+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := ReadLines(p, func(n int, line []byte) error {
		got = string(line)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got != big {
		t.Errorf("len(got) = %d, want %d", len(got), len(big))
	}
}
