// Package gate compares a candidate run with a baseline run under the [gate] rules.
//
// It works from records, not only summaries, so it can name the exact cases that went
// from pass to fail. When the grader is not calibrated (no calibration file, or agreement
// or kappa below the thresholds), failures that only the grader found are advisory: they
// are counted as passes for gating and reported separately.
package gate

import (
	"fmt"
	"strings"

	"github.com/smartywak/evalmint/internal/config"
	"github.com/smartywak/evalmint/internal/run"
	"github.com/smartywak/evalmint/internal/schema"
)

// Rule is one gate rule result.
type Rule struct {
	Rule   string
	OK     bool
	Detail string
}

// Calibration is the part of calibration.json the gate reads.
type Calibration struct {
	Agreement float64 `json:"agreement"`
	Kappa     float64 `json:"kappa"`
}

func or(p *float64, def float64) float64 {
	if p == nil {
		return def
	}
	return *p
}

// GraderTrusted reports whether calibration clears the [gate.grader] thresholds.
func GraderTrusted(calib *Calibration, g config.Grader) bool {
	return calib != nil && calib.Agreement >= or(g.MinAgreement, 0.85) && calib.Kappa >= or(g.MinKappa, 0.6)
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

func join10(ids []string) string { return strings.Join(ids[:min(10, len(ids))], ", ") }

func pct(f float64) string { return fmt.Sprintf("%.0f%%", f*100) }

func num(f float64) string { return fmt.Sprintf("%g", f) }

// signed formats f with a sign and prec decimals, and never prints a negative zero.
func signed(f float64, prec int) string {
	s := fmt.Sprintf("%+.*f", prec, f)
	if strings.Trim(s, "-+0.") == "" {
		return "+" + s[1:]
	}
	return s
}

// input is what every rule looks at.
type input struct {
	g          config.Gate
	base, cand []*schema.RunRecord // effective records
	rawBase    []*schema.RunRecord
	bs, cs     *run.Summary
}

type ruleFunc func(in *input) []Rule

func one(name string, ok bool, format string, a ...any) []Rule {
	return []Rule{{name, ok, fmt.Sprintf(format, a...)}}
}

// rules lists every rule with its group, in report order.
var rules = []struct {
	group string
	fn    ruleFunc
}{
	{"coverage", coverage},
	{"absolute", minPassRate},
	{"absolute", maxP95},
	{"cost", maxMeanCost},
	{"relative", passRateDrop},
	{"relative", categoryCasesLost},
	{"relative", newlyFailing},
	{"cost", costIncrease},
	{"latency", latencyIncrease},
	{"floors", floors},
	{"critical", critical},
	{"off_trace", offTrace},
}

func coverage(in *input) []Rule {
	ran := map[string]bool{}
	for _, r := range in.cand {
		ran[r.CaseID] = true
	}
	var missing []string
	for _, r := range in.rawBase {
		if !ran[r.CaseID] {
			missing = append(missing, r.CaseID)
		}
	}
	if len(missing) > 0 {
		return one("all baseline cases ran", false, "missing: %s", join10(missing))
	}
	return one("all baseline cases ran", true, "%d cases", len(ran))
}

func minPassRate(in *input) []Rule {
	m := in.g.Absolute.MinPassRate
	if m == nil {
		return nil
	}
	return one("pass rate", in.cs.PassRate >= *m, "%s (min %s)", pct(in.cs.PassRate), pct(*m))
}

func maxP95(in *input) []Rule {
	m, p95 := in.g.Absolute.MaxP95LatencyMs, in.cs.Latency.P95
	if m == nil || in.cs.Latency.Reported == 0 {
		return nil
	}
	return one("p95 latency", p95 <= *m, "%.0f ms (max %.0f ms)", p95, *m)
}

func maxMeanCost(in *input) []Rule {
	m, mean := in.g.Absolute.MaxMeanCostUSD, in.cs.Cost.MeanPerCase
	if m == nil || in.cs.Cost.Reported == 0 {
		return nil
	}
	return one("mean cost per case", mean <= *m, "$%.5f (max $%s)", mean, num(*m))
}

func passRateDrop(in *input) []Rule {
	m := in.g.Relative.MaxPassRateDropPP
	if m == nil {
		return nil
	}
	change := (in.cs.PassRate - in.bs.PassRate) * 100
	return one("pass rate vs baseline", -change <= *m+1e-9, "%s -> %s (%s pp, max drop %s pp)",
		pct(in.bs.PassRate), pct(in.cs.PassRate), signed(change, 1), num(*m))
}

func categoryCasesLost(in *input) []Rule {
	m := in.g.Relative.MaxCategoryCasesLost
	if m == nil {
		return nil
	}
	var out []Rule
	for _, cat := range in.bs.CategoryNames() {
		b, c := in.bs.Categories[cat], in.cs.Categories[cat]
		lost := b.Passed - c.Passed
		out = append(out, one("category "+cat, float64(lost) <= *m,
			"%d/%d -> %d/%d (%+d cases)", b.Passed, b.N, c.Passed, c.N, -lost)...)
	}
	return out
}

func newlyFailing(in *input) []Rule {
	m := in.g.Relative.MaxNewlyFailing
	if m == nil {
		return nil
	}
	passed := map[string]bool{}
	for _, r := range in.base {
		passed[r.CaseID] = r.Passed
	}
	var newly []string
	for _, r := range in.cand {
		if !r.Passed && !r.Skipped && passed[r.CaseID] {
			newly = append(newly, r.CaseID)
		}
	}
	detail := fmt.Sprintf("%d (max %s)", len(newly), num(*m))
	if len(newly) > 0 {
		detail += ": " + join10(newly)
	}
	return []Rule{{"newly failing cases", float64(len(newly)) <= *m, detail}}
}

// increase is a "no more than m% above the baseline" rule.
func increase(name string, m *float64, base, cand float64, candReported int) []Rule {
	if m == nil || base <= 0 || candReported == 0 {
		return nil
	}
	inc := (cand/base - 1) * 100
	return one(name, inc <= *m, "%s%% (max +%s%%)", signed(inc, 0), num(*m))
}

func costIncrease(in *input) []Rule {
	return increase("cost vs baseline", in.g.Relative.MaxCostIncreasePct,
		in.bs.Cost.MeanPerCase, in.cs.Cost.MeanPerCase, in.cs.Cost.Reported)
}

func latencyIncrease(in *input) []Rule {
	return increase("p95 latency vs baseline", in.g.Relative.MaxP95LatencyIncreasePct,
		in.bs.Latency.P95, in.cs.Latency.P95, in.cs.Latency.Reported)
}

func floors(in *input) []Rule {
	var out []Rule
	for _, cat := range in.cs.CategoryNames() {
		floor, ok := in.g.Floors[cat]
		if !ok {
			continue
		}
		c := in.cs.Categories[cat]
		out = append(out, one("floor "+cat, c.PassRate >= floor, "%s (floor %s)", pct(c.PassRate), pct(floor))...)
	}
	return out
}

func critical(in *input) []Rule {
	tag := in.g.Critical.Tag
	if tag == "" {
		return nil
	}
	n := 0
	var failing []string
	for _, r := range in.cand {
		if r.HasTag(tag) && !r.Skipped {
			n++
			if !r.Passed {
				failing = append(failing, r.CaseID)
			}
		}
	}
	name := fmt.Sprintf("'%s' cases all pass", tag)
	if len(failing) > 0 {
		return one(name, false, "failing: %s", strings.Join(failing, ", "))
	}
	return one(name, true, "%d cases", n)
}

func offTraceIDs(records []*schema.RunRecord) []string {
	var ids []string
	for _, r := range records {
		if r.OffTrace {
			ids = append(ids, r.CaseID)
		}
	}
	return ids
}

func offTrace(in *input) []Rule {
	m := in.g.MaxOffTrace
	if m == nil {
		return nil
	}
	ids := offTraceIDs(in.cand)
	detail := fmt.Sprintf("%d (max %s)", len(ids), num(*m))
	if len(ids) > 0 {
		detail += ": " + join10(ids)
	}
	return []Rule{{"off-trace cases", float64(len(ids)) <= *m, detail}}
}

// offTraceNote reports off-trace cases when no max_off_trace rule judges them.
func offTraceNote(cand []*schema.RunRecord, g config.Gate) []string {
	ids := offTraceIDs(cand)
	if len(ids) == 0 || g.MaxOffTrace != nil {
		return nil
	}
	return []string{fmt.Sprintf("%d off-trace case(s) called a tool with no matching fixture (report only; "+
		"set [gate] max_off_trace to block): %s", len(ids), join10(ids))}
}

func graderNote(cand []*schema.RunRecord, calib *Calibration, trust bool) []string {
	var ids []string
	for _, r := range cand {
		if r.FailedBy == "grader" {
			ids = append(ids, r.CaseID)
		}
	}
	if len(ids) == 0 || trust {
		return nil
	}
	why := "no calibration file"
	if calib != nil {
		why = fmt.Sprintf("agreement %s, kappa %.2f below thresholds", pct(calib.Agreement), calib.Kappa)
	}
	return []string{fmt.Sprintf("Grader not trusted (%s); %d grader-only failure(s) are advisory: %s",
		why, len(ids), join10(ids))}
}

// Evaluate returns the rules and notes. skip drops rule groups by name
// ("coverage", "absolute", "cost", "relative", "latency", "floors", "critical", "off_trace").
func Evaluate(base, cand []*schema.RunRecord, g config.Gate, calib *Calibration, skip map[string]bool) ([]Rule, []string) {
	trust := GraderTrusted(calib, g.Grader)
	in := &input{g: g, base: Effective(base, trust), cand: Effective(cand, trust), rawBase: base}
	in.bs, in.cs = run.Summarize(in.base), run.Summarize(in.cand)
	var out []Rule
	for _, r := range rules {
		if !skip[r.group] {
			out = append(out, r.fn(in)...)
		}
	}
	return out, append(graderNote(cand, calib, trust), offTraceNote(cand, g)...)
}

// Blocked reports whether any rule failed.
func Blocked(rules []Rule) bool { return failedCount(rules) > 0 }

func failedCount(rules []Rule) int {
	n := 0
	for _, r := range rules {
		if !r.OK {
			n++
		}
	}
	return n
}

func failDetail(r *schema.RunRecord) string {
	switch {
	case r.FailedBy == "error":
		return r.Error
	case r.FailedBy == "grader" && r.Grader != nil:
		return r.Grader.Reason
	}
	var parts []string
	for _, c := range r.Checks {
		if c.Passed {
			continue
		}
		if c.Detail != "" {
			parts = append(parts, c.Check+" ("+c.Detail+")")
		} else {
			parts = append(parts, c.Check)
		}
	}
	return strings.Join(parts, "; ")
}

func failingTable(records []*schema.RunRecord) []string {
	lines := []string{"", "### Failing cases", "", "| Case | Category | Failed by | Detail |", "|---|---|---|---|"}
	shown := 0
	for _, r := range records {
		if r.Passed || r.Skipped || shown == 30 {
			continue
		}
		shown++
		detail := []rune(strings.ReplaceAll(failDetail(r), "|", "/"))
		lines = append(lines, fmt.Sprintf("| %s | %s | %s | %s |", r.CaseID, r.Category, r.FailedBy,
			string(detail[:min(200, len(detail))])))
	}
	if shown == 0 {
		return nil
	}
	return lines
}

// Render writes the gate report as markdown.
func Render(rules []Rule, notes []string, baseName, candName string, records []*schema.RunRecord) string {
	verdict := "PASS"
	if n := failedCount(rules); n > 0 {
		verdict = fmt.Sprintf("BLOCKED (%d rule(s) failed)", n)
	}
	lines := []string{fmt.Sprintf("## Regression gate: %s vs %s", candName, baseName), "",
		fmt.Sprintf("**Verdict: %s**", verdict), "", "| Rule | Result | Detail |", "|---|---|---|"}
	for _, r := range rules {
		res := map[bool]string{true: "ok", false: "FAIL"}[r.OK]
		lines = append(lines, fmt.Sprintf("| %s | %s | %s |", r.Rule, res, r.Detail))
	}
	if len(notes) > 0 {
		lines = append(lines, "")
	}
	for _, n := range notes {
		lines = append(lines, "> "+n)
	}
	lines = append(lines, failingTable(records)...)
	return strings.Join(lines, "\n") + "\n"
}
