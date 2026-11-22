"""Regression gate: compare a candidate run with a baseline run under the [gate] rules.

Works from records, not only summaries, so it can name the exact cases that went from
pass to fail. When the grader is not calibrated (no calibration file, or agreement or
kappa below the thresholds), failures that only the grader found are advisory: they are
counted as passes for gating and reported separately.
"""

from __future__ import annotations

from dataclasses import replace

from .run import summarize
from .schema import RunRecord


def grader_trusted(calibration: dict | None, gcfg: dict) -> bool:
    if calibration is None:
        return False
    return (calibration.get("agreement", 0) >= gcfg.get("min_agreement", 0.85)
            and calibration.get("kappa", 0) >= gcfg.get("min_kappa", 0.6))


def effective(records: list[RunRecord], trust_grader: bool) -> list[RunRecord]:
    if trust_grader:
        return records
    return [replace(r, passed=True, failed_by=None) if r.failed_by == "grader" else r for r in records]


def evaluate(base: list[RunRecord], cand: list[RunRecord], cfg: dict, calibration: dict | None = None,
             skip: set[str] = frozenset()) -> tuple[list[dict], list[str]]:
    """Return (rules, notes). Each rule: {rule, ok, detail}. `skip` drops rule groups by name."""
    g = cfg.get("gate", {})
    trust = grader_trusted(calibration, g.get("grader", {}))
    notes: list[str] = []
    grader_only = [r.case_id for r in cand if r.failed_by == "grader"]
    if grader_only and not trust:
        why = "no calibration file" if calibration is None else (
            f"agreement {calibration.get('agreement', 0):.0%}, kappa {calibration.get('kappa', 0):.2f} below thresholds")
        notes.append(f"Grader not trusted ({why}); {len(grader_only)} grader-only failure(s) are advisory: "
                     + ", ".join(grader_only[:10]))
    base_e, cand_e = effective(base, trust), effective(cand, trust)
    bs, cs = summarize(base_e), summarize(cand_e)
    rules: list[dict] = []

    def rule(group, name, ok, detail):
        if group not in skip:
            rules.append({"rule": name, "ok": bool(ok), "detail": detail})

    cand_ids = {r.case_id for r in cand}
    missing = [r.case_id for r in base if r.case_id not in cand_ids]
    rule("coverage", "all baseline cases ran", not missing,
         f"missing: {', '.join(missing[:10])}" if missing else f"{len(cand_ids)} cases")

    ab = g.get("absolute", {})
    if "min_pass_rate" in ab:
        rule("absolute", "pass rate", cs["pass_rate"] >= ab["min_pass_rate"],
             f"{cs['pass_rate']:.0%} (min {ab['min_pass_rate']:.0%})")
    if "max_p95_latency_ms" in ab and cs["latency_ms"]["reported"]:
        rule("absolute", "p95 latency", cs["latency_ms"]["p95"] <= ab["max_p95_latency_ms"],
             f"{cs['latency_ms']['p95']:.0f} ms (max {ab['max_p95_latency_ms']:.0f} ms)")
    if "max_mean_cost_usd" in ab and cs["cost_usd"]["reported"]:
        rule("cost", "mean cost per case", cs["cost_usd"]["mean_per_case"] <= ab["max_mean_cost_usd"],
             f"${cs['cost_usd']['mean_per_case']:.5f} (max ${ab['max_mean_cost_usd']})")

    rel = g.get("relative", {})
    if "max_pass_rate_drop_pp" in rel:
        drop = (bs["pass_rate"] - cs["pass_rate"]) * 100
        rule("relative", "pass rate vs baseline", drop <= rel["max_pass_rate_drop_pp"] + 1e-9,
             f"{bs['pass_rate']:.0%} -> {cs['pass_rate']:.0%} ({-drop:+.1f} pp, max drop {rel['max_pass_rate_drop_pp']} pp)")
    if "max_category_cases_lost" in rel:
        for cat, b in bs["categories"].items():
            c = cs["categories"].get(cat, {"passed": 0, "n": 0})
            lost = b["passed"] - c["passed"]
            rule("relative", f"category {cat}", lost <= rel["max_category_cases_lost"],
                 f"{b['passed']}/{b['n']} -> {c['passed']}/{c['n']} ({-lost:+d} cases)")
    if "max_newly_failing" in rel:
        base_pass = {r.case_id for r in base_e if r.passed}
        newly = [r.case_id for r in cand_e if not r.passed and not r.skipped and r.case_id in base_pass]
        rule("relative", "newly failing cases", len(newly) <= rel["max_newly_failing"],
             f"{len(newly)} (max {rel['max_newly_failing']})" + (f": {', '.join(newly[:10])}" if newly else ""))
    if "max_cost_increase_pct" in rel and bs["cost_usd"]["mean_per_case"] > 0 and cs["cost_usd"]["reported"]:
        inc = (cs["cost_usd"]["mean_per_case"] / bs["cost_usd"]["mean_per_case"] - 1) * 100
        rule("cost", "cost vs baseline", inc <= rel["max_cost_increase_pct"], f"{inc:+.0f}% (max +{rel['max_cost_increase_pct']:g}%)")
    if "max_p95_latency_increase_pct" in rel and bs["latency_ms"]["p95"] > 0 and cs["latency_ms"]["reported"]:
        inc = (cs["latency_ms"]["p95"] / bs["latency_ms"]["p95"] - 1) * 100
        rule("latency", "p95 latency vs baseline", inc <= rel["max_p95_latency_increase_pct"],
             f"{inc:+.0f}% (max +{rel['max_p95_latency_increase_pct']:g}%)")

    for cat, floor in g.get("floors", {}).items():
        if cat in cs["categories"]:
            pr = cs["categories"][cat]["pass_rate"]
            rule("floors", f"floor {cat}", pr >= floor, f"{pr:.0%} (floor {floor:.0%})")

    tag = g.get("critical", {}).get("tag")
    if tag:
        crit = [r for r in cand_e if tag in r.tags and not r.skipped]
        failing = [r.case_id for r in crit if not r.passed]
        rule("critical", f"'{tag}' cases all pass", not failing,
             f"failing: {', '.join(failing)}" if failing else f"{len(crit)} cases")
    return rules, notes


def render(rules: list[dict], notes: list[str], base_name: str, cand_name: str, records: list[RunRecord]) -> str:
    blocked = [r for r in rules if not r["ok"]]
    verdict = f"BLOCKED ({len(blocked)} rule(s) failed)" if blocked else "PASS"
    lines = [f"## Regression gate: {cand_name} vs {base_name}", "", f"**Verdict: {verdict}**", "",
             "| Rule | Result | Detail |", "|---|---|---|"]
    lines += [f"| {r['rule']} | {'ok' if r['ok'] else 'FAIL'} | {r['detail']} |" for r in rules]
    if notes:
        lines += [""] + [f"> {n}" for n in notes]
    failed = [r for r in records if not r.passed and not r.skipped]
    if failed:
        lines += ["", "### Failing cases", "", "| Case | Category | Failed by | Detail |", "|---|---|---|---|"]
        for r in failed[:30]:
            if r.failed_by == "error":
                detail = r.error or ""
            elif r.failed_by == "grader":
                detail = (r.grader or {}).get("reason", "")
            else:
                detail = "; ".join(f"{c['check']}" + (f" ({c['detail']})" if c.get("detail") else "")
                                   for c in r.checks if not c["passed"])
            lines.append(f"| {r.case_id} | {r.category} | {r.failed_by} | {detail.replace('|', '/')[:200]} |")
    return "\n".join(lines) + "\n"
