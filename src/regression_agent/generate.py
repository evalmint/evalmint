"""Case generation: an LLM proposes cases from traces; deterministic code validates,
deduplicates and clusters them; a human approves and labels.

Week 1 scope: the full pipeline runs against any LLMClient (tested with FakeLLM). The prompt
wording and sampling strategy get tuned in week 2 against a real model.
"""

from __future__ import annotations

import json
import re
from collections import defaultdict

from .checks import Observation, run_checks, validate_spec
from .llm import LLMClient
from .schema import Case, SchemaError, Trace

SYSTEM = """You write regression test cases for an AI agent from its production traces.
Each case replays one user request. Prefer deterministic checks (tool_called, tool_not_called,
tool_order, contains, not_contains, regex, number, json_keys, refusal, no_refusal, max_tool_calls).
Add a one-criterion rubric only when no deterministic check can capture the behaviour.
Only write checks that the shown trace output satisfies, unless the trace is marked as a failure.
Return JSON: {"cases": [{"input", "category", "checks", "rubric", "source_trace_ids"}]}."""

CASES_SCHEMA = {
    "type": "object",
    "properties": {"cases": {"type": "array", "items": {"type": "object"}}},
    "required": ["cases"],
}


def signature(t: Trace) -> str:
    """Tool-call signature used to stratify sampling: the ordered tool names plus an error flag."""
    names = ">".join(c.name for c in t.tool_calls) or "no_tools"
    return names + ("!err" if any(c.error for c in t.tool_calls) else "")


def stratified_sample(traces: list[Trace], limit: int) -> list[Trace]:
    """Round-robin across signatures, so rare paths are not drowned by the common one."""
    groups: dict[str, list[Trace]] = defaultdict(list)
    for t in traces:
        groups[signature(t)].append(t)
    out: list[Trace] = []
    queues = [list(v) for _, v in sorted(groups.items())]
    while len(out) < limit and any(queues):
        for q in queues:
            if q and len(out) < limit:
                out.append(q.pop(0))
    return out


def format_traces(traces: list[Trace]) -> str:
    rows = []
    for t in traces:
        rows.append(json.dumps({"id": t.id, "input": t.input, "output": t.output,
                                "tool_calls": [{"name": c.name, "arguments": c.arguments, "error": c.error}
                                               for c in t.tool_calls]}, ensure_ascii=False))
    return "\n".join(rows)


def propose(traces: list[Trace], client: LLMClient, batch_size: int = 25) -> tuple[list[dict], list[str]]:
    """Ask the model for raw case proposals, one call per batch. Returns (proposals, errors)."""
    proposals, errors = [], []
    for i in range(0, len(traces), batch_size):
        batch = traces[i:i + batch_size]
        r = client.complete(SYSTEM, "Traces, one JSON object per line:\n" + format_traces(batch), CASES_SCHEMA)
        try:
            data = r.json()
            items = data["cases"] if isinstance(data, dict) else None
            if not isinstance(items, list):
                raise ValueError("missing 'cases' list")
        except (json.JSONDecodeError, ValueError, KeyError) as e:
            errors.append(f"batch {i // batch_size}: unusable model output ({e})")
            continue
        proposals.extend(p for p in items if isinstance(p, dict))
    return proposals, errors


def validate_proposals(proposals: list[dict], traces: list[Trace]) -> tuple[list[Case], list[str]]:
    """Schema-check each proposal, reject unknown checks, and drop cases whose checks fail
    against their own source trace when that trace is not flagged as a failure."""
    by_id = {t.id: t for t in traces}
    cases, rejected = [], []
    for n, p in enumerate(proposals):
        p = {**p, "id": p.get("id") or f"gen-{n:03d}", "status": "draft", "label": None}
        try:
            c = Case.from_dict(p, f"proposal {n}")
            for spec in c.checks:
                validate_spec(spec)
        except (SchemaError, ValueError) as e:
            rejected.append(str(e))
            continue
        src = next((by_id[i] for i in c.source_trace_ids if i in by_id), None)
        if src is not None and not src.metadata.get("failure"):
            obs = Observation(src.output, [tc.__dict__ for tc in src.tool_calls], src.latency_ms, src.cost_usd)
            bad = [r.check for r in run_checks(c.checks, obs) if not r.passed]
            if bad:
                rejected.append(f"proposal {n}: fails its own source trace {src.id} on {bad}")
                continue
        cases.append(c)
    return cases, rejected


_ID_RE = re.compile(r"\b[a-z]*[-_]?\d[\w-]*\b")
_WORD_RE = re.compile(r"[a-z0-9<>]+")


def normalize_input(text: str) -> str:
    t = text.lower()
    t = _ID_RE.sub("<id>", t)
    return " ".join(_WORD_RE.findall(t))


def jaccard(a: set[str], b: set[str]) -> float:
    if not a and not b:
        return 1.0
    return len(a & b) / len(a | b)


def cluster(cases: list[Case], threshold: float = 0.8) -> list[list[Case]]:
    """Greedy lexical clustering on normalized token sets. Deterministic, no embeddings."""
    clusters: list[tuple[set[str], list[Case]]] = []
    for c in cases:
        toks = set(normalize_input(c.input).split())
        for rep, members in clusters:
            if jaccard(toks, rep) >= threshold:
                members.append(c)
                break
        else:
            clusters.append((toks, [c]))
    return [m for _, m in clusters]


def dedup_and_trim(cases: list[Case], threshold: float = 0.8, per_cluster: int = 2,
                   target: int = 100) -> list[Case]:
    """Drop exact duplicates, keep at most `per_cluster` cases per cluster (most checks first),
    then cap at `target`, taking one case from each cluster before taking seconds."""
    seen, unique = set(), []
    for c in cases:
        key = normalize_input(c.input)
        if key not in seen:
            seen.add(key)
            unique.append(c)
    picked = [sorted(m, key=lambda c: -len(c.checks))[:per_cluster] for m in cluster(unique, threshold)]
    out: list[Case] = []
    rank = 0
    while len(out) < target and any(rank < len(p) for p in picked):
        out.extend(p[rank] for p in picked if rank < len(p) and len(out) < target)
        rank += 1
    for i, c in enumerate(out):
        c.id = f"{re.sub(r'[^a-z0-9]+', '-', c.category.lower()).strip('-') or 'case'}-{i + 1:03d}"
    return out


def generate_cases(traces: list[Trace], client: LLMClient, sample: int = 300, batch_size: int = 25,
                   target: int = 100) -> tuple[list[Case], list[str]]:
    proposals, errors = propose(stratified_sample(traces, sample), client, batch_size)
    cases, rejected = validate_proposals(proposals, traces)
    return dedup_and_trim(cases, target=target), errors + rejected
