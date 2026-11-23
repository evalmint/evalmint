// Package run runs a case suite against a target, scores it, and writes records plus a
// summary.
//
// Order per case: target, deterministic checks, grader (only if the case has a rubric,
// a grader is configured and every deterministic check passed; the grader never rescues
// a case that already failed, so judging it would waste money).
package run

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"time"

	"github.com/smartywak/evalmint/internal/checks"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/schema"
	"github.com/smartywak/evalmint/internal/targets"
)

// Grader judges one case. It returns an object with "verdict" ("pass", "fail" or
// "error"), "reason" and "cost_usd".
type Grader func(c *schema.Case, obs checks.Observation) (*pyc.Object, error)

// Case runs one case.
func Case(c *schema.Case, target targets.Target, grader Grader) (*schema.RunRecord, error) {
	res := target.Run(c)
	rec := &schema.RunRecord{
		CaseID: c.ID, Category: c.Category, Output: res.Obs.Output, ToolCalls: res.Obs.ToolCalls,
		Checks: []*pyc.Object{}, LatencyMs: res.Obs.LatencyMs, CostUSD: res.Obs.CostUSD,
		Tags: append([]any{}, c.Tags...),
	}
	if res.Error != "" {
		e := res.Error
		rec.Error, rec.FailedBy = &e, "error"
		return rec, nil
	}
	results, err := checks.Run(c.Checks, res.Obs)
	if err != nil {
		return nil, err
	}
	allPassed := true
	for _, r := range results {
		rec.Checks = append(rec.Checks, r.ToObject())
		allPassed = allPassed && r.Passed
	}
	if !allPassed {
		rec.FailedBy = "checks"
		return rec, nil
	}
	if c.HasRubric() {
		if grader == nil {
			if len(c.Checks) == 0 {
				rec.Skipped = true
				return rec, nil
			}
		} else {
			g, err := grader(c, res.Obs)
			if err != nil {
				return nil, err
			}
			rec.Grader = g
			if v, _ := g.GetOr("verdict", nil).(string); v != "pass" {
				rec.FailedBy = "grader"
				return rec, nil
			}
		}
	}
	rec.Passed = true
	return rec, nil
}

// Validate checks every check spec of every case, so a bad spec stops the run before
// the agent is called even once.
func Validate(cases []*schema.Case) error {
	for _, c := range cases {
		for _, spec := range c.Checks {
			if err := checks.ValidateSpec(spec); err != nil {
				return fmt.Errorf("case '%s': %w", c.ID, err)
			}
		}
	}
	return nil
}

