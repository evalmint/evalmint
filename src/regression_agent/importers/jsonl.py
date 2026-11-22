"""JSONL importer: one agent run per line.

Accepts the canonical Trace fields plus common aliases, so most homegrown logging
formats import without a conversion script.
"""

from __future__ import annotations

import json
from pathlib import Path

from ..schema import SchemaError, Trace
from . import ImportResult

ALIASES = {
    "input": ("input", "prompt", "question", "user_input", "query"),
    "output": ("output", "response", "answer", "completion", "final_output"),
    "tool_calls": ("tool_calls", "tools", "tool_use", "steps"),
    "id": ("id", "trace_id", "run_id"),
    "latency_ms": ("latency_ms", "duration_ms"),
    "timestamp": ("timestamp", "ts", "created_at", "start_time"),
}
TOOL_ALIASES = {
    "name": ("name", "tool", "tool_name"),
    "arguments": ("arguments", "args", "input", "parameters"),
    "result": ("result", "output", "observation", "content"),
}


def _pick(d: dict, keys: tuple[str, ...]):
    for k in keys:
        if k in d and d[k] is not None:
            return d[k]
    return None


def _last_user(messages: list) -> str | None:
    for m in reversed(messages):
        if isinstance(m, dict) and m.get("role") == "user" and isinstance(m.get("content"), str):
            return m["content"]
    return None


def normalize(raw: dict) -> dict:
    out = {k: v for k, v in raw.items() if k not in {a for al in ALIASES.values() for a in al}}
    for canon, keys in ALIASES.items():
        v = _pick(raw, keys)
        if v is not None:
            out[canon] = v
    if "input" not in out and isinstance(raw.get("messages"), list):
        u = _last_user(raw["messages"])
        if u is not None:
            out["input"] = u
    if "latency_ms" not in out and isinstance(raw.get("latency_s"), (int, float)):
        out["latency_ms"] = raw["latency_s"] * 1000
    calls = []
    for c in out.get("tool_calls") or []:
        if not isinstance(c, dict):
            calls.append(c)
            continue
        nc = {k: _pick(c, keys) for k, keys in TOOL_ALIASES.items()}
        if isinstance(nc["arguments"], str):
            try:
                nc["arguments"] = json.loads(nc["arguments"])
            except json.JSONDecodeError:
                nc["arguments"] = {"_raw": nc["arguments"]}
        nc["error"] = bool(c.get("error") or c.get("is_error"))
        calls.append(nc)
    if calls:
        out["tool_calls"] = calls
    return out


class JsonlImporter:
    name = "jsonl"

    def load(self, path: Path) -> ImportResult:
        res = ImportResult()
        seen: set[str] = set()
        with open(path, encoding="utf-8") as f:
            for n, line in enumerate(f, 1):
                if not line.strip():
                    continue
                where = f"{path}:{n}"
                try:
                    raw = json.loads(line)
                    if not isinstance(raw, dict):
                        raise SchemaError(f"{where}: each line must be a JSON object")
                    t = Trace.from_dict(normalize(raw), where)
                except json.JSONDecodeError as e:
                    res.errors.append(f"{where}: invalid JSON ({e.msg})")
                    continue
                except SchemaError as e:
                    res.errors.append(str(e))
                    continue
                if t.id in seen:
                    res.errors.append(f"{where}: duplicate trace id '{t.id}'")
                    continue
                seen.add(t.id)
                t.source = self.name
                res.traces.append(t)
        return res
