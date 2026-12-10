package run

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/schema"
	"github.com/evalmint/evalmint/internal/targets"
)

func f(v float64) *float64 { return &v }

// decode unmarshals base, then extra on top of it, and validates the result.
func decode[T any, P interface {
	*T
	Validate(string) error
}](t *testing.T, base, extra string) *T {
	t.Helper()
	v := new(T)
	for _, js := range []string{base, extra} {
		if js == "" {
			continue
		}
		if err := json.Unmarshal([]byte(js), v); err != nil {
			t.Fatal(err)
		}
	}
	if err := P(v).Validate("x"); err != nil {
		t.Fatal(err)
	}
	return v
}

// These tests port tests/test_targets_run.py, which covers targets and run together.

func mkCase(t *testing.T, extra string) *schema.Case {
	t.Helper()
	return decode[schema.Case](t, `{"id": "c1", "input": "where is BK-1?", "checks": [{"type": "contains", "value": "BK-1"}]}`, extra)
}

type fixed struct{ r targets.Result }

func (f fixed) Name() string                                     { return "fixed" }
func (f fixed) Run(context.Context, *schema.Case) targets.Result { return f.r }

func newFixed(output, err string) fixed {
	return fixed{targets.Result{Obs: checks.Observation{Output: output, ToolCalls: []schema.ToolCall{}, LatencyMs: f(100), CostUSD: f(0.001)}, Error: err}}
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
	return decode[schema.Trace](t, js, "")
}

func TestReplayByTraceIDThenInput(t *testing.T) {
	rt := targets.NewReplay([]*schema.Trace{
		trace(t, `{"id": "t1", "input": "where is BK-1?", "output": "BK-1 is booked", "latency_ms": 5}`),
		trace(t, `{"id": "t2", "input": "other", "output": "nope"}`),
	})
	ctx := context.Background()
	if got := rt.Run(ctx, mkCase(t, `{"source_trace_ids": ["t2"]}`)).Obs.Output; got != "nope" {
		t.Errorf("by id: %q", got)
	}
	if got := rt.Run(ctx, mkCase(t, "")).Obs.Output; got != "BK-1 is booked" {
		t.Errorf("by input: %q", got)
	}
	if rt.Run(ctx, mkCase(t, `{"input": "unknown"}`)).Error == "" {
		t.Error("unknown input should be an error")
	}
}

