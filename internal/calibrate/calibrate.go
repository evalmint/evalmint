// Package calibrate runs the grader on human-labelled cases and measures agreement.
//
// The gate trusts grader verdicts only when agreement and Cohen's kappa clear the
// thresholds in [gate.grader]. Errors from the grader count as disagreement.
package calibrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/run"
	"github.com/evalmint/evalmint/internal/schema"
)

// Pair is one (human, grader) label pair.
type Pair struct{ Human, Grader string }

// CohenKappa is Cohen's kappa over label pairs; 0 for no pairs, 1 when chance agreement is 1.
func CohenKappa(pairs []Pair) float64 {
	n := float64(len(pairs))
	if n == 0 {
		return 0.0
	}
	agree := 0
	labels := []string{}
	seen := map[string]bool{}
	add := func(l string) {
		if !seen[l] {
			seen[l] = true
			labels = append(labels, l)
		}
	}
	for _, p := range pairs {
		if p.Human == p.Grader {
			agree++
		}
		add(p.Human)
		add(p.Grader)
	}
	po := float64(agree) / n
	pe := 0.0
	for _, lab := range labels {
		a, b := 0, 0
		for _, p := range pairs {
			if p.Human == lab {
				a++
			}
			if p.Grader == lab {
				b++
			}
		}
		pe += (float64(a) / n) * (float64(b) / n)
	}
	if pe == 1 {
		return 1.0
	}
	return (po - pe) / (1 - pe)
}

// Score is the calibration score.
type Score struct {
	N            int            `json:"n"`
	Agreement    float64        `json:"agreement"`
	Kappa        float64        `json:"kappa"`
	Confusion    map[string]int `json:"confusion"` // human_<h>_grader_<g> -> count
	LabelBalance map[string]int `json:"label_balance"`
}

// ScoreLabels compares human labels with grader verdicts.
func ScoreLabels(human, grader []string) (Score, error) {
	if len(human) != len(grader) {
		return Score{}, errors.New("human and grader label lists differ in length")
	}
	pairs := make([]Pair, len(human))
	agree := 0
	for i := range human {
		pairs[i] = Pair{human[i], grader[i]}
		if human[i] == grader[i] {
			agree++
		}
	}
	conf := map[string]int{}
	for _, h := range []string{"pass", "fail"} {
		for _, g := range []string{"pass", "fail", "error"} {
			n := 0
			for _, p := range pairs {
				if p.Human == h && p.Grader == g {
					n++
				}
			}
			conf[fmt.Sprintf("human_%s_grader_%s", h, g)] = n
		}
	}
	s := Score{N: len(pairs), Kappa: run.Round(CohenKappa(pairs), 4), Confusion: conf,
		LabelBalance: map[string]int{"pass": 0, "fail": 0}}
	if len(pairs) > 0 {
		s.Agreement = run.Round(float64(agree)/float64(len(pairs)), 4)
	}
	for _, h := range human {
		if h == "pass" || h == "fail" {
			s.LabelBalance[h]++
		}
	}
	return s, nil
}

// Item is one labelled case with the grader's verdict.
type Item struct {
	CaseID string `json:"case_id"`
	Human  string `json:"human"`
	Grader string `json:"grader"`
	Reason string `json:"reason"`
}

// Result is the calibration report.
type Result struct {
	Score
	Warnings []string `json:"warnings"`
	Items    []Item   `json:"items"`
}

// Labelled is a labelled case with the output the human labelled.
type Labelled struct {
	Case *schema.Case
	Obs  checks.Observation
}

// Calibrate grades every labelled rubric case and scores agreement with the labels.
func Calibrate(ctx context.Context, items []Labelled, grader run.Grader) (Result, error) {
	var human, verdicts []string
	rows := []Item{}
	for _, it := range items {
		c := it.Case
		if c.Label == "" || c.Rubric == "" {
			continue
		}
		g, err := grader(ctx, c, it.Obs)
		if err != nil {
			return Result{}, err
		}
		v := g.Verdict
		if v == "" {
			v = "error"
		}
		human = append(human, c.Label)
		verdicts = append(verdicts, v)
		rows = append(rows, Item{CaseID: c.ID, Human: c.Label, Grader: v, Reason: g.Reason})
	}
	s, err := ScoreLabels(human, verdicts)
	if err != nil {
		return Result{}, err
	}
	warn := []string{}
	if s.N < 15 {
		warn = append(warn, fmt.Sprintf("only %d labelled rubric cases; aim for about 20", s.N))
	}
	if min(s.LabelBalance["pass"], s.LabelBalance["fail"]) < 5 {
		warn = append(warn, "fewer than 5 cases of one label; kappa is unstable")
	}
	return Result{Score: s, Warnings: warn, Items: rows}, nil
}
