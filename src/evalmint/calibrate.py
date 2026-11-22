"""Grader calibration: run the grader on human-labelled cases and measure agreement.

The gate trusts grader verdicts only when agreement and Cohen's kappa clear the thresholds
in [gate.grader]. Errors from the grader count as disagreement.
"""

from __future__ import annotations

from .checks import Observation
from .run import Grader
from .schema import Case


def cohen_kappa(pairs: list[tuple[str, str]]) -> float:
    n = len(pairs)
    if not n:
        return 0.0
    po = sum(a == b for a, b in pairs) / n
    labels = {a for a, _ in pairs} | {b for _, b in pairs}
    pe = sum((sum(a == lab for a, _ in pairs) / n) * (sum(b == lab for _, b in pairs) / n) for lab in labels)
    return 1.0 if pe == 1 else (po - pe) / (1 - pe)


def score(human: list[str], grader: list[str]) -> dict:
    if len(human) != len(grader):
        raise ValueError("human and grader label lists differ in length")
    pairs = list(zip(human, grader))
    n = len(pairs)
    confusion = {f"human_{h}_grader_{g}": sum(1 for a, b in pairs if a == h and b == g)
                 for h in ("pass", "fail") for g in ("pass", "fail", "error")}
    return {"n": n, "agreement": round(sum(a == b for a, b in pairs) / n, 4) if n else 0.0,
            "kappa": round(cohen_kappa(pairs), 4), "confusion": confusion,
            "label_balance": {"pass": human.count("pass"), "fail": human.count("fail")}}


def calibrate(items: list[tuple[Case, Observation]], grader: Grader) -> dict:
    """items: labelled cases with the output the human labelled. Returns score plus per-item rows."""
    labelled = [(c, o) for c, o in items if c.label in ("pass", "fail") and c.rubric]
    rows, human, verdicts = [], [], []
    for c, o in labelled:
        g = grader(c, o)
        human.append(c.label)
        verdicts.append(g.get("verdict", "error"))
        rows.append({"case_id": c.id, "human": c.label, "grader": verdicts[-1], "reason": g.get("reason", "")})
    result = score(human, verdicts)
    warn = []
    if result["n"] < 15:
        warn.append(f"only {result['n']} labelled rubric cases; aim for about 20")
    if min(result["label_balance"].values(), default=0) < 5:
        warn.append("fewer than 5 cases of one label; kappa is unstable")
    return {**result, "warnings": warn, "items": rows}
