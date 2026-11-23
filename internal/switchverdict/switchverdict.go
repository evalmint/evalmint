// Package switchverdict gives the model-switch verdict: switch, wait or stay, from a
// baseline run and a candidate-model run.
//
// The decision is deterministic. Model adapters that produce the candidate run arrive
// later; until then a candidate run is any `evalmint run` output, for example the team's
// agent run with MODEL=<candidate>.
package switchverdict

import (
	"fmt"
	"strings"

	"github.com/smartywak/evalmint/internal/config"
	"github.com/smartywak/evalmint/internal/gate"
	"github.com/smartywak/evalmint/internal/run"
	"github.com/smartywak/evalmint/internal/schema"
)

// Policy is the [switch] section with defaults filled in.
type Policy struct {
	MinSavingsPct, MinSpeedupPct, WaitGapPP float64
}

func or(p *float64, def float64) float64 {
	if p == nil {
		return def
	}
	return *p
}

// PolicyFrom fills in the defaults: 20% savings, 30% speedup, 5 pp wait gap.
func PolicyFrom(s config.Switch) Policy {
	return Policy{or(s.MinSavingsPct, 20), or(s.MinSpeedupPct, 30), or(s.WaitGapPP, 5)}
}

// Verdict is one candidate's verdict. SavingsPct and SpeedupPct are nil when unknown.
type Verdict struct {
	Verdict          string
	Reason           string
	PassRate         float64
	BaselinePassRate float64
	GapPP            float64
	SavingsPct       *float64
	SpeedupPct       *float64
	Rules            []gate.Rule
	Notes            []string
}

func failing(rules []gate.Rule) string {
	var names []string
	for _, r := range rules {
		if !r.OK {
			names = append(names, r.Rule)
		}
	}
	return strings.Join(names, ", ")
}

// gain is the percentage by which cand is below base, or nil when unknown.
func gain(base, cand float64, reported int) *float64 {
	if base <= 0 || reported == 0 {
		return nil
	}
	v := run.Round((1-cand/base)*100, 1)
	return &v
}

func criticalOK(rules []gate.Rule) bool {
	for _, r := range rules {
		if strings.HasSuffix(r.Rule, "cases all pass") && !r.OK {
			return false
		}
	}
	return true
}

func above(p *float64, min float64) bool { return p != nil && *p >= min }

func positive(p *float64) bool { return p != nil && *p > 0 }

// choose applies the verdict rules to a filled-in Verdict.
func choose(v *Verdict, p Policy) {
	qualityOK := !gate.Blocked(v.Rules)
	switch {
	case qualityOK && (above(v.SavingsPct, p.MinSavingsPct) || above(v.SpeedupPct, p.MinSpeedupPct)):
		v.Verdict, v.Reason = "switch", "passes the quality gate and is materially cheaper or faster"
	case qualityOK && (positive(v.SavingsPct) || positive(v.SpeedupPct)):
		v.Verdict, v.Reason = "wait", "passes the quality gate but the savings do not justify a change yet"
	case qualityOK:
		v.Verdict, v.Reason = "stay", "passes the quality gate but is neither cheaper nor faster"
	case criticalOK(v.Rules) && v.GapPP <= p.WaitGapPP:
		v.Verdict, v.Reason = "wait", fmt.Sprintf("within %g pp of baseline but fails: %s", p.WaitGapPP, failing(v.Rules))
	default:
		v.Verdict, v.Reason = "stay", "fails: "+failing(v.Rules)
	}
}

// Decide computes the verdict for a candidate run against the baseline run. Only the
// quality rules apply: a cheaper model is expected to change cost and latency.
func Decide(base, cand []*schema.RunRecord, cfg *config.Config, calib *gate.Calibration) Verdict {
	rules, notes := gate.Evaluate(base, cand, cfg.Gate, calib, map[string]bool{"cost": true, "latency": true})
	trust := gate.GraderTrusted(calib, cfg.Gate.Grader)
	bs, cs := run.Summarize(gate.Effective(base, trust)), run.Summarize(gate.Effective(cand, trust))
	v := Verdict{
		PassRate: cs.PassRate, BaselinePassRate: bs.PassRate, GapPP: run.Round((bs.PassRate-cs.PassRate)*100, 2),
		SavingsPct: gain(bs.Cost.MeanPerCase, cs.Cost.MeanPerCase, cs.Cost.Reported),
		SpeedupPct: gain(bs.Latency.P95, cs.Latency.P95, cs.Latency.Reported),
		Rules:      rules, Notes: notes,
	}
	choose(&v, PolicyFrom(cfg.Switch))
	return v
}
