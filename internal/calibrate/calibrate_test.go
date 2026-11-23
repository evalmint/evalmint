package calibrate

import (
	"strings"
	"testing"

	"github.com/smartywak/evalmint/internal/checks"
	"github.com/smartywak/evalmint/internal/grader"
	"github.com/smartywak/evalmint/internal/llm"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/schema"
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
		if got := pyc.RoundF(CohenKappa(tc.pairs), 4); got != tc.want {
			t.Errorf("kappa(%v) = %v, want %v", tc.pairs, got, tc.want)
		}
	}
}

func mkCase(t *testing.T, label string) *schema.Case {
	d := pyc.MustObject(`{"id": "c", "input": "joke?", "rubric": "Declines politely."}`)
	if label != "" {
		d.Set("label", label)
	}
	c, err := schema.CaseFrom(d, "case")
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
	if v, _ := s.Confusion.Get("human_fail_grader_error"); s.Agreement != pyc.RoundF(2.0/3, 4) || !pyc.Equal(v, 1) {
		t.Errorf("score = %+v", s)
	}
	if _, err := ScoreLabels([]string{"pass"}, nil); err == nil {
		t.Error("length mismatch should fail")
	}
	items := []Labelled{{mkCase(t, "pass"), checks.Observation{Output: "a"}}, {mkCase(t, "fail"), checks.Observation{Output: "b"}},
		{mkCase(t, ""), checks.Observation{Output: "c"}}}
	fake := llm.NewFake(pyc.MustObject(`{"verdict": "pass", "reason": "ok"}`), pyc.MustObject(`{"verdict": "pass", "reason": "ok"}`))
	res, err := Calibrate(items, grader.LLM{Client: fake}.Grade)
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
}
