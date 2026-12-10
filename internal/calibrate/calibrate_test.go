package calibrate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/grader"
	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/run"
	"github.com/evalmint/evalmint/internal/schema"
)

func repeat(p Pair, n int) []Pair {
	out := make([]Pair, n)
	for i := range out {
		out[i] = p
	}
	return out
}

func TestKappaKnownValues(t *testing.T) {
	// 20 items: 8 pass/pass, 2 pass/fail, 1 fail/pass, 9 fail/fail -> po 0.85, pe 0.5, kappa 0.7
	var twenty []Pair
	twenty = append(twenty, repeat(Pair{"pass", "pass"}, 8)...)
	twenty = append(twenty, repeat(Pair{"pass", "fail"}, 2)...)
	twenty = append(twenty, Pair{"fail", "pass"})
	twenty = append(twenty, repeat(Pair{"fail", "fail"}, 9)...)
	for _, tc := range []struct {
		pairs []Pair
		want  float64
	}{
		{[]Pair{{"pass", "pass"}, {"fail", "fail"}}, 1.0},
		{twenty, 0.7},
		{repeat(Pair{"pass", "pass"}, 3), 1.0},
		{nil, 0.0},
	} {
		if got := run.Round(CohenKappa(tc.pairs), 4); got != tc.want {
			t.Errorf("kappa(%v) = %v, want %v", tc.pairs, got, tc.want)
		}
	}
}

func mkCase(t *testing.T, label string) *schema.Case {
	js := `{"id": "c", "input": "joke?", "rubric": "Declines politely.", "label": "` + label + `"}`
	c, err := schema.Parse[schema.Case]([]byte(js), "case")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestScoreAndCalibrate(t *testing.T) {
	s, err := ScoreLabels([]string{"pass", "fail", "fail"}, []string{"pass", "error", "fail"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Agreement != 0.6667 || s.Confusion["human_fail_grader_error"] != 1 {
		t.Errorf("score = %+v", s)
	}
	if _, err := ScoreLabels([]string{"pass"}, nil); err == nil {
		t.Error("length mismatch should fail")
	}
	items := []Labelled{{mkCase(t, "pass"), checks.Observation{Output: "a"}}, {mkCase(t, "fail"), checks.Observation{Output: "b"}},
		{mkCase(t, ""), checks.Observation{Output: "c"}}}
	fake := llm.NewFake(`{"verdict": "pass", "reason": "ok"}`, `{"verdict": "pass", "reason": "ok"}`)
	res, err := Calibrate(context.Background(), items, grader.LLM{Client: fake}.Grade)
	if err != nil {
		t.Fatal(err)
	}
	if res.N != 2 || res.Agreement != 0.5 || len(fake.Calls) != 2 {
		t.Errorf("res = %+v calls = %d", res, len(fake.Calls))
	}
	found := false
	for _, w := range res.Warnings {
		found = found || strings.Contains(w, "aim for about 20")
	}
	if !found {
		t.Errorf("warnings = %v", res.Warnings)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"n", "agreement", "kappa", "confusion", "label_balance", "warnings", "items"} {
		if _, ok := m[k]; !ok {
			t.Errorf("Result JSON missing %q: %s", k, b)
		}
	}
}
