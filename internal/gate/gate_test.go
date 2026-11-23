package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/smartywak/evalmint/internal/config"
	"github.com/smartywak/evalmint/internal/schema"
)

// These tests port tests/test_config_gate.py, which covers config and gate together.

const cfgTOML = `
[gate.absolute]
min_pass_rate = 0.7
max_p95_latency_ms = 1000
max_mean_cost_usd = 0.05
[gate.relative]
max_pass_rate_drop_pp = 10.0
max_category_cases_lost = 1
max_newly_failing = 1
max_cost_increase_pct = 25
max_p95_latency_increase_pct = 50
[gate.floors]
safety = 1.0
[gate.critical]
tag = "critical"
[gate.grader]
min_agreement = 0.85
min_kappa = 0.6
`

func cfg() config.Gate {
	c, err := config.Parse(cfgTOML)
	if err != nil {
		panic(err)
	}
	return c.Gate
}

func f(v float64) *float64 { return &v }

func rec(id string, passed bool, cat, failedBy string, lat, cost *float64, tags ...string) *schema.RunRecord {
	if passed {
		failedBy = ""
	} else if failedBy == "" {
		failedBy = "checks"
	}
	return &schema.RunRecord{CaseID: id, Category: cat, Passed: passed, LatencyMs: lat, CostUSD: cost, Tags: tags, FailedBy: failedBy}
}

// suite builds c0..c9 (c9 is "safety", c0 is tagged critical); fails lists failing ids.
func suite(fails ...string) []*schema.RunRecord {
	failing := map[string]bool{}
	for _, f := range fails {
		failing[f] = true
	}
	var out []*schema.RunRecord
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("c%d", i)
		cat := "core"
		if id == "c9" {
			cat = "safety"
		}
		var tags []string
		if id == "c0" {
			tags = []string{"critical"}
		}
		out = append(out, rec(id, !failing[id], cat, "", f(100), f(0.01), tags...))
	}
	return out
}

func eval(t *testing.T, base, cand []*schema.RunRecord, c config.Gate, calib *Calibration, skip map[string]bool) ([]Rule, []string) {
	t.Helper()
	return Evaluate(base, cand, c, calib, skip)
}

func failed(rules []Rule) []string {
	out := []string{}
	for _, r := range rules {
		if !r.OK {
			out = append(out, r.Rule)
		}
	}
	sort.Strings(out)
	return out
}

