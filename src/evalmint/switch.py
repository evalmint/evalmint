"""Model-switch verdict: switch, wait or stay, from a baseline run and a candidate-model run.

The decision is deterministic. Model adapters that produce the candidate run (Anthropic API,
OpenAI-compatible endpoints such as vLLM or Ollama) arrive in week 3; until then a candidate
run is any `evalmint run` output, for example the team's agent run with MODEL=<candidate>.
"""

from __future__ import annotations

from .gate import evaluate, grader_trusted, effective
from .run import summarize
from .schema import RunRecord

DEFAULTS = {"min_savings_pct": 20.0, "min_speedup_pct": 30.0, "wait_gap_pp": 5.0}


def verdict(base: list[RunRecord], cand: list[RunRecord], cfg: dict, calibration: dict | None = None) -> dict:
    policy = {**DEFAULTS, **cfg.get("switch", {})}
    # Quality rules only: a cheaper model is expected to change cost and latency.
    rules, notes = evaluate(base, cand, cfg, calibration, skip={"cost", "latency"})
    quality_ok = all(r["ok"] for r in rules)
    trust = grader_trusted(calibration, cfg.get("gate", {}).get("grader", {}))
    bs, cs = summarize(effective(base, trust)), summarize(effective(cand, trust))
    gap_pp = round((bs["pass_rate"] - cs["pass_rate"]) * 100, 2)

    bc, cc = bs["cost_usd"]["mean_per_case"], cs["cost_usd"]["mean_per_case"]
    savings = round((1 - cc / bc) * 100, 1) if bc > 0 and cs["cost_usd"]["reported"] else None
    bl, cl = bs["latency_ms"]["p95"], cs["latency_ms"]["p95"]
    speedup = round((1 - cl / bl) * 100, 1) if bl > 0 and cs["latency_ms"]["reported"] else None
    worth_it = (savings is not None and savings >= policy["min_savings_pct"]) or \
               (speedup is not None and speedup >= policy["min_speedup_pct"])
    critical_ok = all(r["ok"] for r in rules if r["rule"].endswith("cases all pass"))

    if quality_ok and worth_it:
        v, why = "switch", "passes the quality gate and is materially cheaper or faster"
    elif quality_ok and ((savings or 0) > 0 or (speedup or 0) > 0):
        v, why = "wait", "passes the quality gate but the savings do not justify a change yet"
    elif quality_ok:
        v, why = "stay", "passes the quality gate but is neither cheaper nor faster"
    elif critical_ok and gap_pp <= policy["wait_gap_pp"]:
        v, why = "wait", f"within {policy['wait_gap_pp']:g} pp of baseline but fails: " + \
                 ", ".join(r["rule"] for r in rules if not r["ok"])
    else:
        v, why = "stay", "fails: " + ", ".join(r["rule"] for r in rules if not r["ok"])
    return {"verdict": v, "reason": why, "pass_rate": cs["pass_rate"], "baseline_pass_rate": bs["pass_rate"],
            "gap_pp": gap_pp, "savings_pct": savings, "speedup_pct": speedup, "rules": rules, "notes": notes}
