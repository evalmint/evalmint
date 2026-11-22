"""Run a case suite against a target, score it, and write records plus a summary.

Order per case: target -> deterministic checks -> grader (only if the case has a rubric,
a grader is configured and every deterministic check passed; the grader never rescues a
case that already failed, so judging it would waste money).
"""

from __future__ import annotations

import json
import subprocess
from collections import defaultdict
from pathlib import Path
from typing import Callable

from .checks import Observation, run_checks
from .schema import Case, RunRecord, write_jsonl
from .targets import Target

Grader = Callable[[Case, Observation], dict]  # returns {"verdict": "pass"|"fail"|"error", "reason", "cost_usd"}


def run_case(case: Case, target: Target, grader: Grader | None = None) -> RunRecord:
    res = target(case)
    rec = RunRecord(case_id=case.id, category=case.category, passed=False, output=res.obs.output,
                    tool_calls=res.obs.tool_calls, latency_ms=res.obs.latency_ms, cost_usd=res.obs.cost_usd,
                    tags=list(case.tags))
    if res.error:
        rec.error, rec.failed_by = res.error, "error"
        return rec
    results = run_checks(case.checks, res.obs)
    rec.checks = [r.to_dict() for r in results]
    if not all(r.passed for r in results):
        rec.failed_by = "checks"
        return rec
    if case.rubric:
        if grader is None:
            if not case.checks:
                rec.skipped = True
                return rec
        else:
            g = grader(case, res.obs)
            rec.grader = g
            if g.get("verdict") != "pass":
                rec.failed_by = "grader"
                return rec
    rec.passed = True
    return rec


def run_suite(cases: list[Case], target: Target, grader: Grader | None = None,
              only_approved: bool = False) -> list[RunRecord]:
    selected = [c for c in cases if c.status == "approved"] if only_approved else cases
    return [run_case(c, target, grader) for c in selected]


def pct(xs: list[float], q: float) -> float:
    if not xs:
        return 0.0
    s = sorted(xs)
    return s[max(0, min(len(s) - 1, int(round(q * (len(s) - 1)))))]


def summarize(records: list[RunRecord], meta: dict | None = None) -> dict:
    scored = [r for r in records if not r.skipped]
    cats: dict[str, dict] = defaultdict(lambda: {"n": 0, "passed": 0})
    for r in scored:
        cats[r.category]["n"] += 1
        cats[r.category]["passed"] += int(r.passed)
    n, passed = len(scored), sum(int(r.passed) for r in scored)
    lat = [r.latency_ms for r in scored if r.latency_ms is not None]
    costs = [r.cost_usd for r in scored if r.cost_usd is not None]
    failed_by: dict[str, int] = defaultdict(int)
    for r in scored:
        if r.failed_by:
            failed_by[r.failed_by] += 1
    return {
        **(meta or {}),
        "n": n,
        "passed": passed,
        "skipped": len(records) - n,
        "pass_rate": round(passed / n, 4) if n else 0.0,
        "categories": {k: {**v, "pass_rate": round(v["passed"] / v["n"], 4)} for k, v in sorted(cats.items())},
        "failed_by": dict(sorted(failed_by.items())),
        "latency_ms": {"p50": round(pct(lat, 0.5), 1), "p95": round(pct(lat, 0.95), 1), "reported": len(lat)},
        "cost_usd": {"total": round(sum(costs), 6), "mean_per_case": round(sum(costs) / len(costs), 6) if costs else 0.0,
                     "reported": len(costs)},
    }


def git_sha() -> str | None:
    try:
        p = subprocess.run(["git", "rev-parse", "--short", "HEAD"], capture_output=True, text=True, timeout=5)
        return p.stdout.strip() or None if p.returncode == 0 else None
    except (OSError, subprocess.TimeoutExpired):
        return None


def write_run(out_dir: str | Path, records: list[RunRecord], meta: dict) -> dict:
    out = Path(out_dir)
    out.mkdir(parents=True, exist_ok=True)
    write_jsonl(out / "records.jsonl", records)
    summary = summarize(records, meta)
    (out / "summary.json").write_text(json.dumps(summary, indent=2, ensure_ascii=False) + "\n")
    return summary


def load_run(run_dir: str | Path) -> list[RunRecord]:
    p = Path(run_dir) / "records.jsonl"
    if not p.exists():
        raise FileNotFoundError(f"{p} not found; run `evalmint run --out {run_dir}` first")
    return [RunRecord.from_dict(json.loads(line)) for line in p.read_text(encoding="utf-8").splitlines() if line.strip()]
