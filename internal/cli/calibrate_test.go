package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/evalmint/evalmint/internal/gate"
)

// scriptedGraderServer serves verdicts in order from a slice.
func scriptedGraderServer(t *testing.T, verdicts []string) *httptest.Server {
	t.Helper()
	var idx atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(idx.Add(1) - 1)
		v := "error"
		if i < len(verdicts) {
			v = verdicts[i]
		}
		content, _ := json.Marshal(map[string]string{"verdict": v, "reason": fmt.Sprintf("verdict %d", i)})
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}],"usage":{"prompt_tokens":500,"completion_tokens":50}}`,
			mustJSON(content))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCalibrateWritesJSONAndFeedsGate(t *testing.T) {
	// 20 labelled cases: 10 pass, 10 fail; grader agrees on all 20 -> agreement 1.0, kappa 1.0 (trusted).
	var caseLines, traceLines, verdicts []string
	for i := range 20 {
		label := "pass"
		if i >= 10 {
			label = "fail"
		}
		id := fmt.Sprintf("c-%02d", i+1)
		tid := fmt.Sprintf("t-%02d", i+1)
		caseLines = append(caseLines, fmt.Sprintf(
			`{"id":%q,"input":"q %d","status":"approved","rubric":"be helpful","label":%q,"source_trace_ids":[%q]}`,
			id, i, label, tid))
		traceLines = append(traceLines, fmt.Sprintf(`{"id":%q,"input":"q %d","output":"ans %d"}`, tid, i, i))
		verdicts = append(verdicts, label)
	}
	casesPath := writeCase(t, caseLines...)
	tracesPath := writeTraces(t, traceLines...)
	srv := scriptedGraderServer(t, verdicts)
	conf := graderCfg(t, srv.URL, 1.0, 0)
	calibPath := filepath.Join(t.TempDir(), "sub", "calibration.json")

	code, stdout, stderr := cli("calibrate", "--cases", casesPath, "--traces", tracesPath,
		"--config", conf, "--out", calibPath)
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if stderr != "" {
		t.Errorf("expected no warnings on 20 balanced cases, got stderr: %s", stderr)
	}
	if !strings.Contains(stdout, "agreement 100.0%, kappa 1.0000 (trusted)") {
		t.Errorf("stdout: %s", stdout)
	}

	// Verify calibration.json schema matches both gate.Calibration and full report fields.
	raw := read(t, calibPath)
	var gc gate.Calibration
	if err := json.Unmarshal([]byte(raw), &gc); err != nil {
		t.Fatal(err)
	}
	if gc.Agreement != 1.0 || gc.Kappa != 1.0 {
		t.Errorf("gate.Calibration = %+v", gc)
	}
	var full map[string]any
	if err := json.Unmarshal([]byte(raw), &full); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"n", "agreement", "kappa", "confusion", "label_balance", "warnings", "items", "model"} {
		if _, ok := full[key]; !ok {
			t.Errorf("calibration.json missing key %q: %s", key, raw)
		}
	}

	// End-to-end: feed calibration.json to gate with a grader-only failure -> must BLOCK.
	dir := t.TempDir()
	baseDir, candDir := filepath.Join(dir, "base"), filepath.Join(dir, "cand")
	os.MkdirAll(baseDir, 0o755)
	os.MkdirAll(candDir, 0o755)
	os.WriteFile(filepath.Join(baseDir, "records.jsonl"),
		[]byte(`{"case_id":"g1","category":"tone","passed":true,"output":"ok","tool_calls":[],"checks":[],"tags":[]}`+"\n"), 0o644)
	os.WriteFile(filepath.Join(candDir, "records.jsonl"),
		[]byte(`{"case_id":"g1","category":"tone","passed":false,"failed_by":"grader","output":"rude","tool_calls":[],"checks":[],"grader":{"verdict":"fail","reason":"rude"},"tags":[]}`+"\n"), 0o644)
	gateCfg := filepath.Join(dir, "evalmint.toml")
	os.WriteFile(gateCfg, []byte("[gate.absolute]\nmin_pass_rate = 1.0\n[gate.grader]\nmin_agreement = 0.85\nmin_kappa = 0.6\n"), 0o644)
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	// Without calibration: advisory -> PASS (exit 0).
	mustCLI(t, 0, "gate", "--baseline", baseDir, "--candidate", candDir, "--config", gateCfg)
	// With calibration.json from calibrate: trusted -> BLOCKED (exit 1).
	mustCLI(t, 1, "gate", "--baseline", baseDir, "--candidate", candDir, "--config", gateCfg, "--calibration", calibPath)
}

func TestCalibrateFromRunDirAndWarnings(t *testing.T) {
	casesPath := writeCase(t,
		`{"id":"r1","input":"a","status":"approved","rubric":"be nice","label":"pass"}`,
		`{"id":"r2","input":"b","status":"approved","rubric":"be nice","label":"fail"}`,
		`{"id":"r3","input":"c","status":"approved","checks":[{"type":"contains","value":"x"}]}`,
	)
	runDir := t.TempDir()
	os.WriteFile(filepath.Join(runDir, "records.jsonl"), []byte(
		`{"case_id":"r1","category":"general","passed":true,"output":"hello","tool_calls":[],"checks":[],"tags":[]}`+"\n"+
			`{"case_id":"r2","category":"general","passed":true,"output":"go away","tool_calls":[],"checks":[],"tags":[]}`+"\n",
	), 0o644)
	// Grader disagrees on r2 (says pass for both) -> agreement 0.5, kappa 0.0 -> not trusted.
	srv := scriptedGraderServer(t, []string{"pass", "pass"})
	out := filepath.Join(t.TempDir(), "calibration.json")

	code, stdout, stderr := cli("calibrate", "--cases", casesPath, "--run", runDir,
		"--base-url", srv.URL+"/v1", "--model", "local-judge", "--out", out)
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	if !strings.Contains(stdout, "agreement 50.0%, kappa 0.0000 (not trusted (advisory))") {
		t.Errorf("stdout: %s", stdout)
	}
	if !strings.Contains(stderr, "only 2 labelled rubric cases") || !strings.Contains(stderr, "fewer than 5 cases") {
		t.Errorf("expected calibration warnings on stderr, got: %s", stderr)
	}
}

func TestCalibrateErrors(t *testing.T) {
	unlabelled := writeCase(t, `{"id":"r1","input":"a","status":"approved","rubric":"be nice"}`)
	labelled := writeCase(t, `{"id":"r1","input":"a","status":"approved","rubric":"be nice","label":"pass","source_trace_ids":["missing"]}`)
	traces := writeTraces(t, `{"id":"other","input":"different","output":"x"}`)

	for _, tc := range []struct {
		args []string
		msg  string
	}{
		{[]string{"calibrate"}, "--cases is required"},
		{[]string{"calibrate", "--cases", labelled}, "exactly one of --traces and --run"},
		{[]string{"calibrate", "--cases", labelled, "--traces", traces, "--run", "d"}, "exactly one of --traces and --run"},
		{[]string{"calibrate", "--cases", labelled, "--traces", traces}, "[grader] base_url and model"},
		{[]string{"calibrate", "--cases", unlabelled, "--traces", traces, "--base-url", "http://x/v1", "--model", "m"}, "no labelled rubric cases"},
		{[]string{"calibrate", "--cases", labelled, "--traces", traces, "--base-url", "http://x/v1", "--model", "m"}, "no output found for labelled case 'r1'"},
	} {
		code, out, errs := cli(tc.args...)
		if code != 2 || !strings.Contains(out+errs, tc.msg) {
			t.Errorf("%v: exit %d output %q; want exit 2 with %q", tc.args, code, out+errs, tc.msg)
		}
	}
}
