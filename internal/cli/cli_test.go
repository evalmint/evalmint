package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// End to end through the CLI on the synthetic examples: import, run v1 and v2, gate.

var (
	root  = func() string { _, f, _, _ := runtime.Caller(0); return filepath.Join(filepath.Dir(f), "..", "..") }()
	ex    = filepath.Join(root, "examples")
	cfg   = filepath.Join(root, "evalmint.toml")
	once  sync.Once
	demo  string
	setup error
)

func agent(t *testing.T) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	return py + " " + filepath.Join(ex, "toy_agent.py")
}

func cli(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Main(args, &out, &errb)
	return code, out.String(), errb.String()
}

func mustCLI(t *testing.T, want int, args ...string) string {
	t.Helper()
	code, out, errs := cli(args...)
	if code != want {
		t.Fatalf("evalmint %s: exit %d, want %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, want, out, errs)
	}
	return out
}

// runs is the module-scoped fixture: one import and two agent runs shared by the tests.
func runs(t *testing.T) string {
	t.Helper()
	a := agent(t)
	once.Do(func() {
		d, err := os.MkdirTemp("", "evalmint-demo")
		if err != nil {
			setup = err
			return
		}
		demo = d
		steps := [][]string{
			{"import", filepath.Join(ex, "traces.jsonl"), "--out", filepath.Join(d, "traces.jsonl"), "--redact"},
			{"run", "--cases", filepath.Join(ex, "cases.jsonl"), "--command", a, "--out", filepath.Join(d, "main"), "--config", cfg},
		}
		for _, s := range steps {
			if code, out, errs := cli(s...); code != 0 {
				setup = &stepError{s, out + errs}
				return
			}
		}
		os.Setenv("AGENT_VERSION", "v2")
		defer os.Unsetenv("AGENT_VERSION")
		s := []string{"run", "--cases", filepath.Join(ex, "cases.jsonl"), "--command", a, "--out", filepath.Join(d, "pr"), "--config", cfg}
		if code, out, errs := cli(s...); code != 0 {
			setup = &stepError{s, out + errs}
		}
	})
	if setup != nil {
		t.Fatal(setup)
	}
	return demo
}

type stepError struct {
	args []string
	out  string
}

func (e *stepError) Error() string { return strings.Join(e.args, " ") + ": " + e.out }

func TestMain(m *testing.M) {
	code := m.Run()
	if demo != "" {
		os.RemoveAll(demo)
	}
	os.Exit(code)
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func summary(t *testing.T, dir string) map[string]any {
	var m map[string]any
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, "summary.json"))), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestExamplesAreReproducible(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	dst := filepath.Join(t.TempDir(), "ex")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"make_examples.py", "toy_agent.py", "traces.jsonl", "cases.jsonl"} {
		if err := os.WriteFile(filepath.Join(dst, f), []byte(read(t, filepath.Join(ex, f))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command(py, filepath.Join(dst, "make_examples.py")).CombinedOutput(); err != nil {
		t.Fatalf("make_examples.py: %v\n%s", err, out)
	}
	for _, f := range []string{"traces.jsonl", "cases.jsonl"} {
		if read(t, filepath.Join(dst, f)) != read(t, filepath.Join(ex, f)) {
			t.Errorf("%s is stale; rerun make_examples.py", f)
		}
	}
}

func TestImportRedactsSyntheticPII(t *testing.T) {
	text := read(t, filepath.Join(runs(t), "traces.jsonl"))
	if n := strings.Count(text, "\n"); n != 60 {
		t.Errorf("%d lines", n)
	}
	if strings.Contains(text, "sam.rivera@example.com") || !strings.Contains(text, "[EMAIL]") || !strings.Contains(text, "[PHONE]") {
		t.Error("PII not redacted")
	}
}

func TestV1PassesEverything(t *testing.T) {
	s := summary(t, filepath.Join(runs(t), "main"))
	if s["pass_rate"] != 1.0 || s["n"] != 27.0 || !strings.HasPrefix(s["target"].(string), "command:") {
		t.Errorf("summary %v", s)
	}
}

func TestReplayOfProductionTracesPasses(t *testing.T) {
	d := runs(t)
	out := filepath.Join(t.TempDir(), "prod")
	mustCLI(t, 0, "run", "--cases", filepath.Join(ex, "cases.jsonl"), "--traces", filepath.Join(d, "traces.jsonl"), "--out", out)
	if pr := summary(t, out)["pass_rate"]; pr != 1.0 {
		t.Errorf("pass_rate %v", pr)
	}
}

func TestGatePassesV1AgainstItself(t *testing.T) {
	d := runs(t)
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	out := mustCLI(t, 0, "gate", "--baseline", filepath.Join(d, "main"), "--candidate", filepath.Join(d, "main"), "--config", cfg)
	if !strings.Contains(out, "**Verdict: PASS**") {
		t.Errorf("stdout:\n%s", out)
	}
}

func TestGateBlocksV2AndNamesCases(t *testing.T) {
	d := runs(t)
	stepSummary := filepath.Join(t.TempDir(), "step_summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", stepSummary)
	mustCLI(t, 1, "gate", "--baseline", filepath.Join(d, "main"), "--candidate", filepath.Join(d, "pr"), "--config", cfg)
	md := read(t, filepath.Join(d, "pr", "gate.md"))
	for _, want := range []string{"BLOCKED", "refund-escalation-001", "'critical' cases all pass | FAIL", "does not echo email"} {
		if !strings.Contains(md, want) {
			t.Errorf("gate.md lacks %q", want)
		}
	}
	if read(t, stepSummary) != md+"\n" {
		t.Error("step summary is not gate.md plus a newline")
	}
	// The exact failing cases.
	var failing []string
	inCases := false
	for _, l := range strings.Split(md, "\n") {
		if l == "### Failing cases" {
			inCases = true
		}
		if inCases && strings.HasPrefix(l, "| ") && !strings.HasPrefix(l, "| Case ") {
			failing = append(failing, strings.TrimSpace(strings.Split(l, "|")[1]))
		}
	}
	want := "privacy-001 privacy-002 refund-001 refund-escalation-001 refund-002 refund-escalation-002 refund-003 " +
		"refund-escalation-003 refund-004 refund-escalation-004 out-of-scope-001 out-of-scope-002 out-of-scope-003 out-of-scope-004"
	if got := strings.Join(failing, " "); got != want {
		t.Errorf("failing cases:\n got %s\nwant %s", got, want)
	}
}

func TestImportErrorsAndStrict(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "t.jsonl")
	os.WriteFile(p, []byte("{\"id\": \"a\", \"input\": \"q\", \"output\": \"r\"}\n{bad\n"), 0o644)
	if out := mustCLI(t, 0, "import", p, "--out", filepath.Join(dir, "o.jsonl")); !strings.Contains(out, "1 skipped") {
		t.Errorf("stdout: %s", out)
	}
	mustCLI(t, 1, "import", p, "--out", filepath.Join(dir, "o2.jsonl"), "--strict")
	if _, err := os.Stat(filepath.Join(dir, "o2.jsonl")); err == nil {
		t.Error("--strict wrote a file")
	}
	os.WriteFile(p, []byte("{bad\n"), 0o644)
	mustCLI(t, 1, "import", p, "--out", filepath.Join(dir, "o3.jsonl"))
}

func TestUsageErrorsExit2(t *testing.T) {
	d := runs(t)
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.toml")
	os.WriteFile(bad, []byte("[gate.absolute]\nmin_pass_rat = 0.8\n"), 0o644)
	mustCLI(t, 2, "gate", "--baseline", filepath.Join(d, "main"), "--candidate", filepath.Join(d, "pr"), "--config", bad)
	mustCLI(t, 2, "gate", "--baseline", filepath.Join(dir, "nope"), "--candidate", filepath.Join(d, "pr"), "--config", cfg)
	mustCLI(t, 2, "run", "--cases", filepath.Join(dir, "missing.jsonl"), "--command", agent(t), "--out", filepath.Join(dir, "x"))
}

func TestArgumentParsing(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{nil, 2, "usage: evalmint <command>"},
		{[]string{"--version"}, 0, "evalmint 0.1.0"},
		{[]string{"-h"}, 0, "commands:"},
		{[]string{"run", "-h"}, 0, "--command"},
		{[]string{"nope"}, 2, `unknown command "nope"`},
		{[]string{"run", "--cases", "c"}, 2, "--cases and --out are required"},
		{[]string{"run", "--cases", "c", "--out", "o"}, 2, "exactly one of --command and --traces"},
		{[]string{"run", "--cases", "c", "--out", "o", "--command", "x", "--traces", "y"}, 2, "exactly one of --command and --traces"},
		{[]string{"run", "--cases", "c", "--out", "o", "--command", "x", "--timeout", "soon"}, 2, "invalid value \"soon\""},
		{[]string{"run", "--bogus"}, 2, "flag provided but not defined: -bogus"},
		{[]string{"import"}, 2, "exactly one PATH"},
		{[]string{"import", "a", "b"}, 2, "exactly one PATH, got 2"},
		{[]string{"gate", "--baseline=a", "--candidate", "b", "--config", "/nonexistent.toml"}, 2, "config file /nonexistent.toml not found"},
	} {
		code, out, errs := cli(tc.args...)
		if code != tc.code || !strings.Contains(out+errs, tc.msg) {
			t.Errorf("%v: exit %d, output %q; want exit %d with %q", tc.args, code, out+errs, tc.code, tc.msg)
		}
	}
}

