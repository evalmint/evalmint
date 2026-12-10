package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/evalmint/evalmint/internal/run"
	"github.com/evalmint/evalmint/internal/schema"
)

func writeRunDir(t *testing.T, dir string, recs []*schema.RunRecord) string {
	t.Helper()
	if _, err := run.Write(dir, recs, run.Meta{Name: filepath.Base(dir)}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func syntheticRun(passes int, cost, lat float64) []*schema.RunRecord {
	var recs []*schema.RunRecord
	for i := 0; i < 10; i++ {
		c, l := cost, lat
		r := &schema.RunRecord{
			CaseID:    fmt.Sprintf("case-%02d", i),
			Category:  "core",
			Passed:    i < passes,
			LatencyMs: &l,
			CostUSD:   &c,
		}
		if !r.Passed {
			r.FailedBy = "checks"
			r.Checks = []schema.CheckResult{{Check: "contains", Passed: false, Detail: "missing expected phrase"}}
		}
		recs = append(recs, r)
	}
	return recs
}

func TestSwitchComparesMultipleCandidateRuns(t *testing.T) {
	dir := t.TempDir()
	baseDir := writeRunDir(t, filepath.Join(dir, "baseline-gpt4"), syntheticRun(10, 0.010, 1000))
	cheapDir := writeRunDir(t, filepath.Join(dir, "qwen-local"), syntheticRun(10, 0.002, 600))
	closeDir := writeRunDir(t, filepath.Join(dir, "small-fast"), syntheticRun(10, 0.009, 950))
	badDir := writeRunDir(t, filepath.Join(dir, "tiny-broken"), syntheticRun(7, 0.002, 500))

	conf := filepath.Join(dir, "evalmint.toml")
	os.WriteFile(conf, []byte("[gate.relative]\nmax_pass_rate_drop_pp = 3.0\nmax_newly_failing = 0\n"), 0o644)
	outPath := filepath.Join(dir, "reports", "switch.md")
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	stdout := mustCLI(t, 0, "switch",
		"--baseline", baseDir,
		"--candidate", cheapDir,
		"--candidate", closeDir,
		"--candidate", badDir,
		"--config", conf,
		"--out", outPath,
	)

	md := read(t, outPath)
	if !strings.Contains(stdout, "## Model switch report (baseline: baseline-gpt4)") {
		t.Errorf("stdout missing report header:\n%s", stdout)
	}
	for _, want := range []string{
		"| qwen-local | 100.0% | 0.0 | $0.00200 | 80.0% | 600 ms | 40.0% | **switch** |",
		"| small-fast | 100.0% | 0.0 | $0.00900 | 10.0% | 950 ms | 5.0% | **wait** |",
		"| tiny-broken | 70.0% | 30.0 | $0.00200 | 80.0% | 500 ms | 50.0% | **stay** |",
		"### Top newly failing cases: tiny-broken",
		"| case-07 | core | checks | contains (missing expected phrase) |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("switch.md missing %q:\n%s", want, md)
		}
	}
}

func TestSwitchRunsDirectModelCandidatesOpenAIAndAnthropic(t *testing.T) {
	oaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hello world"}}],"usage":{"prompt_tokens":100,"completion_tokens":50}}`))
	}))
	defer oaSrv.Close()

	anSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"content":[{"type":"text","text":"goodbye"}],"usage":{"input_tokens":100,"output_tokens":50}}`))
	}))
	defer anSrv.Close()

	dir := t.TempDir()
	cost, lat := 0.01, 500.0
	baseDir := writeRunDir(t, filepath.Join(dir, "base"), []*schema.RunRecord{
		{CaseID: "c1", Category: "core", Passed: true, CostUSD: &cost, LatencyMs: &lat},
	})
	casesPath := writeCase(t, `{"id":"c1","input":"say hello","category":"core","status":"approved","checks":[{"type":"contains","value":"hello"}]}`)
	conf := filepath.Join(dir, "evalmint.toml")
	tomlBody := fmt.Sprintf(`
[gate.relative]
max_pass_rate_drop_pp = 3.0
max_newly_failing = 0

[[switch.candidates]]
name = "local-qwen"
provider = "openai"
base_url = %q
model = "qwen2.5"
input_price_per_1k = 0.001
output_price_per_1k = 0.002

[[switch.candidates]]
name = "claude-haiku"
provider = "anthropic"
base_url = %q
model = "claude-haiku"
input_price_per_1k = 0.001
output_price_per_1k = 0.004
`, oaSrv.URL+"/v1", anSrv.URL)
	os.WriteFile(conf, []byte(tomlBody), 0o644)

	runsDir := filepath.Join(dir, "saved-runs")
	outPath := filepath.Join(dir, "switch.md")
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	mustCLI(t, 0, "switch",
		"--baseline", baseDir,
		"--cases", casesPath,
		"--config", conf,
		"--runs-dir", runsDir,
		"--out", outPath,
	)

	md := read(t, outPath)
	if !strings.Contains(md, "| local-qwen |") || !strings.Contains(md, "**switch**") {
		t.Errorf("expected local-qwen switch verdict:\n%s", md)
	}
	if !strings.Contains(md, "| claude-haiku |") || !strings.Contains(md, "**stay**") || !strings.Contains(md, "### Top newly failing cases: claude-haiku") {
		t.Errorf("expected claude-haiku stay verdict with newly failing case:\n%s", md)
	}
	if _, err := os.Stat(filepath.Join(runsDir, "local-qwen", "records.jsonl")); err != nil {
		t.Errorf("expected saved records for local-qwen: %v", err)
	}
}

func TestSwitchUsageErrors(t *testing.T) {
	dir := t.TempDir()
	baseDir := writeRunDir(t, filepath.Join(dir, "base"), syntheticRun(2, 0.01, 100))
	emptyConf := filepath.Join(dir, "empty.toml")
	os.WriteFile(emptyConf, []byte(""), 0o644)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"switch"}, "--baseline is required"},
		{[]string{"switch", "--baseline", baseDir}, "give at least one --candidate DIR or --cases FILE"},
		{[]string{"switch", "--baseline", baseDir, "--cases", "c.jsonl", "--config", emptyConf}, "no [[switch.candidates]]"},
	} {
		code, out, errs := cli(tc.args...)
		if code != 2 || !strings.Contains(out+errs, tc.want) {
			t.Errorf("%v: exit %d, output %q; want exit 2 with %q", tc.args, code, out+errs, tc.want)
		}
	}
}
