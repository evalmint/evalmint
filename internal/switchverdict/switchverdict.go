// Package switchverdict gives the model-switch verdict: switch, wait or stay, from a
// baseline run and a candidate-model run.
//
// The decision is deterministic. Model adapters that produce the candidate run arrive in
// week 3; until then a candidate run is any `evalmint run` output, for example the team's
// agent run with MODEL=<candidate>.
package switchverdict

import (
	"fmt"
	"strings"

	"github.com/smartywak/evalmint/internal/gate"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/run"
	"github.com/smartywak/evalmint/internal/schema"
)

// Defaults are the [switch] defaults.
var Defaults = map[string]float64{"min_savings_pct": 20.0, "min_speedup_pct": 30.0, "wait_gap_pp": 5.0}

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

// Decide computes the verdict for a candidate run against the baseline run.
func Decide(base, cand []*schema.RunRecord, cfg, calibration *pyc.Object) (Verdict, error) {
	if cfg == nil {
		cfg = pyc.NewObject()
	}
	policy := map[string]float64{}
	for k, v := range Defaults {
		policy[k] = v
	}
	if sw := cfg.Obj("switch"); sw != nil {
		for _, k := range sw.Keys() {
			v, _ := sw.Get(k)
			f, ok := pyc.Number(v)
			if !ok {
				return Verdict{}, fmt.Errorf("[switch] %s must be a number", k)
			}
			policy[k] = f
		}
	}
	// Quality rules only: a cheaper model is expected to change cost and latency.
	rules, notes, err := gate.Evaluate(base, cand, cfg, calibration, map[string]bool{"cost": true, "latency": true})
	if err != nil {
		return Verdict{}, err
	}
	qualityOK := !gate.Blocked(rules)
	g := cfg.Obj("gate")
	trust, err := gate.GraderTrusted(calibration, g.Obj("grader"))
	if err != nil {
		return Verdict{}, err
	}
	bs, cs := run.Summarize(gate.Effective(base, trust), nil), run.Summarize(gate.Effective(cand, trust), nil)
	gap := pyc.RoundF((bs.PassRate-cs.PassRate)*100, 2)

	var savings, speedup *float64
	if bc, cc := bs.CostMean, cs.CostMean; bc > 0 && cs.CostReported > 0 {
		v := pyc.RoundF((1-cc/bc)*100, 1)
		savings = &v
	}
	if bl, cl := pyc.F(bs.P95), pyc.F(cs.P95); bl > 0 && cs.LatReported > 0 {
		v := pyc.RoundF((1-cl/bl)*100, 1)
		speedup = &v
	}
	worthIt := (savings != nil && *savings >= policy["min_savings_pct"]) ||
		(speedup != nil && *speedup >= policy["min_speedup_pct"])
	criticalOK := true
	for _, r := range rules {
		if strings.HasSuffix(r.Rule, "cases all pass") && !r.OK {
			criticalOK = false
		}
	}
	orZero := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return *p
	}

	var v, why string
	switch {
	case qualityOK && worthIt:
		v, why = "switch", "passes the quality gate and is materially cheaper or faster"
	case qualityOK && (orZero(savings) > 0 || orZero(speedup) > 0):
		v, why = "wait", "passes the quality gate but the savings do not justify a change yet"
	case qualityOK:
		v, why = "stay", "passes the quality gate but is neither cheaper nor faster"
	case criticalOK && gap <= policy["wait_gap_pp"]:
		v, why = "wait", fmt.Sprintf("within %s pp of baseline but fails: %s", pyc.FormatG(policy["wait_gap_pp"]), failing(rules))
	default:
		v, why = "stay", "fails: "+failing(rules)
	}
	return Verdict{Verdict: v, Reason: why, PassRate: cs.PassRate, BaselinePassRate: bs.PassRate, GapPP: gap,
		SavingsPct: savings, SpeedupPct: speedup, Rules: rules, Notes: notes}, nil
}
