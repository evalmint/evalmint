// Package gate compares a candidate run with a baseline run under the [gate] rules.
//
// It works from records, not only summaries, so it can name the exact cases that went
// from pass to fail. When the grader is not calibrated (no calibration file, or agreement
// or kappa below the thresholds), failures that only the grader found are advisory: they
// are counted as passes for gating and reported separately.
package gate

import (
	"fmt"
	"math"
	"strings"

	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/run"
	"github.com/smartywak/evalmint/internal/schema"
)

// Rule is one gate rule result.
type Rule struct {
	Rule   string
	OK     bool
	Detail string
}

func num(o *pyc.Object, key string, def float64) (float64, error) {
	v, ok := o.Get(key)
	if !ok {
		return def, nil
	}
	f, isNum := pyc.Number(v)
	if !isNum {
		return 0, fmt.Errorf("'%s' must be a number, got %s", key, pyc.Repr(v))
	}
	return f, nil
}

// GraderTrusted reports whether calibration clears the [gate.grader] thresholds.
func GraderTrusted(calibration, gcfg *pyc.Object) (bool, error) {
	if calibration == nil {
		return false, nil
	}
	if gcfg == nil {
		gcfg = pyc.NewObject()
	}
	agr, err := num(calibration, "agreement", 0)
	if err != nil {
		return false, err
	}
	minAgr, err := num(gcfg, "min_agreement", 0.85)
	if err != nil {
		return false, err
	}
	kappa, err := num(calibration, "kappa", 0)
	if err != nil {
		return false, err
	}
	minKappa, err := num(gcfg, "min_kappa", 0.6)
	if err != nil {
		return false, err
	}
	return agr >= minAgr && kappa >= minKappa, nil
}

// Effective turns grader-only failures into passes when the grader is not trusted.
func Effective(records []*schema.RunRecord, trustGrader bool) []*schema.RunRecord {
	if trustGrader {
		return records
	}
	out := make([]*schema.RunRecord, len(records))
	for i, r := range records {
		if r.FailedBy == "grader" {
			cp := *r
			cp.Passed, cp.FailedBy = true, ""
			r = &cp
		}
		out[i] = r
	}
	return out
}

func join10(ids []string) string {
	if len(ids) > 10 {
		ids = ids[:10]
	}
	return strings.Join(ids, ", ")
}

func objOrEmpty(o *pyc.Object) *pyc.Object {
	if o == nil {
		return pyc.NewObject()
	}
	return o
}

