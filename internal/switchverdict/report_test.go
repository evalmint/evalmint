package switchverdict

import (
	"fmt"
	"strings"
	"testing"

	"github.com/evalmint/evalmint/internal/run"
	"github.com/evalmint/evalmint/internal/schema"
)

func TestEvaluateCandidateAndRender(t *testing.T) {
	base := runOf(18, 0.01, 1000, false)
	cheaper := runOf(18, 0.004, 800, false)
	weaker := runOf(15, 0.004, 600, false)
	// Add a check detail to one newly failing case in weaker.
	weaker[15].Checks = []schema.CheckResult{{Check: "contains", Passed: false, Detail: "missing 'refund'"}}

	c := cfg(t)
	results := []CandidateResult{
		EvaluateCandidate("qwen-local", base, cheaper, c, nil),
		EvaluateCandidate("tiny-model", base, weaker, c, nil),
	}

	if results[0].Verdict.Verdict != "switch" {
		t.Fatalf("qwen-local verdict = %s, want switch", results[0].Verdict.Verdict)
	}
	if len(results[0].NewlyFailing) != 0 {
		t.Errorf("qwen-local newly failing = %d, want 0", len(results[0].NewlyFailing))
	}
	if results[1].Verdict.Verdict != "stay" {
		t.Fatalf("tiny-model verdict = %s, want stay", results[1].Verdict.Verdict)
	}
	if len(results[1].NewlyFailing) != 3 {
		t.Errorf("tiny-model newly failing = %d, want 3", len(results[1].NewlyFailing))
	}

	md := Render("main", run.Summarize(base), results)
	for _, want := range []string{
		"## Model switch report (baseline: main)",
		"| qwen-local |",
		"**switch**",
		"| tiny-model |",
		"**stay**",
		"$0.00400",
		"60.0%",
		"### Top newly failing cases: tiny-model",
		"| c15 | core | checks | contains (missing 'refund') |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("report missing %q:\n%s", want, md)
		}
	}
}

func TestRenderCapsNewlyFailing(t *testing.T) {
	var base, cand []*schema.RunRecord
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("case-%02d", i)
		base = append(base, &schema.RunRecord{CaseID: id, Category: "core", Passed: true})
		cand = append(cand, &schema.RunRecord{CaseID: id, Category: "core", Passed: false, FailedBy: "error", Error: "boom"})
	}
	res := EvaluateCandidate("broken", base, cand, cfg(t), nil)
	md := Render("main", run.Summarize(base), []CandidateResult{res})
	if !strings.Contains(md, "... and 5 more newly failing case(s).") {
		t.Errorf("expected truncation note:\n%s", md)
	}
}
