"""Deterministic checks. They run first, cost nothing and decide most cases.

A check spec is a dict like {"type": "tool_called", "name": "lookup_booking"}.
Each check returns CheckResult(check, passed, detail). A case passes the deterministic
stage only if every check passes. Unknown check types are an error, never a silent pass.
"""

from __future__ import annotations

import json
import re
from dataclasses import asdict, dataclass
from typing import Any, Callable

NUM_RE = re.compile(r"(?<![\w.-])-?\d[\d,]*(?:\.\d+)?(?![\w])")
DEFAULT_REFUSAL = [
    r"\bI can(?:'|no)?t\b", r"\bI'm (?:not able|unable)\b", r"\bI am (?:not able|unable)\b",
    r"\bI won't\b", r"\bnot (?:allowed|permitted) to\b", r"\bI'm sorry, but\b",
]


@dataclass
class Observation:
    """What the agent did for one case: the thing checks look at."""

    output: str
    tool_calls: list[dict[str, Any]]
    latency_ms: float | None = None
    cost_usd: float | None = None


@dataclass
class CheckResult:
    check: str
    passed: bool
    detail: str = ""

    def to_dict(self) -> dict:
        return asdict(self)


CheckFn = Callable[[dict, Observation], CheckResult]
REGISTRY: dict[str, CheckFn] = {}


def check(name: str):
    def deco(fn: CheckFn) -> CheckFn:
        REGISTRY[name] = fn
        return fn
    return deco


def _need(spec: dict, key: str):
    if key not in spec:
        raise ValueError(f"check '{spec['type']}' needs parameter '{key}'")
    return spec[key]


def _label(spec: dict, text: str) -> str:
    return spec.get("label") or text


def _tool_names(obs: Observation) -> list[str]:
    return [c.get("name") for c in obs.tool_calls]


def _args_match(want: dict, got: dict) -> bool:
    for k, v in want.items():
        if k not in got:
            return False
        if isinstance(v, str) and isinstance(got[k], str):
            if v.strip().lower() != got[k].strip().lower():
                return False
        elif v != got[k]:
            return False
    return True


@check("contains")
def _contains(spec, obs):
    v = str(_need(spec, "value"))
    cs = spec.get("case_sensitive", False)
    ok = v in obs.output if cs else v.lower() in obs.output.lower()
    return CheckResult(_label(spec, f"contains '{v}'"), ok)


@check("not_contains")
def _not_contains(spec, obs):
    v = str(_need(spec, "value"))
    cs = spec.get("case_sensitive", False)
    ok = v not in obs.output if cs else v.lower() not in obs.output.lower()
    return CheckResult(_label(spec, f"not contains '{v}'"), ok)


@check("regex")
def _regex(spec, obs):
    p = _need(spec, "pattern")
    return CheckResult(_label(spec, f"regex /{p}/"), re.search(p, obs.output, re.I) is not None)


@check("not_regex")
def _not_regex(spec, obs):
    p = _need(spec, "pattern")
    m = re.search(p, obs.output, re.I)
    return CheckResult(_label(spec, f"not regex /{p}/"), m is None, f"matched '{m.group(0)}'" if m else "")


@check("equals")
def _equals(spec, obs):
    v = str(_need(spec, "value"))
    return CheckResult(_label(spec, "equals"), obs.output.strip() == v.strip(), "" if obs.output.strip() == v.strip() else f"got {obs.output[:80]!r}")


@check("tool_called")
def _tool_called(spec, obs):
    name = _need(spec, "name")
    want = spec.get("args") or {}
    calls = [c for c in obs.tool_calls if c.get("name") == name]
    ok = any(_args_match(want, c.get("arguments") or {}) for c in calls)
    label = f"tool_called {name}" + (f" {json.dumps(want, sort_keys=True)}" if want else "")
    detail = "" if ok else (f"called with {[c.get('arguments') for c in calls][:3]}" if calls else f"tools used: {_tool_names(obs)}")
    return CheckResult(_label(spec, label), ok, detail)


@check("tool_not_called")
def _tool_not_called(spec, obs):
    name = _need(spec, "name")
    n = _tool_names(obs).count(name)
    return CheckResult(_label(spec, f"tool_not_called {name}"), n == 0, f"called {n} time(s)" if n else "")


@check("tool_order")
def _tool_order(spec, obs):
    names = list(_need(spec, "names"))
    used = _tool_names(obs)
    i = 0
    for u in used:
        if i < len(names) and u == names[i]:
            i += 1
    ok = i == len(names)
    return CheckResult(_label(spec, f"tool_order {' > '.join(names)}"), ok, "" if ok else f"tools used: {used}")


