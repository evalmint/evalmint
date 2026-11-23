package importers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartywak/evalmint/internal/pyc"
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
	if tc.Name != "search" || !pyc.Equal(tc.Arguments, pyc.MustObject(`{"q": "x"}`)) || !tc.Error {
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
	if !pyc.Equal(res.Traces[1].ToolCalls[0].Arguments, pyc.MustObject(`{"_raw": "not json"}`)) {
		t.Errorf("arguments = %s", pyc.Repr(res.Traces[1].ToolCalls[0].Arguments))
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
	if _, err := Get("csv"); err == nil || !strings.Contains(err.Error(), "available: jsonl") {
		t.Fatalf("err = %v", err)
	}
}
