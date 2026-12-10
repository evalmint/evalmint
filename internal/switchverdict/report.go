package switchverdict

import (
	"fmt"
	"strings"

	"github.com/evalmint/evalmint/internal/config"
	"github.com/evalmint/evalmint/internal/gate"
	"github.com/evalmint/evalmint/internal/run"
	"github.com/evalmint/evalmint/internal/schema"
)

// MaxNewlyFailingShown caps how many newly failing cases are listed per candidate in Render.
const MaxNewlyFailingShown = 10

// FailingCase is one case that passed in the baseline and failed in the candidate.
type FailingCase struct {
	CaseID   string
	Category string
	FailedBy string
	Detail   string
}

// CandidateResult holds a candidate's verdict, summary metrics, and newly failing cases.
type CandidateResult struct {
	Name         string
	Verdict      Verdict
	CostPerCase  float64
	CostReported int
	P95LatencyMs float64
	LatReported  int
	NewlyFailing []FailingCase
}

// EvaluateCandidate computes the switch verdict, metrics, and newly failing cases for one
// candidate run against the baseline run.
func EvaluateCandidate(name string, base, cand []*schema.RunRecord, cfg *config.Config, calib *gate.Calibration) CandidateResult {
	v := Decide(base, cand, cfg, calib)
	trust := gate.GraderTrusted(calib, cfg.Gate.Grader)
	eb, ec := gate.Effective(base, trust), gate.Effective(cand, trust)
	cs := run.Summarize(ec)
	return CandidateResult{
		Name:         name,
		Verdict:      v,
		CostPerCase:  cs.Cost.MeanPerCase,
		CostReported: cs.Cost.Reported,
		P95LatencyMs: cs.Latency.P95,
		LatReported:  cs.Latency.Reported,
		NewlyFailing: newlyFailingCases(eb, ec),
	}
}

func newlyFailingCases(base, cand []*schema.RunRecord) []FailingCase {
	passed := map[string]bool{}
	for _, r := range base {
		if r.Passed && !r.Skipped {
			passed[r.CaseID] = true
		}
	}
	var out []FailingCase
	for _, r := range cand {
		if !r.Passed && !r.Skipped && passed[r.CaseID] {
			out = append(out, FailingCase{
				CaseID:   r.CaseID,
				Category: r.Category,
				FailedBy: r.FailedBy,
				Detail:   recordFailDetail(r),
			})
		}
	}
	return out
}

func recordFailDetail(r *schema.RunRecord) string {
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

func fmtOptPct(p *float64) string {
	if p == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", *p)
}

func fmtCost(mean float64, reported int) string {
	if reported == 0 {
		return "n/a"
	}
	return fmt.Sprintf("$%.5f", mean)
}

func fmtLat(p95 float64, reported int) string {
	if reported == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.0f ms", p95)
}

func cleanCell(s string, maxRunes int) string {
	r := []rune(strings.ReplaceAll(s, "|", "/"))
	if len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return string(r)
}

func baselineLine(baseName string, bs *run.Summary) string {
	if bs == nil {
		return fmt.Sprintf("Baseline: **%s**", baseName)
	}
	return fmt.Sprintf("Baseline **%s**: %d/%d passed (%.1f%%), cost/case %s, p95 latency %s",
		baseName, bs.Passed, bs.N, bs.PassRate*100,
		fmtCost(bs.Cost.MeanPerCase, bs.Cost.Reported),
		fmtLat(bs.Latency.P95, bs.Latency.Reported))
}

func renderFailingSection(r CandidateResult) []string {
	if len(r.NewlyFailing) == 0 {
		return nil
	}
	lines := []string{
		"",
		fmt.Sprintf("### Top newly failing cases: %s", r.Name),
		"",
		"| Case | Category | Failed by | Detail |",
		"|---|---|---|---|",
	}
	limit := min(MaxNewlyFailingShown, len(r.NewlyFailing))
	for _, f := range r.NewlyFailing[:limit] {
		lines = append(lines, fmt.Sprintf("| %s | %s | %s | %s |",
			f.CaseID, f.Category, f.FailedBy, cleanCell(f.Detail, 200)))
	}
	if len(r.NewlyFailing) > limit {
		lines = append(lines, "", fmt.Sprintf("... and %d more newly failing case(s).", len(r.NewlyFailing)-limit))
	}
	return lines
}

// Render formats the weekly model-switch report as markdown.
func Render(baseName string, baseSummary *run.Summary, results []CandidateResult) string {
	lines := []string{
		fmt.Sprintf("## Model switch report (baseline: %s)", baseName),
		"",
		baselineLine(baseName, baseSummary),
		"",
		"| Candidate | Pass rate | Gap (pp) | Cost / case | Savings | p95 latency | Speedup | Verdict | Reason |",
		"|---|---|---|---|---|---|---|---|---|",
	}
	for _, r := range results {
		v := r.Verdict
		lines = append(lines, fmt.Sprintf("| %s | %.1f%% | %.1f | %s | %s | %s | %s | **%s** | %s |",
			cleanCell(r.Name, 80),
			v.PassRate*100,
			v.GapPP,
			fmtCost(r.CostPerCase, r.CostReported),
			fmtOptPct(v.SavingsPct),
			fmtLat(r.P95LatencyMs, r.LatReported),
			fmtOptPct(v.SpeedupPct),
			v.Verdict,
			cleanCell(v.Reason, 200),
		))
	}
	for _, r := range results {
		for _, n := range r.Verdict.Notes {
			lines = append(lines, "", fmt.Sprintf("> **%s**: %s", r.Name, n))
		}
	}
	for _, r := range results {
		lines = append(lines, renderFailingSection(r)...)
	}
	return strings.Join(lines, "\n") + "\n"
}