func TestCommandTargetRoundTrip(t *testing.T) {
	py := python(t)
	s := script(t, "agent.py", "import json,sys\nd=json.load(sys.stdin)\n"+
		"print(json.dumps({'output': 'echo ' + d['input'], 'tool_calls': [{'name': 't', 'arguments': {}}], 'cost_usd': 0.01}))\n")
	ct, err := targets.NewCommand(py+" "+s, time.Minute, targets.ToolsLive, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := ct.Run(context.Background(), mkCase(t, ""))
	if r.Error != "" || r.Obs.Output != "echo where is BK-1?" || *r.Obs.CostUSD != 0.01 {
		t.Fatalf("r = %+v", r)
	}
	if r.Obs.LatencyMs == nil { // wall time filled in when the agent reports none
		t.Error("no wall-time latency")
	}
}

func TestCommandTargetErrors(t *testing.T) {
	py := python(t)
	run := func(cmd string, timeout time.Duration) string {
		ct, err := targets.NewCommand(cmd, timeout, targets.ToolsLive, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ct.Run(context.Background(), mkCase(t, "")).Error
	}
	for _, tc := range []struct {
		body, want string
		timeout    time.Duration
	}{
		{"print('not json')\n", "invalid JSON", time.Minute},
		{"import sys\nsys.stderr.write('boom')\nsys.exit(3)\n", "exit status 3): boom", time.Minute},
		{"import time\ntime.sleep(5)\n", "timed out", 200 * time.Millisecond},
		{"import json\nprint(json.dumps({'tool_calls': []}))\n", "'output' must be a string", time.Minute},
	} {
		if got := run(py+" "+script(t, "a.py", tc.body), tc.timeout); !strings.Contains(got, tc.want) {
			t.Errorf("%q: error = %q, want %q", tc.body, got, tc.want)
		}
	}
	if got := run("/no/such/binary", time.Minute); !strings.Contains(got, "exit status 127") {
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
		r, err := Case(context.Background(), mkCase(t, ""), newFixed(tc.output, tc.err), nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.Passed != tc.pass || r.FailedBy != tc.failedBy {
			t.Errorf("%+v: passed %v failed_by %q", tc, r.Passed, r.FailedBy)
		}
		if r.Error != tc.err {
			t.Errorf("error = %v", r.Error)
		}
	}
}

func TestGraderOnlyRunsAfterChecksPass(t *testing.T) {
	var calls []string
	g := func(_ context.Context, c *schema.Case, _ checks.Observation) (*schema.Verdict, error) {
		calls = append(calls, c.ID)
		return &schema.Verdict{Verdict: "fail", Reason: "rude"}, nil
	}
	c := mkCase(t, `{"rubric": "polite"}`)
	r, _ := Case(context.Background(), c, newFixed("nothing", ""), g)
	if r.FailedBy != "checks" || len(calls) != 0 {
		t.Fatalf("r = %+v calls = %v", r, calls)
	}
	r, _ = Case(context.Background(), c, newFixed("BK-1 ok", ""), g)
	if r.FailedBy != "grader" || r.Grader.Reason != "rude" || strings.Join(calls, ",") != "c1" {
		t.Fatalf("r = %+v calls = %v", r, calls)
	}
}

func TestRubricOnlyCaseWithoutGraderIsSkipped(t *testing.T) {
	c := decode[schema.Case](t, `{"id": "c", "input": "x", "rubric": "polite"}`, "")
	r, _ := Case(context.Background(), c, newFixed("hi", ""), nil)
	if !r.Skipped || r.Passed {
		t.Fatalf("r = %+v", r)
	}
	if s := Summarize([]*schema.RunRecord{r}); s.N != 0 {
		t.Errorf("n = %d", s.N)
	}
}

func TestOnlyApprovedFilter(t *testing.T) {
	cases := []*schema.Case{mkCase(t, `{"id": "a", "status": "approved"}`), mkCase(t, `{"id": "b"}`)}
	recs, err := Suite(context.Background(), cases, newFixed("BK-1", ""), nil, true)
	if err != nil || len(recs) != 1 || recs[0].CaseID != "a" {
		t.Fatalf("recs = %v err = %v", recs, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Suite(ctx, cases, newFixed("BK-1", ""), nil, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestSummaryAndWriteLoad(t *testing.T) {
	recs := []*schema.RunRecord{
		{CaseID: "a", Category: "x", Passed: true, LatencyMs: f(100), CostUSD: f(0.01)},
		{CaseID: "b", Category: "x", Passed: false, LatencyMs: f(300), CostUSD: f(0.03), FailedBy: "checks"},
		{CaseID: "c", Category: "y", Passed: true, LatencyMs: f(200)},
	}
	dir := filepath.Join(t.TempDir(), "run")
	s, err := Write(dir, recs, Meta{Target: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if s.PassRate != 0.6667 {
		t.Errorf("pass_rate = %v", s.PassRate)
	}
	if c := s.Categories["x"]; c != (CatStat{N: 2, Passed: 1, PassRate: 0.5}) {
		t.Errorf("x = %+v", c)
	}
	if s.Latency.P95 != 300 || s.Cost.MeanPerCase != 0.02 {
		t.Errorf("latency = %+v cost = %+v", s.Latency, s.Cost)
	}
	if len(s.FailedBy) != 1 || s.FailedBy["checks"] != 1 {
		t.Errorf("failed_by = %v", s.FailedBy)
	}
	text, _ := os.ReadFile(filepath.Join(dir, "summary.json"))
	var back0 map[string]any
	json.Unmarshal(text, &back0)
	if back0["target"] != "test" || back0["evalmint_version"] != nil {
		t.Errorf("summary = %v", back0)
	}
	back, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(recs, back) {
		t.Errorf("records differ:\n%+v\n%+v", recs, back)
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
	if sha := GitSHA(); sha != "" {
		t.Errorf("GitSHA() = %v, want nil when git fails", sha)
	}
}

// fakeAgent writes its stdin and EVALMINT_TOOLS to dir and prints reply.
func fakeAgent(t *testing.T, dir, reply string) string {
	t.Helper()
	p := filepath.Join(dir, "reply.json")
	if err := os.WriteFile(p, []byte(reply), 0o644); err != nil {
		t.Fatal(err)
	}
	return "cat > " + filepath.Join(dir, "stdin.json") + "; echo $EVALMINT_TOOLS > " + filepath.Join(dir, "env") + "; cat " + p
}

func TestToolFixturesOnStdinAndOffTrace(t *testing.T) {
	c := mkCase(t, `{"tool_fixtures": [{"name": "lookup", "args": {"id": "BK-1"}, "result": "{\"ok\": true}"}]}`)
	for _, tc := range []struct {
		mode        targets.ToolMode
		call        string
		offTrace    bool
		wantPayload string
	}{
		{targets.ToolsReplay, `{"name": "lookup", "arguments": {"id": "BK-1"}}`, false, `"tool_fixtures":[{"name":"lookup","args":{"id":"BK-1"},"result":"{\"ok\": true}"}]`},
		{targets.ToolsReplay, `{"name": "lookup", "arguments": {"id": "BK-2"}, "error": true}`, true, `"tool_fixtures"`},
		{targets.ToolsLive, `{"name": "lookup", "arguments": {"id": "BK-2"}}`, false, ""},
	} {
		dir := t.TempDir()
		ct, err := targets.NewCommand(fakeAgent(t, dir, `{"output": "BK-1", "tool_calls": [`+tc.call+`]}`), time.Minute, tc.mode, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Case(context.Background(), c, ct, nil)
		if err != nil || r.Error != "" || r.OffTrace != tc.offTrace {
			t.Errorf("%s %s: record %+v, err %v", tc.mode, tc.call, r, err)
		}
		stdin, _ := os.ReadFile(filepath.Join(dir, "stdin.json"))
		env, _ := os.ReadFile(filepath.Join(dir, "env"))
		if strings.TrimSpace(string(env)) != string(tc.mode) {
			t.Errorf("EVALMINT_TOOLS = %q, want %s", env, tc.mode)
		}
		if tc.wantPayload == "" && strings.Contains(string(stdin), "tool_fixtures") {
			t.Errorf("live mode sent fixtures: %s", stdin)
		}
		if !strings.Contains(string(stdin), tc.wantPayload) {
			t.Errorf("stdin = %s, want %s", stdin, tc.wantPayload)
		}
	}
}

func TestReplayModeSendsEmptyFixturesAndCountsOffTrace(t *testing.T) {
	dir := t.TempDir()
	ct, _ := targets.NewCommand(fakeAgent(t, dir, `{"output": "BK-1", "tool_calls": [{"name": "refund"}]}`), time.Minute, targets.ToolsReplay, nil)
	r, _ := Case(context.Background(), mkCase(t, ""), ct, nil)
	stdin, _ := os.ReadFile(filepath.Join(dir, "stdin.json"))
	if !strings.Contains(string(stdin), `"tool_fixtures":[]`) || !r.OffTrace {
		t.Errorf("stdin %s, off-trace %v", stdin, r.OffTrace)
	}
	if s := Summarize([]*schema.RunRecord{r, {CaseID: "b", Passed: true}}); s.OffTrace != 1 {
		t.Errorf("summary off_trace = %d", s.OffTrace)
	}
	if _, err := targets.NewCommand("x", time.Minute, "maybe", nil); err == nil {
		t.Error("bad tool mode accepted")
	}
}
