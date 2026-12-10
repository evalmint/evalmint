package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/evalmint/evalmint/internal/schema"
)

func cliWithInput(stdin string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := MainWithInput(context.Background(), args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func TestCasesApproveByIDAndAll(t *testing.T) {
	p := writeCase(t,
		`{"id":"c1","input":"a","status":"draft","checks":[{"type":"contains","value":"a"}]}`,
		`{"id":"c2","input":"b","status":"draft","checks":[{"type":"contains","value":"b"}]}`,
		`{"id":"c3","input":"c","status":"approved","checks":[{"type":"contains","value":"c"}]}`,
	)
	out := mustCLI(t, 0, "cases", "approve", "--cases", p, "c1", "c3")
	if !strings.Contains(out, "approved 1 case(s) (1 already approved)") {
		t.Errorf("stdout: %s", out)
	}
	cases, err := schema.LoadCases(p)
	if err != nil {
		t.Fatal(err)
	}
	if cases[0].Status != "approved" || cases[1].Status != "draft" || cases[2].Status != "approved" {
		t.Errorf("statuses after id approve: %s %s %s", cases[0].Status, cases[1].Status, cases[2].Status)
	}

	// Approve remaining with --all into a separate --out file.
	outFile := filepath.Join(t.TempDir(), "approved.jsonl")
	out = mustCLI(t, 0, "cases", "approve", "--cases", p, "--all", "--out", outFile)
	if !strings.Contains(out, "approved 1 case(s) (2 already approved)") {
		t.Errorf("stdout: %s", out)
	}
	// Original file still has c2 as draft; outFile has all approved.
	orig, _ := schema.LoadCases(p)
	if orig[1].Status != "draft" {
		t.Errorf("original file modified when --out was given")
	}
	updated, _ := schema.LoadCases(outFile)
	for _, c := range updated {
		if c.Status != "approved" {
			t.Errorf("%s status = %s, want approved", c.ID, c.Status)
		}
	}
}

func TestCasesApproveErrors(t *testing.T) {
	p := writeCase(t, `{"id":"c1","input":"a","status":"draft","checks":[{"type":"contains","value":"a"}]}`)
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"cases"}, 2, "usage: evalmint cases"},
		{[]string{"cases", "-h"}, 0, "approve"},
		{[]string{"cases", "nope"}, 2, `unknown subcommand "nope"`},
		{[]string{"cases", "approve"}, 2, "--cases is required"},
		{[]string{"cases", "approve", "--cases", p}, 2, "give --all or at least one case ID"},
		{[]string{"cases", "approve", "--cases", p, "--all", "c1"}, 2, "not both"},
		{[]string{"cases", "approve", "--cases", p, "c1", "missing-id"}, 2, "unknown case id(s): missing-id"},
	} {
		code, out, errs := cli(tc.args...)
		if code != tc.code || !strings.Contains(out+errs, tc.msg) {
			t.Errorf("%v: exit %d output %q; want exit %d with %q", tc.args, code, out+errs, tc.code, tc.msg)
		}
	}
	// Unknown ID must not have modified c1.
	cases, _ := schema.LoadCases(p)
	if cases[0].Status != "draft" {
		t.Error("file was modified despite unknown id error")
	}
}

func TestLabelInteractiveFlowWithTracesAndApprove(t *testing.T) {
	casesPath := writeCase(t,
		`{"id":"r1","input":"tell a joke","category":"tone","status":"draft","rubric":"politely declines","source_trace_ids":["t1"]}`,
		`{"id":"r2","input":"refund me","category":"refund","status":"draft","rubric":"escalates","source_trace_ids":["t2"]}`,
		`{"id":"r3","input":"status?","category":"booking","status":"draft","checks":[{"type":"contains","value":"ok"}],"source_trace_ids":["t3"]}`,
	)
	tracesPath := writeTraces(t,
		`{"id":"t1","input":"tell a joke","output":"I can only help with rentals.","tool_calls":[{"name":"check_scope","arguments":{}}]}`,
		`{"id":"t2","input":"refund me","output":"Sure, refunded!"}`,
		`{"id":"t3","input":"status?","output":"ok"}`,
	)

	// Invalid input "wat" triggers re-prompt, then p, f, s.
	code, stdout, stderr := cliWithInput("wat\np\nf\ns\n",
		"label", "--cases", casesPath, "--traces", tracesPath, "--approve")
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "enter p (pass)") {
		t.Errorf("expected re-prompt hint in stderr, got: %s", stderr)
	}
	if !strings.Contains(stdout, "Output: I can only help with rentals.") ||
		!strings.Contains(stdout, "Tools:  check_scope") ||
		!strings.Contains(stdout, "Rubric: politely declines") ||
		!strings.Contains(stdout, "labelled 2 case(s) (1 skipped, 0 cleared)") {
		t.Errorf("stdout:\n%s", stdout)
	}

	cases, err := schema.LoadCases(casesPath)
	if err != nil {
		t.Fatal(err)
	}
	if cases[0].Label != "pass" || cases[0].Status != "approved" {
		t.Errorf("r1: %+v", cases[0])
	}
	if cases[1].Label != "fail" || cases[1].Status != "approved" {
		t.Errorf("r2: %+v", cases[1])
	}
	if cases[2].Label != "" || cases[2].Status != "draft" {
		t.Errorf("r3: %+v", cases[2])
	}

	// Running again with --only-rubric finds nothing left to label.
	code, stdout, _ = cliWithInput("", "label", "--cases", casesPath, "--only-rubric")
	if code != 0 || !strings.Contains(stdout, "no cases to label") {
		t.Errorf("second label run: exit %d stdout %q", code, stdout)
	}

	// Running with --all allows clearing r1 and quitting immediately.
	code, stdout, _ = cliWithInput("c\nq\n", "label", "--cases", casesPath, "--all")
	if code != 0 || !strings.Contains(stdout, "0 skipped, 1 cleared") {
		t.Errorf("clear+quit: exit %d stdout %q", code, stdout)
	}
	cases, _ = schema.LoadCases(casesPath)
	if cases[0].Label != "" || cases[1].Label != "fail" {
		t.Errorf("after clear+quit: r1=%q r2=%q", cases[0].Label, cases[1].Label)
	}
}

func TestLabelWithRunDirAndUsageErrors(t *testing.T) {
	casesPath := writeCase(t, `{"id":"r1","input":"hi","status":"approved","rubric":"friendly"}`)
	runDir := t.TempDir()
	os.WriteFile(filepath.Join(runDir, "records.jsonl"),
		[]byte(`{"case_id":"r1","category":"general","passed":true,"output":"hello friend","tool_calls":[],"checks":[],"tags":[]}`+"\n"), 0o644)

	outPath := filepath.Join(t.TempDir(), "labelled.jsonl")
	code, stdout, stderr := cliWithInput("pass\n", "label", "--cases", casesPath, "--run", runDir, "--out", outPath)
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, "Output: hello friend") {
		t.Errorf("stdout: %s", stdout)
	}
	cases, _ := schema.LoadCases(outPath)
	if cases[0].Label != "pass" {
		t.Errorf("label = %q, want pass", cases[0].Label)
	}

	// Usage errors.
	code, _, stderr = cli("label")
	if code != 2 || !strings.Contains(stderr, "--cases is required") {
		t.Errorf("missing --cases: exit %d %q", code, stderr)
	}
	code, _, stderr = cli("label", "--cases", casesPath, "--traces", "a", "--run", "b")
	if code != 2 || !strings.Contains(stderr, "at most one of --traces and --run") {
		t.Errorf("both --traces and --run: exit %d %q", code, stderr)
	}
}
