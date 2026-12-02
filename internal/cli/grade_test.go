package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// echoAgent is a shell command target that ignores stdin and returns a fixed reply, so
// grader tests need no python and no real agent.
const echoAgent = `cat >/dev/null; printf '%s' '{"output":"hi there","tool_calls":[]}'`

// graderServer returns an OpenAI-compatible endpoint that always answers with verdict.
func graderServer(t *testing.T, verdict string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content, _ := json.Marshal(map[string]string{"verdict": verdict, "reason": "test"})
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}],`+
			`"usage":{"prompt_tokens":2000,"completion_tokens":100}}`, mustJSON(content))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func mustJSON(b []byte) string {
	q, _ := json.Marshal(string(b))
	return string(q)
}

// writeCase writes a one-line cases.jsonl and returns its path.
func writeCase(t *testing.T, cases ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cases.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(cases, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// graderCfg writes an evalmint.toml with a [grader] pointing at baseURL.
func graderCfg(t *testing.T, baseURL string, maxUSD, inPrice float64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "evalmint.toml")
	body := fmt.Sprintf("[grader]\nbase_url = %q\nmodel = \"judge\"\nmax_usd = %v\ninput_price_per_1k = %v\n",
		baseURL+"/v1", maxUSD, inPrice)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGradeScoresRubricCases(t *testing.T) {
	srv := graderServer(t, "pass")
	cases := writeCase(t, `{"id":"g1","input":"hi","status":"approved","rubric":"must greet"}`)
	conf := graderCfg(t, srv.URL, 1.0, 0)
	out := filepath.Join(t.TempDir(), "run")
	_, _, errs := cli("run", "--cases", cases, "--command", echoAgent, "--out", out, "--config", conf, "--grade")
	if !strings.Contains(errs, "grader: 1 case(s) graded with judge") {
		t.Errorf("stderr: %s", errs)
	}
	recs := read(t, filepath.Join(out, "records.jsonl"))
	if !strings.Contains(recs, `"verdict":"pass"`) || !strings.Contains(recs, `"passed":true`) {
		t.Errorf("records: %s", recs)
	}
}

func TestGradeFailVerdictFailsCase(t *testing.T) {
	srv := graderServer(t, "fail")
	cases := writeCase(t, `{"id":"g1","input":"hi","status":"approved","rubric":"must greet"}`)
	conf := graderCfg(t, srv.URL, 1.0, 0)
	out := filepath.Join(t.TempDir(), "run")
	mustCLI(t, 0, "run", "--cases", cases, "--command", echoAgent, "--out", out, "--config", conf, "--grade")
	recs := read(t, filepath.Join(out, "records.jsonl"))
	if !strings.Contains(recs, `"failed_by":"grader"`) {
		t.Errorf("records: %s", recs)
	}
}

func TestGradeNeedsGraderConfig(t *testing.T) {
	cases := writeCase(t, `{"id":"g1","input":"hi","status":"approved","rubric":"must greet"}`)
	out := filepath.Join(t.TempDir(), "run")
	_, _, errs := cli("run", "--cases", cases, "--command", echoAgent, "--out", out, "--grade")
	if !strings.Contains(errs, "[grader] base_url and model") {
		t.Errorf("stderr: %s", errs)
	}
}

func TestGradeNoRubricFailsFast(t *testing.T) {
	srv := graderServer(t, "pass")
	cases := writeCase(t, `{"id":"g1","input":"hi","status":"approved","checks":[{"type":"contains","value":"hi"}]}`)
	conf := graderCfg(t, srv.URL, 1.0, 0)
	out := filepath.Join(t.TempDir(), "run")
	_, _, errs := cli("run", "--cases", cases, "--command", echoAgent, "--out", out, "--config", conf, "--grade")
	if !strings.Contains(errs, "no case to run has a rubric") {
		t.Errorf("stderr: %s", errs)
	}
}

func TestGradeStopsAtSpendCap(t *testing.T) {
	srv := graderServer(t, "pass")
	// Two rubric cases; price makes one call cost $2, cap is $0.001: the second call is refused.
	cases := writeCase(t,
		`{"id":"g1","input":"hi","status":"approved","rubric":"must greet"}`,
		`{"id":"g2","input":"hi","status":"approved","rubric":"must greet"}`)
	conf := graderCfg(t, srv.URL, 0.001, 1.0)
	out := filepath.Join(t.TempDir(), "run")
	_, _, errs := cli("run", "--cases", cases, "--command", echoAgent, "--out", out, "--config", conf, "--grade")
	if !strings.Contains(errs, "spend cap") {
		t.Errorf("stderr: %s", errs)
	}
}

func TestGraderConfigStaysStrict(t *testing.T) {
	cases := writeCase(t, `{"id":"g1","input":"hi","status":"approved","rubric":"x"}`)
	p := filepath.Join(t.TempDir(), "bad.toml")
	os.WriteFile(p, []byte("[grader]\nbase_url = \"http://x/v1\"\nmodl = \"typo\"\n"), 0o644)
	out := filepath.Join(t.TempDir(), "run")
	_, _, errs := cli("run", "--cases", cases, "--command", echoAgent, "--out", out, "--config", p, "--grade")
	if !strings.Contains(errs, "unknown") {
		t.Errorf("stderr: %s", errs)
	}
}