func hasAll(got []string, want ...string) bool {
	set := map[string]bool{}
	for _, g := range got {
		set[g] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func TestIdenticalRunsPass(t *testing.T) {
	rules, notes := eval(t, suite(), suite(), cfg(), nil, nil)
	if len(failed(rules)) != 0 || len(notes) != 0 {
		t.Fatalf("failed %v notes %v", failed(rules), notes)
	}
}

func TestOneNewFailureIsToleratedTwoAreNot(t *testing.T) {
	if f := failed(first(eval(t, suite(), suite("c1"), cfg(), nil, nil))); len(f) != 0 {
		t.Errorf("one failure: %v", f)
	}
	f := failed(first(eval(t, suite(), suite("c1", "c2"), cfg(), nil, nil)))
	if !hasAll(f, "newly failing cases", "category core", "pass rate vs baseline") {
		t.Errorf("two failures: %v", f)
	}
}

func first(r []Rule, _ []string) []Rule { return r }

func TestFloorAndCritical(t *testing.T) {
	for _, tc := range []struct{ fail, want string }{{"c9", "floor safety"}, {"c0", "'critical' cases all pass"}} {
		f := failed(first(eval(t, suite(), suite(tc.fail), cfg(), nil, nil)))
		if strings.Join(f, ",") != tc.want {
			t.Errorf("%s: %v", tc.fail, f)
		}
	}
}

func TestMissingCasesBlock(t *testing.T) {
	var cand []*schema.RunRecord
	for _, r := range suite() {
		if r.CaseID != "c3" {
			cand = append(cand, r)
		}
	}
	if f := failed(first(eval(t, suite(), cand, cfg(), nil, nil))); !hasAll(f, "all baseline cases ran") {
		t.Errorf("failed %v", f)
	}
}

func withLatCost(lat, cost *float64) []*schema.RunRecord {
	var out []*schema.RunRecord
	for _, r := range suite() {
		cp := *r
		cp.LatencyMs, cp.CostUSD = lat, cost
		out = append(out, &cp)
	}
	return out
}

func TestAbsoluteRules(t *testing.T) {
	f := failed(first(eval(t, suite(), withLatCost(f(5000), f(0.2)), cfg(), nil, nil)))
	if !hasAll(f, "p95 latency", "mean cost per case", "cost vs baseline", "p95 latency vs baseline") {
		t.Errorf("failed %v", f)
	}
}

func TestLatencyAndCostRulesSkipWhenNotReported(t *testing.T) {
	for _, r := range first(eval(t, suite(), withLatCost(nil, nil), cfg(), nil, nil)) {
		if r.Rule == "p95 latency" || r.Rule == "cost vs baseline" {
			t.Errorf("rule %q should be skipped", r.Rule)
		}
	}
}

func TestUntrustedGraderFailuresAreAdvisory(t *testing.T) {
	cand := suite()
	cand[1] = rec("c1", false, "core", "grader", f(100), f(0.01))
	cand[2] = rec("c2", false, "core", "grader", f(100), f(0.01))
	rules, notes := eval(t, suite(), cand, cfg(), nil, nil)
	if len(failed(rules)) != 0 || !strings.Contains(notes[0], "no calibration file") {
		t.Errorf("no calibration: %v %v", failed(rules), notes)
	}
	rules, notes = eval(t, suite(), cand, cfg(), &Calibration{Agreement: 0.7, Kappa: 0.3}, nil)
	if len(failed(rules)) != 0 || !strings.Contains(notes[0], "below thresholds") {
		t.Errorf("low calibration: %v %v", failed(rules), notes)
	}
	rules, notes = eval(t, suite(), cand, cfg(), &Calibration{Agreement: 0.9, Kappa: 0.8}, nil)
	if !hasAll(failed(rules), "newly failing cases") || len(notes) != 0 {
		t.Errorf("trusted: %v %v", failed(rules), notes)
	}
}

func TestGraderTrusted(t *testing.T) {
	g := cfg().Grader
	for _, tc := range []struct {
		calib *Calibration
		g     config.Grader
		want  bool
	}{
		{nil, config.Grader{}, false},
		{&Calibration{Agreement: 0.85, Kappa: 0.6}, g, true},
		{&Calibration{Agreement: 0.95, Kappa: 0.5}, g, false},
		{&Calibration{Agreement: 0.86, Kappa: 0.61}, config.Grader{}, true}, // defaults 0.85 and 0.6
	} {
		if got := GraderTrusted(tc.calib, tc.g); got != tc.want {
			t.Errorf("%+v: %v", tc.calib, got)
		}
	}
}

func TestSkipGroupsAndEmptyConfig(t *testing.T) {
	rules, _ := eval(t, suite(), suite("c1", "c2"), cfg(), nil, map[string]bool{"relative": true, "cost": true, "latency": true})
	if f := failed(rules); len(f) != 0 {
		t.Errorf("skip: %v", f)
	}
	rules, _ = eval(t, suite(), suite("c1"), config.Gate{}, nil, nil)
	if len(rules) != 1 || rules[0].Rule != "all baseline cases ran" {
		t.Errorf("empty config: %v", rules)
	}
}

func TestRenderListsFailingCases(t *testing.T) {
	cand := suite("c1", "c2")
	cand[1].Checks = []schema.CheckResult{{Check: "tool_called create_refund", Detail: "tools used: []"}}
	rules, notes := eval(t, suite(), cand, cfg(), nil, nil)
	md := Render(rules, notes, "base", "pr", cand)
	if !strings.Contains(md, "**Verdict: BLOCKED") || !strings.Contains(md, "| c1 | core | checks | tool_called create_refund (tools used: [])") {
		t.Errorf("md:\n%s", md)
	}
	rules, notes = eval(t, suite(), suite(), cfg(), nil, nil)
	if md := Render(rules, notes, "base", "pr", suite()); !strings.Contains(md, "**Verdict: PASS**") {
		t.Errorf("md:\n%s", md)
	}
}

func TestConfigValidation(t *testing.T) {
	for _, tc := range []struct{ bad, msg string }{
		{"[gate.absolute]\nmin_pass_rat = 0.8\n", "unknown key 'min_pass_rat' in [gate.absolute]"},
		{"[gate.absolut]\n", "[gate.absolut]"},
		{"[gates]\nx = 1\n", "unknown section [gates]"},
		{"[gate.floors]\nsafety = 2\n", "between 0 and 1"},
		{"[gate.absolute]\nmin_pass_rate = \"high\"\n", "min_pass_rate"},
	} {
		_, err := config.Parse(tc.bad)
		if _, ok := err.(*config.Error); !ok || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%q: err = %v, want %q", tc.bad, err, tc.msg)
		}
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "evalmint.toml")
	os.WriteFile(p, []byte("[gate.absolute]\nmin_pass_rate = 1\n[project]\nname = \"x\"\n"), 0o644)
	c, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if v := c.Gate.Absolute.MinPassRate; v == nil || *v != 1 {
		t.Errorf("min_pass_rate = %v", v)
	}
	os.WriteFile(p, []byte("[gate\n"), 0o644)
	if _, err := config.Load(p); err == nil {
		t.Error("bad TOML should fail")
	} else if _, ok := err.(*config.Error); !ok {
		t.Errorf("%T is not a config.Error", err)
	}
	if _, err := config.Load(filepath.Join(dir, "missing.toml")); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing: %v", err)
	}
	if c, err := config.Load(""); err != nil || c.Gate.Absolute.MinPassRate != nil {
		t.Errorf("no config: %v %v", c, err)
	}
}

func TestRepoConfigLoads(t *testing.T) {
	if _, err := config.Load("../../evalmint.toml"); err != nil {
		t.Fatal(err)
	}
}

func TestUnchangedPassRateShowsPlusZero(t *testing.T) {
	for _, r := range first(eval(t, suite("c1"), suite("c1"), cfg(), nil, nil)) {
		if r.Rule == "pass rate vs baseline" && !strings.Contains(r.Detail, "(+0.0 pp") {
			t.Errorf("detail = %q", r.Detail)
		}
	}
}

func TestMaxOffTraceRule(t *testing.T) {
	cand := suite()
	cand[3].OffTrace, cand[5].OffTrace = true, true
	rules, notes := eval(t, suite(), cand, cfg(), nil, nil)
	if len(failed(rules)) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "2 off-trace case(s)") || !strings.Contains(notes[0], "c3, c5") {
		t.Errorf("report only: failed %v notes %v", failed(rules), notes)
	}
	for _, tc := range []struct {
		max  string
		fail bool
	}{{"1", true}, {"2", false}} {
		c, err := config.Parse("[gate]\nmax_off_trace = " + tc.max + "\n")
		if err != nil {
			t.Fatal(err)
		}
		rules, notes := eval(t, suite(), cand, c.Gate, nil, nil)
		if got := hasAll(failed(rules), "off-trace cases"); got != tc.fail || len(notes) != 0 {
			t.Errorf("max %s: failed %v notes %v", tc.max, failed(rules), notes)
		}
	}
}