// Suite validates every case, then runs every case, or only approved ones.
func Suite(cases []*schema.Case, target targets.Target, grader Grader, onlyApproved bool) ([]*schema.RunRecord, error) {
	if err := Validate(cases); err != nil {
		return nil, err
	}
	out := []*schema.RunRecord{}
	for _, c := range cases {
		if onlyApproved && c.Status != "approved" {
			continue
		}
		r, err := Case(c, target, grader)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Pct is the nearest-rank percentile with Python's round-half-even index.
func Pct(xs []any, q float64) any {
	if len(xs) == 0 {
		return 0.0
	}
	s := pyc.SortStable(xs)
	i := int(math.RoundToEven(q * float64(len(s)-1)))
	return s[max(0, min(len(s)-1, i))]
}

// CatStat is one category's counts.
type CatStat struct {
	N, Passed int
	PassRate  float64
}

// Summary is summary.json. Numbers that Python may write as int or float (P50, P95,
// CostTotal) keep their kind.
type Summary struct {
	Meta         *pyc.Object
	N            int
	Passed       int
	Skipped      int
	PassRate     float64
	Categories   map[string]CatStat
	FailedBy     map[string]int
	P50, P95     any
	LatReported  int
	CostTotal    any
	CostMean     float64
	CostReported int
}

// Cat returns a category's stats, and whether it exists.
func (s *Summary) Cat(name string) (CatStat, bool) {
	c, ok := s.Categories[name]
	return c, ok
}

// CategoryNames returns the categories sorted, as Python's sorted(cats.items()).
func (s *Summary) CategoryNames() []string {
	var out []string
	for k := range s.Categories {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Summarize computes the summary of records, with meta keys first.
func Summarize(records []*schema.RunRecord, meta *pyc.Object) *Summary {
	s := &Summary{Meta: meta, Categories: map[string]CatStat{}, FailedBy: map[string]int{}}
	var lat, costs []any
	for _, r := range records {
		if r.Skipped {
			continue
		}
		c := s.Categories[r.Category]
		c.N++
		s.N++
		if r.Passed {
			c.Passed++
			s.Passed++
		}
		s.Categories[r.Category] = c
		if r.LatencyMs != nil {
			lat = append(lat, r.LatencyMs)
		}
		if r.CostUSD != nil {
			costs = append(costs, r.CostUSD)
		}
		if r.FailedBy != "" {
			s.FailedBy[r.FailedBy]++
		}
	}
	for k, c := range s.Categories {
		c.PassRate = pyc.RoundF(float64(c.Passed)/float64(c.N), 4)
		s.Categories[k] = c
	}
	s.Skipped = len(records) - s.N
	if s.N > 0 {
		s.PassRate = pyc.RoundF(float64(s.Passed)/float64(s.N), 4)
	}
	s.P50 = pyc.Round(Pct(lat, 0.5), 1)
	s.P95 = pyc.Round(Pct(lat, 0.95), 1)
	s.LatReported = len(lat)
	total := pyc.Sum(costs)
	s.CostTotal = pyc.Round(total, 6)
	if len(costs) > 0 {
		s.CostMean = pyc.RoundF(pyc.F(total)/float64(len(costs)), 6)
	}
	s.CostReported = len(costs)
	return s
}

// ToObject is the summary dict in Python's key order.
func (s *Summary) ToObject() *pyc.Object {
	o := pyc.NewObject()
	if s.Meta != nil {
		o = s.Meta.Copy()
	}
	cats := pyc.NewObject()
	for _, k := range s.CategoryNames() {
		c := s.Categories[k]
		cats.Set(k, pyc.NewObject("n", c.N, "passed", c.Passed, "pass_rate", c.PassRate))
	}
	var fkeys []string
	for k := range s.FailedBy {
		fkeys = append(fkeys, k)
	}
	sort.Strings(fkeys)
	fb := pyc.NewObject()
	for _, k := range fkeys {
		fb.Set(k, s.FailedBy[k])
	}
	o.Set("n", s.N)
	o.Set("passed", s.Passed)
	o.Set("skipped", s.Skipped)
	o.Set("pass_rate", s.PassRate)
	o.Set("categories", cats)
	o.Set("failed_by", fb)
	o.Set("latency_ms", pyc.NewObject("p50", s.P50, "p95", s.P95, "reported", s.LatReported))
	o.Set("cost_usd", pyc.NewObject("total", s.CostTotal, "mean_per_case", s.CostMean, "reported", s.CostReported))
	return o
}

// GitSHA is the short HEAD sha, or nil when git fails or is missing.
func GitSHA() any {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return nil
	}
	if s := pyc.Strip(string(out)); s != "" {
		return s
	}
	return nil
}

// Write writes records.jsonl and summary.json into outDir and returns the summary.
func Write(outDir string, records []*schema.RunRecord, meta *pyc.Object) (*Summary, error) {
	if err := pyc.MkdirAll(outDir); err != nil {
		return nil, err
	}
	if _, err := schema.WriteJSONL(pyc.PathJoin(outDir, "records.jsonl"), records); err != nil {
		return nil, err
	}
	s := Summarize(records, meta)
	text := pyc.Dumps(s.ToObject(), pyc.DumpOpts{Indent: 2}) + "\n"
	if err := pyc.WriteText(pyc.PathJoin(outDir, "summary.json"), text); err != nil {
		return nil, err
	}
	return s, nil
}

// NotFoundError is Python's FileNotFoundError raised with a message.
type NotFoundError struct{ Msg string }

func (e *NotFoundError) Error() string { return e.Msg }

// Load reads a run directory's records.jsonl.
func Load(runDir string) ([]*schema.RunRecord, error) {
	p := pyc.PathJoin(runDir, "records.jsonl")
	if _, err := os.Stat(p); err != nil {
		return nil, &NotFoundError{fmt.Sprintf("%s not found; run `evalmint run --out %s` first", p, runDir)}
	}
	text, err := pyc.ReadText(p)
	if err != nil {
		return nil, err
	}
	out := []*schema.RunRecord{}
	for _, line := range pyc.Lines(text) {
		if pyc.Strip(line) == "" {
			continue
		}
		v, err := pyc.Loads(line)
		if err != nil {
			return nil, err
		}
		r, err := schema.RunRecordFrom(v)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