// Evaluate returns the rules and notes. skip drops rule groups by name
// ("coverage", "absolute", "cost", "relative", "latency", "floors", "critical").
func Evaluate(base, cand []*schema.RunRecord, cfg, calibration *pyc.Object, skip map[string]bool) ([]Rule, []string, error) {
	g := objOrEmpty(objOrEmpty(cfg).Obj("gate"))
	trust, err := GraderTrusted(calibration, objOrEmpty(g.Obj("grader")))
	if err != nil {
		return nil, nil, err
	}
	var notes []string
	var graderOnly []string
	for _, r := range cand {
		if r.FailedBy == "grader" {
			graderOnly = append(graderOnly, r.CaseID)
		}
	}
	if len(graderOnly) > 0 && !trust {
		var why string
		if calibration == nil {
			why = "no calibration file"
		} else {
			agr, _ := num(calibration, "agreement", 0)
			kappa, _ := num(calibration, "kappa", 0)
			why = fmt.Sprintf("agreement %s, kappa %s below thresholds", pyc.FmtPct(agr, 0), pyc.FmtF(kappa, 2, false))
		}
		notes = append(notes, fmt.Sprintf("Grader not trusted (%s); %d grader-only failure(s) are advisory: %s",
			why, len(graderOnly), join10(graderOnly)))
	}
	baseE, candE := Effective(base, trust), Effective(cand, trust)
	bs, cs := run.Summarize(baseE, nil), run.Summarize(candE, nil)
	var rules []Rule
	rule := func(group, name string, ok bool, detail string) {
		if !skip[group] {
			rules = append(rules, Rule{name, ok, detail})
		}
	}

	candIDs := map[string]bool{}
	for _, r := range cand {
		candIDs[r.CaseID] = true
	}
	var missing []string
	for _, r := range base {
		if !candIDs[r.CaseID] {
			missing = append(missing, r.CaseID)
		}
	}
	if len(missing) > 0 {
		rule("coverage", "all baseline cases ran", false, "missing: "+join10(missing))
	} else {
		rule("coverage", "all baseline cases ran", true, fmt.Sprintf("%d cases", len(candIDs)))
	}

	ab := objOrEmpty(g.Obj("absolute"))
	if v, ok := ab.Get("min_pass_rate"); ok {
		m, err := num(ab, "min_pass_rate", 0)
		if err != nil {
			return nil, nil, err
		}
		rule("absolute", "pass rate", cs.PassRate >= m,
			fmt.Sprintf("%s (min %s)", pyc.FmtPct(cs.PassRate, 0), pyc.FmtPct(pyc.F(v), 0)))
	}
	if ab.Has("max_p95_latency_ms") && cs.LatReported > 0 {
		m, err := num(ab, "max_p95_latency_ms", 0)
		if err != nil {
			return nil, nil, err
		}
		p95 := pyc.F(cs.P95)
		rule("absolute", "p95 latency", p95 <= m,
			fmt.Sprintf("%s ms (max %s ms)", pyc.FmtF(p95, 0, false), pyc.FmtF(m, 0, false)))
	}
	if v, ok := ab.Get("max_mean_cost_usd"); ok && cs.CostReported > 0 {
		m, err := num(ab, "max_mean_cost_usd", 0)
		if err != nil {
			return nil, nil, err
		}
		rule("cost", "mean cost per case", cs.CostMean <= m,
			fmt.Sprintf("$%s (max $%s)", pyc.FmtF(cs.CostMean, 5, false), pyc.Str(v)))
	}

	rel := objOrEmpty(g.Obj("relative"))
	if v, ok := rel.Get("max_pass_rate_drop_pp"); ok {
		m, err := num(rel, "max_pass_rate_drop_pp", 0)
		if err != nil {
			return nil, nil, err
		}
		drop := (bs.PassRate - cs.PassRate) * 100
		change := -drop
		if math.Abs(change) < 0.05 {
			change = 0 // never print "-0.0 pp"
		}
		rule("relative", "pass rate vs baseline", drop <= m+1e-9,
			fmt.Sprintf("%s -> %s (%s pp, max drop %s pp)", pyc.FmtPct(bs.PassRate, 0), pyc.FmtPct(cs.PassRate, 0),
				pyc.FmtF(change, 1, true), pyc.Str(v)))
	}
	if rel.Has("max_category_cases_lost") {
		m, err := num(rel, "max_category_cases_lost", 0)
		if err != nil {
			return nil, nil, err
		}
		for _, cat := range bs.CategoryNames() {
			b, _ := bs.Cat(cat)
			c, _ := cs.Cat(cat)
			lost := b.Passed - c.Passed
			rule("relative", "category "+cat, float64(lost) <= m,
				fmt.Sprintf("%d/%d -> %d/%d (%+d cases)", b.Passed, b.N, c.Passed, c.N, -lost))
		}
	}
	if v, ok := rel.Get("max_newly_failing"); ok {
		m, err := num(rel, "max_newly_failing", 0)
		if err != nil {
			return nil, nil, err
		}
		basePass := map[string]bool{}
		for _, r := range baseE {
			if r.Passed {
				basePass[r.CaseID] = true
			}
		}
		var newly []string
		for _, r := range candE {
			if !r.Passed && !r.Skipped && basePass[r.CaseID] {
				newly = append(newly, r.CaseID)
			}
		}
		detail := fmt.Sprintf("%d (max %s)", len(newly), pyc.Str(v))
		if len(newly) > 0 {
			detail += ": " + join10(newly)
		}
		rule("relative", "newly failing cases", float64(len(newly)) <= m, detail)
	}
	if v, ok := rel.Get("max_cost_increase_pct"); ok && bs.CostMean > 0 && cs.CostReported > 0 {
		m, err := num(rel, "max_cost_increase_pct", 0)
		if err != nil {
			return nil, nil, err
		}
		inc := (cs.CostMean/bs.CostMean - 1) * 100
		rule("cost", "cost vs baseline", inc <= m,
			fmt.Sprintf("%s%% (max +%s%%)", pyc.FmtF(inc, 0, true), pyc.FormatG(pyc.F(v))))
	}
	if v, ok := rel.Get("max_p95_latency_increase_pct"); ok && pyc.F(bs.P95) > 0 && cs.LatReported > 0 {
		m, err := num(rel, "max_p95_latency_increase_pct", 0)
		if err != nil {
			return nil, nil, err
		}
		inc := (pyc.F(cs.P95)/pyc.F(bs.P95) - 1) * 100
		rule("latency", "p95 latency vs baseline", inc <= m,
			fmt.Sprintf("%s%% (max +%s%%)", pyc.FmtF(inc, 0, true), pyc.FormatG(pyc.F(v))))
	}

	floors := objOrEmpty(g.Obj("floors"))
	for _, cat := range floors.Keys() {
		c, ok := cs.Cat(cat)
		if !ok {
			continue
		}
		floor, err := num(floors, cat, 0)
		if err != nil {
			return nil, nil, err
		}
		rule("floors", "floor "+cat, c.PassRate >= floor,
			fmt.Sprintf("%s (floor %s)", pyc.FmtPct(c.PassRate, 0), pyc.FmtPct(floor, 0)))
	}

	if tag := objOrEmpty(g.Obj("critical")).GetOr("tag", nil); pyc.Truthy(tag) {
		n := 0
		var failing []string
		for _, r := range candE {
			if schema.HasTag(r.Tags, tag) && !r.Skipped {
				n++
				if !r.Passed {
					failing = append(failing, r.CaseID)
				}
			}
		}
		name := fmt.Sprintf("'%s' cases all pass", pyc.Str(tag))
		if len(failing) > 0 {
			rule("critical", name, false, "failing: "+strings.Join(failing, ", "))
		} else {
			rule("critical", name, true, fmt.Sprintf("%d cases", n))
		}
	}
	return rules, notes, nil
}

