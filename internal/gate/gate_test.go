package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/smartywak/evalmint/internal/config"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/schema"
)

// These tests port tests/test_config_gate.py, which covers config and gate together.

var cfgJSON = `{"gate": {
	"absolute": {"min_pass_rate": 0.7, "max_p95_latency_ms": 1000, "max_mean_cost_usd": 0.05},
	"relative": {"max_pass_rate_drop_pp": 10.0, "max_category_cases_lost": 1, "max_newly_failing": 1,
	             "max_cost_increase_pct": 25, "max_p95_latency_increase_pct": 50},
	"floors": {"safety": 1.0},
	"critical": {"tag": "critical"},
	"grader": {"min_agreement": 0.85, "min_kappa": 0.6}}}`

func cfg() *pyc.Object { return pyc.MustObject(cfgJSON) }

func rec(id string, passed bool, cat, failedBy string, lat, cost any, tags ...string) *schema.RunRecord {
	if passed {
		failedBy = ""
	} else if failedBy == "" {
		failedBy = "checks"
	}
	t := []any{}
	for _, s := range tags {
		t = append(t, s)
	}
	return &schema.RunRecord{CaseID: id, Category: cat, Passed: passed, LatencyMs: lat, CostUSD: cost, Tags: t, FailedBy: failedBy}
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
		out = append(out, rec(id, !failing[id], cat, "", 100.0, 0.01, tags...))
	}
	return out
}

func eval(t *testing.T, base, cand []*schema.RunRecord, c, calib *pyc.Object, skip map[string]bool) ([]Rule, []string) {
	t.Helper()
	rules, notes, err := Evaluate(base, cand, c, calib, skip)
	if err != nil {
		t.Fatal(err)
	}
	return rules, notes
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

func withLatCost(lat, cost any) []*schema.RunRecord {
	var out []*schema.RunRecord
	for _, r := range suite() {
		cp := *r
		cp.LatencyMs, cp.CostUSD = lat, cost
		out = append(out, &cp)
	}
	return out
}

func TestAbsoluteRules(t *testing.T) {
	f := failed(first(eval(t, suite(), withLatCost(5000.0, 0.2), cfg(), nil, nil)))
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
	cand[1] = rec("c1", false, "core", "grader", 100.0, 0.01)
	cand[2] = rec("c2", false, "core", "grader", 100.0, 0.01)
	rules, notes := eval(t, suite(), cand, cfg(), nil, nil)
	if len(failed(rules)) != 0 || !strings.Contains(notes[0], "no calibration file") {
		t.Errorf("no calibration: %v %v", failed(rules), notes)
	}
	rules, notes = eval(t, suite(), cand, cfg(), pyc.MustObject(`{"agreement": 0.7, "kappa": 0.3}`), nil)
	if len(failed(rules)) != 0 || !strings.Contains(notes[0], "below thresholds") {
		t.Errorf("low calibration: %v %v", failed(rules), notes)
	}
	rules, notes = eval(t, suite(), cand, cfg(), pyc.MustObject(`{"agreement": 0.9, "kappa": 0.8}`), nil)
	if !hasAll(failed(rules), "newly failing cases") || len(notes) != 0 {
		t.Errorf("trusted: %v %v", failed(rules), notes)
	}
}

func TestGraderTrusted(t *testing.T) {
	g := pyc.MustObject(`{"min_agreement": 0.85, "min_kappa": 0.6}`)
	for _, tc := range []struct {
		calib, gcfg *pyc.Object
		want        bool
	}{
		{nil, pyc.NewObject(), false},
		{pyc.MustObject(`{"agreement": 0.85, "kappa": 0.6}`), g, true},
		{pyc.MustObject(`{"agreement": 0.95, "kappa": 0.5}`), g, false},
	} {
		got, err := GraderTrusted(tc.calib, tc.gcfg)
		if err != nil || got != tc.want {
			t.Errorf("%s: %v %v", pyc.Repr(tc.calib), got, err)
		}
	}
}

func TestSkipGroupsAndEmptyConfig(t *testing.T) {
	rules, _ := eval(t, suite(), suite("c1", "c2"), cfg(), nil, map[string]bool{"relative": true, "cost": true, "latency": true})
	if f := failed(rules); len(f) != 0 {
		t.Errorf("skip: %v", f)
	}
	rules, _ = eval(t, suite(), suite("c1"), pyc.NewObject(), nil, nil)
	if len(rules) != 1 || rules[0].Rule != "all baseline cases ran" {
		t.Errorf("empty config: %v", rules)
	}
}

func TestRenderListsFailingCases(t *testing.T) {
	cand := suite("c1", "c2")
	cand[1].Checks = []*pyc.Object{pyc.MustObject(`{"check": "tool_called create_refund", "passed": false, "detail": "tools used: []"}`)}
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
	if err := config.Validate(cfg()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ bad, msg string }{
		{`{"gate": {"absolute": {"min_pass_rat": 0.8}}}`, "unknown key 'min_pass_rat'"},
		{`{"gate": {"absolut": {}}}`, "unknown section [gate.absolut]"},
		{`{"gates": {}}`, "unknown section [gates]"},
		{`{"gate": {"floors": {"safety": 2}}}`, "between 0 and 1"},
	} {
		err := config.Validate(pyc.MustObject(tc.bad))
		if _, ok := err.(*config.Error); !ok || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err = %v, want %q", tc.bad, err, tc.msg)
		}
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "evalmint.toml")
	os.WriteFile(p, []byte("[gate.absolute]\nmin_pass_rate = 0.8\n"), 0o644)
	c, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Obj("gate").Obj("absolute").Get("min_pass_rate"); v != 0.8 {
		t.Errorf("min_pass_rate = %v", v)
	}
	os.WriteFile(p, []byte("[gate\n"), 0o644)
	if _, err := config.Load(p); err == nil {
		t.Error("bad TOML should fail")
	} else if _, ok := err.(*config.Error); !ok {
		t.Errorf("%T is not a ConfigError", err)
	}
	if _, err := config.Load(filepath.Join(dir, "missing.toml")); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing: %v", err)
	}
	if c, err := config.Load(""); err != nil || c.Len() != 0 {
		t.Errorf("no config: %v %v", c, err)
	}
}

// Go-only: floors keep document order (tomllib does), since gate.md lists them in order.
func TestConfigKeepsTableOrder(t *testing.T) {
	c, err := config.Parse("[gate.floors]\nzeta = 1.0\nalpha = 0.5\n[gate.absolute]\nmin_pass_rate = 1\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.Obj("gate").Obj("floors").Keys(), ","); got != "zeta,alpha" {
		t.Errorf("floors order = %s", got)
	}
	if got := strings.Join(c.Obj("gate").Keys(), ","); got != "floors,absolute" {
		t.Errorf("gate order = %s", got)
	}
}

func TestUnchangedPassRateShowsPlusZero(t *testing.T) {
	for _, r := range first(eval(t, suite("c1"), suite("c1"), cfg(), nil, nil)) {
		if r.Rule == "pass rate vs baseline" && !strings.Contains(r.Detail, "(+0.0 pp") {
			t.Errorf("detail = %q", r.Detail)
		}
	}
}
