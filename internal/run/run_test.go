package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartywak/evalmint/internal/checks"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/schema"
	"github.com/smartywak/evalmint/internal/targets"
)

// These tests port tests/test_targets_run.py, which covers targets and run together.

func mkCase(t *testing.T, extra string) *schema.Case {
	t.Helper()
	d := pyc.MustObject(`{"id": "c1", "input": "where is BK-1?", "checks": [{"type": "contains", "value": "BK-1"}]}`)
	if extra != "" {
		e := pyc.MustObject(extra)
		for _, k := range e.Keys() {
			v, _ := e.Get(k)
			d.Set(k, v)
		}
	}
	c, err := schema.CaseFrom(d, "case")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type fixed struct{ r targets.Result }

func (f fixed) Name() string                    { return "fixed" }
func (f fixed) Run(*schema.Case) targets.Result { return f.r }

func newFixed(output, err string) fixed {
	return fixed{targets.Result{Obs: checks.Observation{Output: output, ToolCalls: []any{}, LatencyMs: 100.0, CostUSD: 0.001}, Error: err}}
}

func python(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	return p
}

func script(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func trace(t *testing.T, js string) *schema.Trace {
	t.Helper()
	tr, err := schema.TraceFrom(pyc.MustObject(js), "trace")
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestReplayByTraceIDThenInput(t *testing.T) {
	rt := targets.NewReplay([]*schema.Trace{
		trace(t, `{"id": "t1", "input": "where is BK-1?", "output": "BK-1 is booked", "latency_ms": 5}`),
		trace(t, `{"id": "t2", "input": "other", "output": "nope"}`),
	})
	if got := rt.Run(mkCase(t, `{"source_trace_ids": ["t2"]}`)).Obs.Output; got != "nope" {
		t.Errorf("by id: %q", got)
	}
	if got := rt.Run(mkCase(t, "")).Obs.Output; got != "BK-1 is booked" {
		t.Errorf("by input: %q", got)
	}
	if rt.Run(mkCase(t, `{"input": "unknown"}`)).Error == "" {
		t.Error("unknown input should be an error")
	}
}

func TestCommandTargetRoundTrip(t *testing.T) {
	py := python(t)
	s := script(t, "agent.py", "import json,sys\nd=json.load(sys.stdin)\n"+
		"print(json.dumps({'output': 'echo ' + d['input'], 'tool_calls': [{'name': 't', 'arguments': {}}], 'cost_usd': 0.01}))\n")
	ct, err := targets.NewCommand(py+" "+s, 60, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := ct.Run(mkCase(t, ""))
	if r.Error != "" || r.Obs.Output != "echo where is BK-1?" || pyc.F(r.Obs.CostUSD) != 0.01 {
		t.Fatalf("r = %+v", r)
	}
	if r.Obs.LatencyMs == nil { // wall time filled in when the agent reports none
		t.Error("no wall-time latency")
	}
}

func TestCommandTargetErrors(t *testing.T) {
	py := python(t)
	run := func(cmd string, timeout float64) string {
		ct, err := targets.NewCommand(cmd, timeout, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ct.Run(mkCase(t, "")).Error
	}
	for _, tc := range []struct {
		body, want string
		timeout    float64
	}{
		{"print('not json')\n", "invalid JSON", 60},
		{"import sys\nsys.stderr.write('boom')\nsys.exit(3)\n", "exit code 3: boom", 60},
		{"import time\ntime.sleep(5)\n", "timed out", 0.2},
	} {
		if got := run(py+" "+script(t, "a.py", tc.body), tc.timeout); !strings.Contains(got, tc.want) {
			t.Errorf("%q: error = %q, want %q", tc.body, got, tc.want)
		}
	}
	if got := run("/no/such/binary", 60); !strings.Contains(got, "could not start") {
		t.Errorf("missing binary: %q", got)
	}
}

func TestRunCasePaths(t *testing.T) {
	for _, tc := range []struct {
		output, err string
		pass        bool
		failedBy    string
	}{
		{"BK-1 ok", "", true, ""},
		{"nothing", "", false, "checks"},
		{"", "boom", false, "error"},
	} {
		r, err := Case(mkCase(t, ""), newFixed(tc.output, tc.err), nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.Passed != tc.pass || r.FailedBy != tc.failedBy {
			t.Errorf("%+v: passed %v failed_by %q", tc, r.Passed, r.FailedBy)
		}
		if tc.err != "" && (r.Error == nil || *r.Error != tc.err) {
			t.Errorf("error = %v", r.Error)
		}
	}
}

func TestGraderOnlyRunsAfterChecksPass(t *testing.T) {
	var calls []string
	g := func(c *schema.Case, _ checks.Observation) (*pyc.Object, error) {
		calls = append(calls, c.ID)
		return pyc.NewObject("verdict", "fail", "reason", "rude", "cost_usd", 0.0), nil
	}
	c := mkCase(t, `{"rubric": "polite"}`)
	r, _ := Case(c, newFixed("nothing", ""), g)
	if r.FailedBy != "checks" || len(calls) != 0 {
		t.Fatalf("r = %+v calls = %v", r, calls)
	}
	r, _ = Case(c, newFixed("BK-1 ok", ""), g)
	if r.FailedBy != "grader" || pyc.Str(r.Grader.GetOr("reason", nil)) != "rude" || strings.Join(calls, ",") != "c1" {
		t.Fatalf("r = %+v calls = %v", r, calls)
	}
}

func TestRubricOnlyCaseWithoutGraderIsSkipped(t *testing.T) {
	c, err := schema.CaseFrom(pyc.MustObject(`{"id": "c", "input": "x", "rubric": "polite"}`), "case")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := Case(c, newFixed("hi", ""), nil)
	if !r.Skipped || r.Passed {
		t.Fatalf("r = %+v", r)
	}
	if s := Summarize([]*schema.RunRecord{r}, nil); s.N != 0 {
		t.Errorf("n = %d", s.N)
	}
}

func TestOnlyApprovedFilter(t *testing.T) {
	cases := []*schema.Case{mkCase(t, `{"id": "a", "status": "approved"}`), mkCase(t, `{"id": "b"}`)}
	recs, err := Suite(cases, newFixed("BK-1", ""), nil, true)
	if err != nil || len(recs) != 1 || recs[0].CaseID != "a" {
		t.Fatalf("recs = %v err = %v", recs, err)
	}
}

func TestSummaryAndWriteLoad(t *testing.T) {
	recs := []*schema.RunRecord{
		{CaseID: "a", Category: "x", Passed: true, LatencyMs: int64(100), CostUSD: 0.01},
		{CaseID: "b", Category: "x", Passed: false, LatencyMs: int64(300), CostUSD: 0.03, FailedBy: "checks"},
		{CaseID: "c", Category: "y", Passed: true, LatencyMs: int64(200)},
	}
	dir := filepath.Join(t.TempDir(), "run")
	s, err := Write(dir, recs, pyc.NewObject("target", "test"))
	if err != nil {
		t.Fatal(err)
	}
	if s.PassRate != pyc.RoundF(2.0/3, 4) {
		t.Errorf("pass_rate = %v", s.PassRate)
	}
	if c := s.Categories["x"]; c != (CatStat{N: 2, Passed: 1, PassRate: 0.5}) {
		t.Errorf("x = %+v", c)
	}
	if pyc.F(s.P95) != 300 || s.CostMean != 0.02 {
		t.Errorf("p95 = %v mean = %v", s.P95, s.CostMean)
	}
	if len(s.FailedBy) != 1 || s.FailedBy["checks"] != 1 {
		t.Errorf("failed_by = %v", s.FailedBy)
	}
	text, _ := os.ReadFile(filepath.Join(dir, "summary.json"))
	if v, _ := pyc.MustObject(string(text)).Get("target"); v != "test" {
		t.Errorf("target = %v", v)
	}
	back, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range recs {
		if a, b := pyc.DumpsUnicode(recs[i].ToObject()), pyc.DumpsUnicode(back[i].ToObject()); a != b {
			t.Errorf("record %d differs:\n%s\n%s", i, a, b)
		}
	}
}

func TestLoadSplitsOnNewlineOnly(t *testing.T) {
	dir := t.TempDir()
	line := `{"case_id": "a", "category": "x", "passed": true, "output": "one` + " two three\u0085four" + `"}`
	if err := os.WriteFile(filepath.Join(dir, "records.jsonl"), []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := Load(dir)
	if err != nil || len(recs) != 1 || recs[0].Output != "one two three\u0085four" {
		t.Fatalf("recs = %v err = %v", recs, err)
	}
}

func TestGitSHAChecksExitStatus(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho abc1234\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if sha := GitSHA(); sha != nil {
		t.Errorf("GitSHA() = %v, want nil when git fails", sha)
	}
}
