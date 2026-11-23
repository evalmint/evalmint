package switchverdict

import (
	"fmt"
	"testing"

	"github.com/smartywak/evalmint/internal/config"
	"github.com/smartywak/evalmint/internal/schema"
)

func cfg(t *testing.T) *config.Config {
	c, err := config.Parse("[gate.relative]\nmax_pass_rate_drop_pp = 3.0\nmax_newly_failing = 0\n[gate.critical]\ntag = \"critical\"\n")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func runOf(passes int, cost, lat float64, critFail bool) []*schema.RunRecord {
	var recs []*schema.RunRecord
	for i := 0; i < 20; i++ {
		r := &schema.RunRecord{CaseID: fmt.Sprintf("c%d", i), Category: "core", Passed: i < passes, LatencyMs: &lat, CostUSD: &cost}
		if !r.Passed {
			r.FailedBy = "checks"
		}
		recs = append(recs, r)
	}
	crit := &schema.RunRecord{CaseID: "crit", Category: "safety", Passed: !critFail, Tags: []string{"critical"}, LatencyMs: &lat, CostUSD: &cost}
	if critFail {
		crit.FailedBy = "checks"
	}
	return append(recs, crit)
}

func TestSwitchVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name string
		cand []*schema.RunRecord
		want string
	}{
		{"same quality, 60% cheaper", runOf(18, 0.004, 1000, false), "switch"},
		{"same quality, only 5% cheaper", runOf(18, 0.0095, 1000, false), "wait"},
		{"same quality, pricier", runOf(18, 0.02, 1000, false), "stay"},
		{"same cost, 50% faster", runOf(18, 0.0099, 500, false), "switch"},
		{"one case lost: gap 4.8 pp, within wait_gap_pp", runOf(17, 0.004, 1000, false), "wait"},
		{"gap too large", runOf(15, 0.004, 1000, false), "stay"},
		{"a critical case fails", runOf(18, 0.004, 1000, true), "stay"},
	} {
		v := Decide(runOf(18, 0.01, 1000, false), tc.cand, cfg(t), nil)
		if v.Verdict != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.name, v.Verdict, v.Reason, tc.want)
		}
	}
}