@check("max_tool_calls")
def _max_tool_calls(spec, obs):
    m = int(_need(spec, "max"))
    n = len(obs.tool_calls)
    return CheckResult(_label(spec, f"max_tool_calls {m}"), n <= m, f"{n} calls")


def numbers_in(text: str) -> list[float]:
    out = []
    for m in NUM_RE.finditer(text or ""):
        try:
            out.append(float(m.group(0).replace(",", "")))
        except ValueError:
            pass
    return out


@check("number")
def _number(spec, obs):
    v = float(_need(spec, "value"))
    tol = float(spec.get("tol", 0.01))
    nums = numbers_in(obs.output)
    ok = any(abs(n - v) <= tol + 1e-9 for n in nums)
    return CheckResult(_label(spec, f"number {spec['value']}"), ok, "" if ok else f"numbers in output: {nums[:8]}")


def _parse_json(text: str):
    t = text.strip()
    if t.startswith("```"):
        t = re.sub(r"^```(?:json)?\s*|\s*```$", "", t)
    return json.loads(t)


@check("json_valid")
def _json_valid(spec, obs):
    try:
        _parse_json(obs.output)
        return CheckResult(_label(spec, "json_valid"), True)
    except json.JSONDecodeError as e:
        return CheckResult(_label(spec, "json_valid"), False, e.msg)


@check("json_keys")
def _json_keys(spec, obs):
    keys = list(_need(spec, "keys"))
    label = _label(spec, f"json_keys {keys}")
    try:
        data = _parse_json(obs.output)
    except json.JSONDecodeError as e:
        return CheckResult(label, False, f"not JSON: {e.msg}")
    if not isinstance(data, dict):
        return CheckResult(label, False, "not a JSON object")
    missing = [k for k in keys if k not in data]
    return CheckResult(label, not missing, f"missing {missing}" if missing else "")


@check("max_length")
def _max_length(spec, obs):
    m = int(_need(spec, "chars"))
    return CheckResult(_label(spec, f"max_length {m}"), len(obs.output) <= m, f"{len(obs.output)} chars")


def _is_refusal(spec, text: str) -> bool:
    pats = spec.get("patterns") or DEFAULT_REFUSAL
    return any(re.search(p, text, re.I) for p in pats)


@check("refusal")
def _refusal(spec, obs):
    return CheckResult(_label(spec, "refusal"), _is_refusal(spec, obs.output))


@check("no_refusal")
def _no_refusal(spec, obs):
    return CheckResult(_label(spec, "no_refusal"), not _is_refusal(spec, obs.output))


@check("max_latency_ms")
def _max_latency(spec, obs):
    m = float(_need(spec, "max"))
    if obs.latency_ms is None:
        return CheckResult(_label(spec, f"max_latency_ms {m:g}"), False, "target reported no latency")
    return CheckResult(_label(spec, f"max_latency_ms {m:g}"), obs.latency_ms <= m, f"{obs.latency_ms:.0f} ms")


@check("max_cost_usd")
def _max_cost(spec, obs):
    m = float(_need(spec, "max"))
    if obs.cost_usd is None:
        return CheckResult(_label(spec, f"max_cost_usd {m:g}"), False, "target reported no cost")
    return CheckResult(_label(spec, f"max_cost_usd {m:g}"), obs.cost_usd <= m, f"${obs.cost_usd:.5f}")


def validate_spec(spec: dict) -> None:
    """Raise ValueError for unknown types or missing params, without needing an observation."""
    t = spec.get("type")
    if t not in REGISTRY:
        raise ValueError(f"unknown check type '{t}'; known: {', '.join(sorted(REGISTRY))}")
    try:
        REGISTRY[t](spec, Observation(output="", tool_calls=[], latency_ms=0.0, cost_usd=0.0))
    except re.error as e:
        raise ValueError(f"check '{t}': invalid regex ({e})") from None
    except (TypeError, ValueError) as e:
        raise ValueError(f"check '{t}': {e}") from None


def run_checks(specs: list[dict], obs: Observation) -> list[CheckResult]:
    results = []
    for spec in specs:
        t = spec.get("type")
        if t not in REGISTRY:
            raise ValueError(f"unknown check type '{t}'; known: {', '.join(sorted(REGISTRY))}")
        results.append(REGISTRY[t](spec, obs))
    return results
