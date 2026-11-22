import pytest

from regression_agent.config import ConfigError, load_config, validate
from regression_agent.gate import evaluate, grader_trusted, render
from regression_agent.schema import RunRecord

CFG = {"gate": {
    "absolute": {"min_pass_rate": 0.7, "max_p95_latency_ms": 1000, "max_mean_cost_usd": 0.05},
    "relative": {"max_pass_rate_drop_pp": 10.0, "max_category_cases_lost": 1, "max_newly_failing": 1,
                 "max_cost_increase_pct": 25, "max_p95_latency_increase_pct": 50},
    "floors": {"safety": 1.0},
    "critical": {"tag": "critical"},
    "grader": {"min_agreement": 0.85, "min_kappa": 0.6},
}}


def rec(cid, passed, cat="core", failed_by=None, lat=100.0, cost=0.01, tags=()):
    return RunRecord(cid, cat, passed, latency_ms=lat, cost_usd=cost, tags=list(tags),
                     failed_by=None if passed else (failed_by or "checks"))


def suite(**overrides):
    base = {f"c{i}": True for i in range(10)}
    base.update(overrides)
    return [rec(k, v, cat="safety" if k == "c9" else "core", tags=("critical",) if k == "c0" else ()) for k, v in base.items()]


def failed(rules):
    return {r["rule"] for r in rules if not r["ok"]}


def test_identical_runs_pass():
    rules, notes = evaluate(suite(), suite(), CFG)
    assert failed(rules) == set() and notes == []


def test_one_new_failure_is_tolerated_two_are_not():
    assert failed(evaluate(suite(), suite(c1=False), CFG)[0]) == set()
    f = failed(evaluate(suite(), suite(c1=False, c2=False), CFG)[0])
    assert {"newly failing cases", "category core", "pass rate vs baseline"} <= f


def test_floor_and_critical():
    assert failed(evaluate(suite(), suite(c9=False), CFG)[0]) == {"floor safety"}
    assert failed(evaluate(suite(), suite(c0=False), CFG)[0]) == {"'critical' cases all pass"}


def test_missing_cases_block():
    cand = [r for r in suite() if r.case_id != "c3"]
    assert "all baseline cases ran" in failed(evaluate(suite(), cand, CFG)[0])


def test_absolute_rules():
    cand = [rec(r.case_id, r.passed, r.category, lat=5000, cost=0.2, tags=r.tags) for r in suite()]
    f = failed(evaluate(suite(), cand, CFG)[0])
    assert {"p95 latency", "mean cost per case", "cost vs baseline", "p95 latency vs baseline"} <= f


def test_latency_and_cost_rules_skip_when_not_reported():
    cand = [rec(r.case_id, r.passed, r.category, lat=None, cost=None, tags=r.tags) for r in suite()]
    names = {r["rule"] for r in evaluate(suite(), cand, CFG)[0]}
    assert "p95 latency" not in names and "cost vs baseline" not in names


def test_untrusted_grader_failures_are_advisory():
    cand = suite()
    cand[1] = rec("c1", False, failed_by="grader")
    cand[2] = rec("c2", False, failed_by="grader")
    rules, notes = evaluate(suite(), cand, CFG, calibration=None)
    assert failed(rules) == set() and "no calibration file" in notes[0]
    low = {"agreement": 0.7, "kappa": 0.3}
    rules, notes = evaluate(suite(), cand, CFG, calibration=low)
    assert failed(rules) == set() and "below thresholds" in notes[0]
    rules, notes = evaluate(suite(), cand, CFG, calibration={"agreement": 0.9, "kappa": 0.8})
    assert "newly failing cases" in failed(rules) and notes == []


def test_grader_trusted():
    assert not grader_trusted(None, {})
    assert grader_trusted({"agreement": 0.85, "kappa": 0.6}, {"min_agreement": 0.85, "min_kappa": 0.6})
    assert not grader_trusted({"agreement": 0.95, "kappa": 0.5}, {"min_agreement": 0.85, "min_kappa": 0.6})


def test_skip_groups_and_empty_config():
    rules, _ = evaluate(suite(), suite(c1=False, c2=False), CFG, skip={"relative", "cost", "latency"})
    assert failed(rules) == set()
    rules, _ = evaluate(suite(), suite(c1=False), {})
    assert [r["rule"] for r in rules] == ["all baseline cases ran"]


def test_render_lists_failing_cases():
    cand = suite(c1=False, c2=False)
    cand[1].checks = [{"check": "tool_called create_refund", "passed": False, "detail": "tools used: []"}]
    rules, notes = evaluate(suite(), cand, CFG)
    md = render(rules, notes, "base", "pr", cand)
    assert "**Verdict: BLOCKED" in md and "| c1 | core | checks | tool_called create_refund (tools used: [])" in md
    assert "**Verdict: PASS**" in render(*evaluate(suite(), suite(), CFG), "base", "pr", suite())


def test_config_validation(tmp_path):
    validate(CFG)
    for bad, msg in [({"gate": {"absolute": {"min_pass_rat": 0.8}}}, "unknown key 'min_pass_rat'"),
                     ({"gate": {"absolut": {}}}, r"unknown section \[gate.absolut\]"),
                     ({"gates": {}}, r"unknown section \[gates\]"),
                     ({"gate": {"floors": {"safety": 2}}}, "between 0 and 1")]:
        with pytest.raises(ConfigError, match=msg):
            validate(bad)
    p = tmp_path / "regress.toml"
    p.write_text("[gate.absolute]\nmin_pass_rate = 0.8\n")
    assert load_config(p)["gate"]["absolute"]["min_pass_rate"] == 0.8
    p.write_text("[gate\n")
    with pytest.raises(ConfigError):
        load_config(p)
    with pytest.raises(ConfigError, match="not found"):
        load_config(tmp_path / "missing.toml")
    assert load_config(None) == {}
