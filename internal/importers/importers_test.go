package importers

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeLines(t *testing.T, rows ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func load(t *testing.T, p string) *Result {
	t.Helper()
	imp, err := Get("jsonl")
	if err != nil {
		t.Fatal(err)
	}
	res, err := imp.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestCanonicalAndAliasFields(t *testing.T) {
	p := writeLines(t,
		`{"id": "a", "input": "q1", "output": "r1"}`,
		`{"trace_id": "b", "prompt": "q2", "response": "r2", "latency_s": 1.5, "tools": [{"tool": "search", "args": "{\"q\": \"x\"}", "observation": "found", "is_error": true}]}`,
		`{"run_id": "c", "messages": [{"role": "system", "content": "s"}, {"role": "user", "content": "last q"}], "answer": "r3"}`,
	)
	res := load(t, p)
	if len(res.Errors) != 0 {
		t.Fatalf("errors: %v", res.Errors)
	}
	a, b, c := res.Traces[0], res.Traces[1], res.Traces[2]
	if a.Source != "jsonl" {
		t.Errorf("source = %v", a.Source)
	}
	if b.Input != "q2" || b.LatencyMs == nil || *b.LatencyMs != 1500 {
		t.Errorf("b = %+v", b)
	}
	tc := b.ToolCalls[0]
	if tc.Name != "search" || !reflect.DeepEqual(tc.Arguments, map[string]any{"q": "x"}) || !tc.Error {
		t.Errorf("tool call = %+v", tc)
	}
	if c.Input != "last q" || c.Output != "r3" {
		t.Errorf("c = %+v", c)
	}
}

func TestBadLinesAreReportedNotFatal(t *testing.T) {
	p := writeLines(t,
		`{"id": "a", "input": "q", "output": "r"}`,
		`{not json`,
		`[1, 2]`,
		`{"id": "b", "output": "no input"}`,
		`{"id": "a", "input": "dup", "output": "r"}`,
		``,
		`{"id": "c", "input": "q", "output": "r", "tools": [{"tool": "x", "args": "not json"}]}`,
	)
	res := load(t, p)
	var ids []string
	for _, tr := range res.Traces {
		ids = append(ids, tr.ID)
	}
	if strings.Join(ids, ",") != "a,c" {
		t.Fatalf("ids = %v", ids)
	}
	if args := res.Traces[1].ToolCalls[0].Arguments; !reflect.DeepEqual(args, map[string]any{"_raw": "not json"}) {
		t.Errorf("arguments = %v", args)
	}
	if len(res.Errors) != 4 {
		t.Fatalf("errors = %v", res.Errors)
	}
	if !strings.Contains(res.Errors[0], ":2: invalid JSON") {
		t.Errorf("errors[0] = %q", res.Errors[0])
	}
	if !strings.Contains(res.Errors[3], "duplicate trace id") {
		t.Errorf("errors[3] = %q", res.Errors[3])
	}
}

func TestUnknownFormat(t *testing.T) {
	if _, err := Get("csv"); err == nil || !strings.Contains(err.Error(), "available: jsonl, langfuse, langsmith, otel") {
		t.Fatalf("err = %v", err)
	}
	want := []string{"jsonl", "langfuse", "langsmith", "otel"}
	if got := Names(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
}

func TestNumericIDAndObjectResult(t *testing.T) {
	res := load(t, writeLines(t, `{"id": 7, "input": "q", "output": "r", "tools": [{"name": "t", "result": {"ok": true}}]}`))
	if len(res.Errors) != 0 || res.Traces[0].ID != "7" || *res.Traces[0].ToolCalls[0].Result != `{"ok":true}` {
		t.Fatalf("res = %+v %+v", res, res.Traces)
	}
}

func TestParseLineUnwrapsJSONError(t *testing.T) {
	_, err := parseLine([]byte("{bad json"), "file:1")
	var synErr *json.SyntaxError
	if !errors.As(err, &synErr) {
		t.Fatalf("err = %v, want wrapped *json.SyntaxError", err)
	}
}
