package schema

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartywak/evalmint/internal/pyc"
)

func traceDict(extra string) *pyc.Object {
	d := pyc.MustObject(`{"id": "t1", "input": "hi", "output": "hello", "tool_calls": [{"name": "lookup", "arguments": {"id": 1}, "result": {"ok": true}}]}`)
	if extra != "" {
		e := pyc.MustObject(extra)
		for _, k := range e.Keys() {
			v, _ := e.Get(k)
			d.Set(k, v)
		}
	}
	return d
}

func TestTraceRoundTrip(t *testing.T) {
	tr, err := TraceFrom(traceDict(`{"latency_ms": 120}`), "trace")
	if err != nil {
		t.Fatal(err)
	}
	if tr.ToolCalls[0].Name != "lookup" {
		t.Errorf("name = %q", tr.ToolCalls[0].Name)
	}
	if got := *tr.ToolCalls[0].Result; got != `{"ok": true}` { // non-string results are serialized
		t.Errorf("result = %q", got)
	}
	back, err := TraceFrom(tr.ToObject(), "trace")
	if err != nil {
		t.Fatal(err)
	}
	if a, b := pyc.DumpsUnicode(tr.ToObject()), pyc.DumpsUnicode(back.ToObject()); a != b {
		t.Errorf("round trip differs:\n%s\n%s", a, b)
	}
}

func TestTraceIntIDBecomesString(t *testing.T) {
	tr, err := TraceFrom(traceDict(`{"id": 7}`), "trace")
	if err != nil || tr.ID != "7" {
		t.Fatalf("id = %v, err = %v", tr, err)
	}
}

func TestTraceValidationErrors(t *testing.T) {
	for _, tc := range []struct{ bad, msg string }{
		{`{"input": ""}`, "'input'"},
		{`{"output": null}`, "'output'"},
		{`{"tool_calls": "x"}`, "'tool_calls'"},
		{`{"tool_calls": [{"arguments": {}}]}`, "tool_calls[0]"},
		{`{"latency_ms": "fast"}`, "'latency_ms'"},
		{`{"latency_ms": true}`, "'latency_ms'"},
	} {
		_, err := TraceFrom(traceDict(tc.bad), "trace")
		if _, ok := err.(*Error); !ok || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err = %v, want SchemaError containing %q", tc.bad, err, tc.msg)
		}
	}
}

func TestCaseRequiresCheckOrRubric(t *testing.T) {
	_, err := CaseFrom(pyc.MustObject(`{"id": "c1", "input": "x"}`), "case")
	if err == nil || !strings.Contains(err.Error(), "at least one check or a rubric") {
		t.Fatalf("err = %v", err)
	}
	c, err := CaseFrom(pyc.MustObject(`{"id": "c1", "input": "x", "rubric": "polite"}`), "case")
	if err != nil || c.Rubric != "polite" {
		t.Fatalf("c = %v, err = %v", c, err)
	}
}

func TestCaseValidationErrors(t *testing.T) {
	for _, bad := range []string{`{"status": "live"}`, `{"label": "maybe"}`, `{"checks": [{"value": 1}]}`} {
		d := pyc.MustObject(`{"id": "c1", "input": "x", "checks": [{"type": "contains", "value": "a"}]}`)
		e := pyc.MustObject(bad)
		for _, k := range e.Keys() {
			v, _ := e.Get(k)
			d.Set(k, v)
		}
		if _, err := CaseFrom(d, "case"); err == nil {
			t.Errorf("%s: no error", bad)
		} else if _, ok := err.(*Error); !ok {
			t.Errorf("%s: %T is not a SchemaError", bad, err)
		}
	}
}

func TestLoadCasesRejectsDuplicateIDs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cases.jsonl")
	row := `{"id": "c1", "input": "x", "checks": [{"type": "contains", "value": "a"}]}`
	if err := os.WriteFile(p, []byte(row+"\n"+row+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCases(p); err == nil || !strings.Contains(err.Error(), "duplicate case id") {
		t.Fatalf("err = %v", err)
	}
}

func TestWriteJSONLAndRunRecordRoundTrip(t *testing.T) {
	r := &RunRecord{CaseID: "c1", Category: "x", Passed: true,
		Checks: []*pyc.Object{pyc.MustObject(`{"check": "a", "passed": true}`)}}
	p := filepath.Join(t.TempDir(), "r.jsonl")
	if _, err := WriteJSONL(p, []*RunRecord{r}); err != nil {
		t.Fatal(err)
	}
	text, _ := os.ReadFile(p)
	back, err := RunRecordFrom(pyc.MustLoads(string(text)))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := pyc.DumpsUnicode(r.ToObject()), pyc.DumpsUnicode(back.ToObject()); a != b {
		t.Errorf("round trip differs:\n%s\n%s", a, b)
	}
}