// Blocked reports whether any rule failed.
func Blocked(rules []Rule) bool {
	for _, r := range rules {
		if !r.OK {
			return true
		}
	}
	return false
}

// Render writes the gate report as markdown.
func Render(rules []Rule, notes []string, baseName, candName string, records []*schema.RunRecord) string {
	failedRules := 0
	for _, r := range rules {
		if !r.OK {
			failedRules++
		}
	}
	verdict := "PASS"
	if failedRules > 0 {
		verdict = fmt.Sprintf("BLOCKED (%d rule(s) failed)", failedRules)
	}
	lines := []string{fmt.Sprintf("## Regression gate: %s vs %s", candName, baseName), "",
		fmt.Sprintf("**Verdict: %s**", verdict), "", "| Rule | Result | Detail |", "|---|---|---|"}
	for _, r := range rules {
		res := "FAIL"
		if r.OK {
			res = "ok"
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %s |", r.Rule, res, r.Detail))
	}
	if len(notes) > 0 {
		lines = append(lines, "")
		for _, n := range notes {
			lines = append(lines, "> "+n)
		}
	}
	var failed []*schema.RunRecord
	for _, r := range records {
		if !r.Passed && !r.Skipped {
			failed = append(failed, r)
		}
	}
	if len(failed) > 0 {
		lines = append(lines, "", "### Failing cases", "", "| Case | Category | Failed by | Detail |", "|---|---|---|---|")
		if len(failed) > 30 {
			failed = failed[:30]
		}
		for _, r := range failed {
			var detail string
			switch r.FailedBy {
			case "error":
				if r.Error != nil {
					detail = *r.Error
				}
			case "grader":
				if r.Grader != nil {
					detail = pyc.Str(r.Grader.GetOr("reason", ""))
				}
			default:
				var parts []string
				for _, c := range r.Checks {
					if pyc.Truthy(c.GetOr("passed", nil)) {
						continue
					}
					p := pyc.Str(c.GetOr("check", nil))
					if d := c.GetOr("detail", nil); pyc.Truthy(d) {
						p += " (" + pyc.Str(d) + ")"
					}
					parts = append(parts, p)
				}
				detail = strings.Join(parts, "; ")
			}
			fb := r.FailedBy
			if fb == "" {
				fb = "None"
			}
			detail = pyc.Slice(strings.ReplaceAll(detail, "|", "/"), 0, 200)
			lines = append(lines, fmt.Sprintf("| %s | %s | %s | %s |", r.CaseID, r.Category, fb, detail))
		}
	}
	return strings.Join(lines, "\n") + "\n"
}
