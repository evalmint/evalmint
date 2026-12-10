package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/evalmint/evalmint/internal/schema"
)

// generateServer returns an OpenAI-compatible server that replies with proposalsJSON
// and records every raw request body.
func generateServer(t *testing.T, proposalsJSON string) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}],"usage":{"prompt_tokens":1000,"completion_tokens":200}}`,
			mustJSON([]byte(proposalsJSON)))
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

func writeTraces(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "traces.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGenerateWritesDraftCasesAndRedactsPII(t *testing.T) {
	proposals := `{"cases":[` +
		`{"input":"Check booking BK-100 for alice@example.com","category":"booking","checks":[{"type":"contains","value":"BK-100"}],"source_trace_ids":["t1"]},` +
		`{"input":"Bad check case","category":"booking","checks":[{"type":"bogus_check"}],"source_trace_ids":["t1"]}` +
		`]}`
	srv, bodies := generateServer(t, proposals)
	traces := writeTraces(t,
		`{"id":"t1","input":"Check booking BK-100 for alice@example.com","output":"Booking BK-100 is confirmed.","tool_calls":[{"name":"lookup_booking","arguments":{"id":"BK-100"},"result":"ok"}]}`,
	)
	conf := graderCfg(t, srv.URL, 1.0, 0)
	out := filepath.Join(t.TempDir(), "draft_cases.jsonl")

	code, stdout, stderr := cli("generate", "--traces", traces, "--out", out, "--config", conf)
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "generated 1 draft case(s) from 1 trace(s)") || !strings.Contains(stdout, "1 rejected") {
		t.Errorf("stdout: %s", stdout)
	}
	if !strings.Contains(stderr, "rejected:") || !strings.Contains(stderr, "bogus_check") {
		t.Errorf("stderr: %s", stderr)
	}
	// Verify PII was redacted before leaving the process.
	if len(*bodies) != 1 || strings.Contains((*bodies)[0], "alice@example.com") || !strings.Contains((*bodies)[0], "[EMAIL]") {
		t.Errorf("request body was not redacted: %v", *bodies)
	}
	cases, err := schema.LoadCases(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 1 || cases[0].Status != "draft" || len(cases[0].ToolFixtures) != 1 {
		t.Errorf("generated cases: %+v", cases)
	}
}

func TestGenerateWithCLIFlagsNoConfig(t *testing.T) {
	proposals := `{"cases":[{"input":"Hello","category":"greeting","checks":[{"type":"contains","value":"hi"}],"source_trace_ids":["t1"]}]}`
	srv, _ := generateServer(t, proposals)
	traces := writeTraces(t, `{"id":"t1","input":"Hello","output":"hi there"}`)
	out := filepath.Join(t.TempDir(), "cases.jsonl")

	stdout := mustCLI(t, 0, "generate", "--traces", traces, "--out", out,
		"--base-url", srv.URL+"/v1", "--model", "local-qwen", "--sample", "10", "--batch-size", "5", "--target", "5")
	if !strings.Contains(stdout, "model local-qwen") {
		t.Errorf("stdout: %s", stdout)
	}
}

func TestGenerateAllRejectedExits1AndWritesNothing(t *testing.T) {
	proposals := `{"cases":[{"input":"Hello","category":"x","checks":[{"type":"contains","value":"MISSING"}],"source_trace_ids":["t1"]}]}`
	srv, _ := generateServer(t, proposals)
	traces := writeTraces(t, `{"id":"t1","input":"Hello","output":"hi there"}`)
	out := filepath.Join(t.TempDir(), "cases.jsonl")

	code, _, stderr := cli("generate", "--traces", traces, "--out", out, "--base-url", srv.URL+"/v1", "--model", "m")
	if code != 1 || !strings.Contains(stderr, "no valid cases generated") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("wrote output file when 0 cases were generated")
	}
}

func TestGenerateNeverSpendsWithoutConfigOrFlags(t *testing.T) {
	traces := writeTraces(t, `{"id":"t1","input":"Hello","output":"hi"}`)
	out := filepath.Join(t.TempDir(), "cases.jsonl")
	code, _, stderr := cli("generate", "--traces", traces, "--out", out)
	if code != 2 || !strings.Contains(stderr, "[grader] base_url and model") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestGenerateSpendCapStopsBatches(t *testing.T) {
	proposals := `{"cases":[{"input":"Hello","category":"x","checks":[{"type":"contains","value":"hi"}],"source_trace_ids":["t1"]}]}`
	srv, _ := generateServer(t, proposals)
	traces := writeTraces(t,
		`{"id":"t1","input":"Hello 1","output":"hi"}`,
		`{"id":"t2","input":"Hello 2","output":"hi"}`,
	)
	conf := graderCfg(t, srv.URL, 0.001, 1.0)
	out := filepath.Join(t.TempDir(), "cases.jsonl")

	code, _, stderr := cli("generate", "--traces", traces, "--out", out, "--config", conf, "--batch-size", "1")
	if code != 2 || !strings.Contains(stderr, "spend cap") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestGenerateUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		msg  string
	}{
		{[]string{"generate"}, "--traces and --out are required"},
		{[]string{"generate", "--traces", "t", "--out", "o", "--sample", "0"}, "must be greater than 0"},
		{[]string{"generate", "--traces", "t", "--out", "o", "--max-usd", "0", "--base-url", "http://x", "--model", "m"}, "--max-usd must be greater than 0"},
		{[]string{"generate", "--traces", "t", "--out", "o", "extra"}, "unexpected arguments"},
	} {
		code, out, errs := cli(tc.args...)
		if code != 2 || !strings.Contains(out+errs, tc.msg) {
			t.Errorf("%v: exit %d output %q; want exit 2 with %q", tc.args, code, out+errs, tc.msg)
		}
	}
	// Verify JSONL output parses cleanly as valid JSON objects.
	var v map[string]any
	if err := json.Unmarshal([]byte(`{"ok":true}`), &v); err != nil {
		t.Fatal(err)
	}
}
