"""Targets: how a case gets an agent output.

- ReplayTarget scores outputs already recorded in traces (nightly checks on production traffic,
  or scoring the production baseline itself).
- CommandTarget runs the team's own agent as a subprocess: one JSON object on stdin
  ({"case_id", "input"}), one JSON object on stdout ({"output", "tool_calls", optional
  "latency_ms", "cost_usd", "model"}). Language-agnostic, and it exercises the real agent code.
- Model adapters for the switch comparison arrive in week 3 behind the same interface.
"""

from __future__ import annotations

import json
import os
import shlex
import subprocess
import time
from dataclasses import dataclass
from typing import Protocol

from .checks import Observation
from .schema import Case, Trace


@dataclass
class TargetResult:
    obs: Observation
    error: str | None = None


class Target(Protocol):
    name: str

    def __call__(self, case: Case) -> TargetResult: ...


def _obs_from(d: dict, fallback_latency_ms: float | None = None) -> Observation:
    if not isinstance(d.get("output"), str):
        raise ValueError("'output' must be a string")
    calls = d.get("tool_calls") or []
    if not isinstance(calls, list):
        raise ValueError("'tool_calls' must be a list")
    lat = d.get("latency_ms", fallback_latency_ms)
    return Observation(output=d["output"], tool_calls=calls, latency_ms=lat, cost_usd=d.get("cost_usd"))


class ReplayTarget:
    name = "replay"

    def __init__(self, traces: list[Trace]):
        self.by_id = {t.id: t for t in traces}
        self.by_input: dict[str, Trace] = {}
        for t in traces:
            self.by_input.setdefault(t.input.strip(), t)

    def __call__(self, case: Case) -> TargetResult:
        t = next((self.by_id[i] for i in case.source_trace_ids if i in self.by_id), None) or self.by_input.get(case.input.strip())
        if t is None:
            return TargetResult(Observation("", []), f"no recorded trace for case '{case.id}'")
        d = t.to_dict()
        return TargetResult(Observation(t.output, d["tool_calls"], t.latency_ms, t.cost_usd))


class CommandTarget:
    name = "command"

    def __init__(self, command: str, timeout_s: float = 60.0, env: dict[str, str] | None = None):
        self.argv = shlex.split(command)
        if not self.argv:
            raise ValueError("empty command")
        self.command = command
        self.timeout_s = timeout_s
        self.env = {**os.environ, **(env or {})}

    def __call__(self, case: Case) -> TargetResult:
        payload = json.dumps({"case_id": case.id, "input": case.input})
        start = time.perf_counter()
        try:
            p = subprocess.run(self.argv, input=payload, capture_output=True, text=True,
                               timeout=self.timeout_s, env=self.env)
        except subprocess.TimeoutExpired:
            return TargetResult(Observation("", []), f"timed out after {self.timeout_s:g}s")
        except OSError as e:
            return TargetResult(Observation("", []), f"could not start agent command: {e}")
        wall_ms = (time.perf_counter() - start) * 1000
        if p.returncode != 0:
            return TargetResult(Observation("", []), f"exit code {p.returncode}: {p.stderr.strip()[-300:]}")
        try:
            return TargetResult(_obs_from(json.loads(p.stdout), wall_ms))
        except (json.JSONDecodeError, ValueError, AttributeError) as e:
            return TargetResult(Observation("", []), f"agent printed invalid JSON: {e}")
