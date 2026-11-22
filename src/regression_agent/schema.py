"""Normalized records: Trace (a production agent run), Case (a test), RunRecord (a scored result).

Plain dataclasses with explicit validation, so the CLI has no runtime dependencies.
Every `from_dict` raises SchemaError with a readable message on bad input.
"""

from __future__ import annotations

import json
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Any, Iterable, Iterator


class SchemaError(ValueError):
    pass


def _req_str(d: dict, key: str, where: str) -> str:
    v = d.get(key)
    if not isinstance(v, str) or not v.strip():
        raise SchemaError(f"{where}: '{key}' must be a non-empty string")
    return v


def _opt_num(d: dict, key: str, where: str) -> float | None:
    v = d.get(key)
    if v is None:
        return None
    if isinstance(v, bool) or not isinstance(v, (int, float)):
        raise SchemaError(f"{where}: '{key}' must be a number")
    return float(v)


@dataclass
class ToolCall:
    name: str
    arguments: dict[str, Any] = field(default_factory=dict)
    result: str | None = None
    error: bool = False

    @classmethod
    def from_dict(cls, d: dict, where: str = "tool_call") -> "ToolCall":
        if not isinstance(d, dict):
            raise SchemaError(f"{where}: must be an object")
        args = d.get("arguments") or {}
        if not isinstance(args, dict):
            raise SchemaError(f"{where}: 'arguments' must be an object")
        result = d.get("result")
        if result is not None and not isinstance(result, str):
            result = json.dumps(result, ensure_ascii=False)
        return cls(_req_str(d, "name", where), args, result, bool(d.get("error", False)))


@dataclass
class Trace:
    id: str
    input: str
    output: str
    tool_calls: list[ToolCall] = field(default_factory=list)
    messages: list[dict[str, Any]] = field(default_factory=list)
    model: str | None = None
    timestamp: str | None = None
    latency_ms: float | None = None
    cost_usd: float | None = None
    input_tokens: float | None = None
    output_tokens: float | None = None
    metadata: dict[str, Any] = field(default_factory=dict)
    source: str = "unknown"

    @classmethod
    def from_dict(cls, d: dict, where: str = "trace") -> "Trace":
        if not isinstance(d, dict):
            raise SchemaError(f"{where}: must be an object")
        tid = d.get("id")
        if isinstance(tid, int) and not isinstance(tid, bool):
            tid = str(tid)
        if not isinstance(tid, str) or not tid.strip():
            raise SchemaError(f"{where}: 'id' must be a non-empty string")
        output = d.get("output")
        if not isinstance(output, str):
            raise SchemaError(f"{where}: 'output' must be a string")
        calls = d.get("tool_calls") or []
        if not isinstance(calls, list):
            raise SchemaError(f"{where}: 'tool_calls' must be a list")
        meta = d.get("metadata") or {}
        if not isinstance(meta, dict):
            raise SchemaError(f"{where}: 'metadata' must be an object")
        return cls(
            id=tid,
            input=_req_str(d, "input", where),
            output=output,
            tool_calls=[ToolCall.from_dict(c, f"{where}.tool_calls[{i}]") for i, c in enumerate(calls)],
            messages=list(d.get("messages") or []),
            model=d.get("model"),
            timestamp=d.get("timestamp"),
            latency_ms=_opt_num(d, "latency_ms", where),
            cost_usd=_opt_num(d, "cost_usd", where),
            input_tokens=_opt_num(d, "input_tokens", where),
            output_tokens=_opt_num(d, "output_tokens", where),
            metadata=meta,
            source=d.get("source") or "unknown",
        )

    def to_dict(self) -> dict:
        return asdict(self)


CASE_STATUSES = ("draft", "approved")
LABELS = ("pass", "fail")


@dataclass
class Case:
    id: str
    input: str
    category: str = "general"
    checks: list[dict[str, Any]] = field(default_factory=list)
    rubric: str | None = None
    reference_output: str | None = None
    source_trace_ids: list[str] = field(default_factory=list)
    tags: list[str] = field(default_factory=list)
    status: str = "draft"
    label: str | None = None

    @classmethod
    def from_dict(cls, d: dict, where: str = "case") -> "Case":
        if not isinstance(d, dict):
            raise SchemaError(f"{where}: must be an object")
        checks = d.get("checks") or []
        if not isinstance(checks, list) or not all(isinstance(c, dict) and isinstance(c.get("type"), str) for c in checks):
            raise SchemaError(f"{where}: 'checks' must be a list of objects with a string 'type'")
        status = d.get("status", "draft")
        if status not in CASE_STATUSES:
            raise SchemaError(f"{where}: 'status' must be one of {CASE_STATUSES}")
        label = d.get("label")
        if label is not None and label not in LABELS:
            raise SchemaError(f"{where}: 'label' must be one of {LABELS} or null")
        if not checks and not d.get("rubric"):
            raise SchemaError(f"{where}: a case needs at least one check or a rubric")
        return cls(
            id=_req_str(d, "id", where),
            input=_req_str(d, "input", where),
            category=d.get("category") or "general",
            checks=checks,
            rubric=d.get("rubric"),
            reference_output=d.get("reference_output"),
            source_trace_ids=list(d.get("source_trace_ids") or []),
            tags=list(d.get("tags") or []),
            status=status,
            label=label,
        )

    def to_dict(self) -> dict:
        return asdict(self)


@dataclass
class RunRecord:
    case_id: str
    category: str
    passed: bool
    output: str = ""
    tool_calls: list[dict[str, Any]] = field(default_factory=list)
    checks: list[dict[str, Any]] = field(default_factory=list)
    grader: dict[str, Any] | None = None
    latency_ms: float | None = None
    cost_usd: float | None = None
    error: str | None = None
    tags: list[str] = field(default_factory=list)
    failed_by: str | None = None  # "error", "checks" or "grader"; None when passed or skipped
    skipped: bool = False  # rubric-only case run without a grader

    def to_dict(self) -> dict:
        return asdict(self)

    @classmethod
    def from_dict(cls, d: dict) -> "RunRecord":
        return cls(**{k: d[k] for k in cls.__dataclass_fields__ if k in d})


def read_jsonl(path: str | Path) -> Iterator[tuple[int, Any]]:
    """Yield (line_number, parsed_object). Blank lines are skipped. Raises SchemaError on bad JSON."""
    with open(path, encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            if not line.strip():
                continue
            try:
                yield n, json.loads(line)
            except json.JSONDecodeError as e:
                raise SchemaError(f"{path}:{n}: invalid JSON ({e.msg})") from None


def write_jsonl(path: str | Path, rows: Iterable[Any]) -> int:
    p = Path(path)
    p.parent.mkdir(parents=True, exist_ok=True)
    n = 0
    with open(p, "w", encoding="utf-8") as f:
        for r in rows:
            f.write(json.dumps(r.to_dict() if hasattr(r, "to_dict") else r, ensure_ascii=False) + "\n")
            n += 1
    return n


def load_traces(path: str | Path) -> list[Trace]:
    return [Trace.from_dict(o, f"{path}:{n}") for n, o in read_jsonl(path)]


def load_cases(path: str | Path) -> list[Case]:
    cases = [Case.from_dict(o, f"{path}:{n}") for n, o in read_jsonl(path)]
    seen: set[str] = set()
    for c in cases:
        if c.id in seen:
            raise SchemaError(f"{path}: duplicate case id '{c.id}'")
        seen.add(c.id)
    return cases
