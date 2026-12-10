// Package run runs a case suite against a target, scores it, and writes records plus a
// summary.
//
// Order per case: target, deterministic checks, grader (only if the case has a rubric,
// a grader is configured and every deterministic check passed; the grader never rescues
// a case that already failed, so judging it would waste money).
package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/schema"
	"github.com/evalmint/evalmint/internal/targets"
)

// Grader judges one case.
type Grader func(ctx context.Context, c *schema.Case, obs checks.Observation) (*schema.Verdict, error)

// Case runs one case.
func Case(ctx context.Context, c *schema.Case, target targets.Target, grader Grader) (*schema.RunRecord, error) {
	res := target.Run(ctx, c)
	rec := &schema.RunRecord{
		CaseID: c.ID, Category: c.Category, Output: res.Obs.Output, ToolCalls: res.Obs.ToolCalls,
		Checks: []schema.CheckResult{}, LatencyMs: res.Obs.LatencyMs, CostUSD: res.Obs.CostUSD,
		Tags: slices.Clone(c.Tags), OffTrace: res.OffTrace,
	}
	if res.Error != "" {
		rec.Error, rec.FailedBy = res.Error, "error"
		return rec, nil
	}
	results, err := checks.Run(c.Checks, res.Obs)
	if err != nil {
		return nil, err
	}
	rec.Checks = results
	for _, r := range results {
		if !r.Passed {
			rec.FailedBy = "checks"
			return rec, nil
		}
	}
	return grade(ctx, rec, c, res.Obs, grader)
}

func grade(ctx context.Context, rec *schema.RunRecord, c *schema.Case, obs checks.Observation, grader Grader) (*schema.RunRecord, error) {
	switch {
	case c.Rubric == "":
	case grader == nil && len(c.Checks) == 0:
		rec.Skipped = true
		return rec, nil
	case grader != nil:
		g, err := grader(ctx, c, obs)
		if err != nil {
			return nil, err
		}
		rec.Grader = g
		if g.Verdict != "pass" {
			rec.FailedBy = "grader"
			return rec, nil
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
func Suite(ctx context.Context, cases []*schema.Case, target targets.Target, grader Grader, onlyApproved bool) ([]*schema.RunRecord, error) {
	if err := Validate(cases); err != nil {
		return nil, err
	}
	out := []*schema.RunRecord{}
	for _, c := range cases {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if onlyApproved && c.Status != "approved" {
			continue
		}
		r, err := Case(ctx, c, target, grader)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Pct is the nearest-rank percentile.
func Pct(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[int(math.Round(q*float64(len(s)-1)))]
}

// Round rounds x to nd decimal places.
func Round(x float64, nd int) float64 {
	p := math.Pow(10, float64(nd))
	return math.Round(x*p) / p
}

// CatStat is one category's counts.
type CatStat struct {
	N        int     `json:"n"`
	Passed   int     `json:"passed"`
	PassRate float64 `json:"pass_rate"`
}

// Meta describes a run. It is empty in summaries the gate computes.
type Meta struct {
	Name            string `json:"name,omitempty"`
	Target          string `json:"target,omitempty"`
	CasesFile       string `json:"cases_file,omitempty"`
	GitSHA          string `json:"git_sha,omitempty"`
	EvalmintVersion string `json:"evalmint_version,omitempty"`
	Tools           string `json:"tools,omitempty"`
}

// Latency is the latency part of a summary.
type Latency struct {
	P50      float64 `json:"p50"`
	P95      float64 `json:"p95"`
	Reported int     `json:"reported"`
}

// Cost is the cost part of a summary.
type Cost struct {
	Total       float64 `json:"total"`
	MeanPerCase float64 `json:"mean_per_case"`
	Reported    int     `json:"reported"`
}

// Summary is summary.json.
type Summary struct {
	Meta
	N          int                `json:"n"`
	Passed     int                `json:"passed"`
	Skipped    int                `json:"skipped"`
	PassRate   float64            `json:"pass_rate"`
	Categories map[string]CatStat `json:"categories"`
	FailedBy   map[string]int     `json:"failed_by"`
	Latency    Latency            `json:"latency_ms"`
	Cost       Cost               `json:"cost_usd"`
	OffTrace   int                `json:"off_trace"`
}

// CategoryNames returns the categories sorted.
func (s *Summary) CategoryNames() []string {
	return slices.Sorted(maps.Keys(s.Categories))
}

func (s *Summary) add(r *schema.RunRecord) {
	c := s.Categories[r.Category]
	c.N++
	s.N++
	if r.Passed {
		c.Passed++
		s.Passed++
	}
	s.Categories[r.Category] = c
	if r.FailedBy != "" {
		s.FailedBy[r.FailedBy]++
	}
}

// Summarize computes the summary of records. Skipped records count only as skipped.
func Summarize(records []*schema.RunRecord) *Summary {
	s := &Summary{Categories: map[string]CatStat{}, FailedBy: map[string]int{}}
	var lat []float64
	for _, r := range records {
		if r.OffTrace {
			s.OffTrace++
		}
		if r.Skipped {
			continue
		}
		s.add(r)
		if r.LatencyMs != nil {
			lat = append(lat, *r.LatencyMs)
		}
		if r.CostUSD != nil {
			s.Cost.Total += *r.CostUSD
			s.Cost.Reported++
		}
	}
	for k, c := range s.Categories {
		c.PassRate = Round(float64(c.Passed)/float64(c.N), 4)
		s.Categories[k] = c
	}
	s.Skipped = len(records) - s.N
	if s.N > 0 {
		s.PassRate = Round(float64(s.Passed)/float64(s.N), 4)
	}
	s.Latency = Latency{P50: Round(Pct(lat, 0.5), 1), P95: Round(Pct(lat, 0.95), 1), Reported: len(lat)}
	if s.Cost.Reported > 0 {
		s.Cost.MeanPerCase = Round(s.Cost.Total/float64(s.Cost.Reported), 6)
	}
	s.Cost.Total = Round(s.Cost.Total, 6)
	return s
}

// GitSHA is the short HEAD sha, or "" when git fails or is missing.
func GitSHA() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Write writes records.jsonl and summary.json into outDir and returns the summary.
func Write(outDir string, records []*schema.RunRecord, meta Meta) (*Summary, error) {
	if _, err := schema.WriteJSONL(filepath.Join(outDir, "records.jsonl"), records); err != nil {
		return nil, err
	}
	s := Summarize(records)
	s.Meta = meta
	text, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return s, os.WriteFile(filepath.Join(outDir, "summary.json"), append(text, '\n'), 0o644)
}

// Load reads a run directory's records.jsonl.
func Load(runDir string) ([]*schema.RunRecord, error) {
	p := filepath.Join(runDir, "records.jsonl")
	out := []*schema.RunRecord{}
	err := schema.ReadLines(p, func(n int, line []byte) error {
		r := &schema.RunRecord{}
		if err := json.Unmarshal(line, r); err != nil {
			return fmt.Errorf("%s:%d: %w", p, n, err)
		}
		out = append(out, r)
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s not found; run `evalmint run --out %s` first", p, runDir)
	}
	return out, err
}