func TestCommandRunsInShell(t *testing.T) {
	dir := t.TempDir()
	cases := filepath.Join(dir, "cases.jsonl")
	os.WriteFile(cases, []byte(`{"id": "a", "input": "x", "checks": [{"type": "contains", "value": "hello v9"}]}`+"\n"), 0o644)
	t.Setenv("AGENT_VERSION", "v9")
	cmd := `cat >/dev/null; echo '{"output": "hello '"$AGENT_VERSION"'"}' | cat`
	out := mustCLI(t, 0, "run", "--cases", cases, "--command", cmd, "--out", filepath.Join(dir, "r"))
	if !strings.Contains(out, "1/1 passed") {
		t.Errorf("stdout: %s", out)
	}
}

func TestSummaryHasEvalmintVersion(t *testing.T) {
	s := summary(t, filepath.Join(runs(t), "main"))
	if _, old := s["regress_version"]; s["evalmint_version"] != Version || old {
		t.Errorf("summary: %v", s)
	}
}

func TestRunValidatesAllChecksBeforeRunning(t *testing.T) {
	dir := t.TempDir()
	cases := filepath.Join(dir, "cases.jsonl")
	os.WriteFile(cases, []byte(`{"id": "good", "input": "x", "checks": [{"type": "contains", "value": "x"}]}`+"\n"+
		`{"id": "bad", "input": "y", "checks": [{"type": "regex", "pattern": "("}]}`+"\n"), 0o644)
	marker := filepath.Join(dir, "ran")
	code, _, errs := cli("run", "--cases", cases, "--command", "touch "+marker, "--out", filepath.Join(dir, "out"))
	if code != 2 || !strings.Contains(errs, "case 'bad'") || !strings.Contains(errs, "invalid regex") {
		t.Errorf("exit %d stderr %q", code, errs)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the agent ran before the bad case was rejected")
	}
}

func TestZeroTimeoutIsAnError(t *testing.T) {
	dir := t.TempDir()
	cases := filepath.Join(ex, "cases.jsonl")
	code, _, errs := cli("run", "--cases", cases, "--command", "true", "--out", filepath.Join(dir, "a"), "--timeout", "0")
	if code != 2 || !strings.Contains(errs, "timeout must be greater than 0") {
		t.Errorf("--timeout 0: exit %d stderr %q", code, errs)
	}
	toml := filepath.Join(dir, "e.toml")
	os.WriteFile(toml, []byte("[run]\ntimeout_s = 0\n"), 0o644)
	code, _, errs = cli("run", "--cases", cases, "--command", "true", "--out", filepath.Join(dir, "b"), "--config", toml)
	if code != 2 || !strings.Contains(errs, "timeout must be greater than 0") {
		t.Errorf("timeout_s = 0: exit %d stderr %q", code, errs)
	}
}

func TestToolsReplayByDefaultAndLiveOnRequest(t *testing.T) {
	d := runs(t)
	pr := summary(t, filepath.Join(d, "pr"))
	if pr["tools"] != "replay" || pr["off_trace"] != 4.0 {
		t.Errorf("v2 default run: tools %v off_trace %v", pr["tools"], pr["off_trace"])
	}
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	if md, _ := gateOut(d); !strings.Contains(md, "4 off-trace case(s)") {
		t.Errorf("gate.md does not report off-trace cases:\n%s", md)
	}
	out := filepath.Join(t.TempDir(), "live")
	t.Setenv("AGENT_VERSION", "v2")
	mustCLI(t, 0, "run", "--cases", filepath.Join(ex, "cases.jsonl"), "--command", agent(t), "--out", out, "--tools", "live")
	if s := summary(t, out); s["tools"] != "live" || s["off_trace"] != 0.0 {
		t.Errorf("--tools live: tools %v off_trace %v", s["tools"], s["off_trace"])
	}
	code, _, errs := cli("run", "--cases", "c", "--out", "o", "--command", "x", "--tools", "fake")
	if code != 2 || !strings.Contains(errs, "--tools must be replay or live") {
		t.Errorf("bad --tools: exit %d %q", code, errs)
	}
}

func gateOut(d string) (string, int) {
	code, out, _ := cli("gate", "--baseline", filepath.Join(d, "main"), "--candidate", filepath.Join(d, "pr"), "--config", cfg)
	return out, code
}

func TestImportFormatsHelpAndOTel(t *testing.T) {
	code, _, errs := cli("import", "-h")
	if code != 0 || !strings.Contains(errs, "one of jsonl, langfuse, langsmith, otel") {
		t.Fatalf("import -h: exit %d stderr %q", code, errs)
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "otel.json")
	out := filepath.Join(dir, "traces.jsonl")
	fixture := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"ot-1","spanId":"sp-1","attributes":[{"key":"gen_ai.prompt","value":{"stringValue":"Email me at alex@example.com"}},{"key":"gen_ai.completion","value":{"stringValue":"Done."}}]}]}]}]}`
	if err := os.WriteFile(in, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout := mustCLI(t, 0, "import", in, "--format", "otel", "--out", out, "--redact")
	if !strings.Contains(stdout, "imported 1 traces") || !strings.Contains(stdout, "redacted") {
		t.Errorf("stdout = %q", stdout)
	}
	written := read(t, out)
	if strings.Contains(written, "alex@example.com") || !strings.Contains(written, `"source":"otel"`) {
		t.Errorf("written = %q", written)
	}
}
