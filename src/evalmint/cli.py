"""`evalmint` command line.

    evalmint import traces.jsonl --out data/traces.jsonl [--redact]
    evalmint run --cases cases.jsonl --command "python my_agent.py" --out runs/pr
    evalmint run --cases cases.jsonl --traces data/traces.jsonl --out runs/prod
    evalmint gate --baseline runs/main --candidate runs/pr --config evalmint.toml

Exit codes: 0 ok or PASS, 1 BLOCKED (gate) or import failure, 2 usage or config error.
"""

from __future__ import annotations

import argparse
import json
import os
import sys
from pathlib import Path

from . import __version__
from .config import ConfigError, load_config
from .gate import evaluate, render
from .importers import get_importer, registry
from .redact import load_hook, redact_trace
from .run import git_sha, load_run, run_suite, write_run
from .schema import SchemaError, load_cases, load_traces, write_jsonl
from .targets import CommandTarget, ReplayTarget


def cmd_import(a) -> int:
    cfg = load_config(a.config) if a.config else {}
    res = get_importer(a.format).load(Path(a.path))
    rcfg = cfg.get("redact", {})
    if a.redact or rcfg.get("on_import"):
        redactor = load_hook(rcfg.get("hook"))
        res.traces = [redact_trace(t, redactor) for t in res.traces]
    for e in res.errors[:20]:
        print(f"  skipped: {e}", file=sys.stderr)
    if len(res.errors) > 20:
        print(f"  ... and {len(res.errors) - 20} more", file=sys.stderr)
    if a.strict and res.errors:
        print(f"error: {len(res.errors)} bad entries and --strict is set; nothing written", file=sys.stderr)
        return 1
    if not res.traces:
        print("error: no valid traces found", file=sys.stderr)
        return 1
    n = write_jsonl(a.out, res.traces)
    tools = sum(len(t.tool_calls) for t in res.traces)
    print(f"imported {n} traces ({tools} tool calls) from {a.path} -> {a.out}; {len(res.errors)} skipped"
          + ("; redacted" if a.redact or rcfg.get("on_import") else ""))
    return 0


def cmd_run(a) -> int:
    cfg = load_config(a.config) if a.config else {}
    rcfg = cfg.get("run", {})
    cases = load_cases(a.cases)
    if a.traces:
        target = ReplayTarget(load_traces(a.traces))
        target_desc = f"replay:{a.traces}"
    else:
        target = CommandTarget(a.command, timeout_s=a.timeout or rcfg.get("timeout_s", 60.0))
        target_desc = f"command:{a.command}"
    only_approved = a.only_approved or rcfg.get("only_approved", False)
    rubric_only = sum(1 for c in cases if c.rubric)
    records = run_suite(cases, target, grader=None, only_approved=only_approved)
    if not records:
        print("error: no cases selected (are any cases approved?)", file=sys.stderr)
        return 2
    meta = {"name": a.name or Path(a.out).name, "target": target_desc, "cases_file": str(a.cases),
            "git_sha": git_sha(), "regress_version": __version__}
    s = write_run(a.out, records, meta)
    print(f"{meta['name']}: {s['passed']}/{s['n']} passed ({s['pass_rate']:.0%})"
          + (f", {s['skipped']} skipped" if s["skipped"] else "")
          + f"; p95 {s['latency_ms']['p95']:.0f} ms -> {a.out}")
    for cat, c in s["categories"].items():
        print(f"  {cat:<20} {c['passed']}/{c['n']}")
    if rubric_only:
        print(f"note: {rubric_only} case(s) have a rubric; the LLM grader is not wired into the CLI yet, "
              "so only their deterministic checks ran.", file=sys.stderr)
    return 0


def cmd_gate(a) -> int:
    cfg = load_config(a.config)
    base, cand = load_run(a.baseline), load_run(a.candidate)
    calib = None
    if a.calibration:
        calib = json.loads(Path(a.calibration).read_text())
    rules, notes = evaluate(base, cand, cfg, calib)
    md = render(rules, notes, Path(a.baseline).name, Path(a.candidate).name, cand)
    (Path(a.candidate) / "gate.md").write_text(md)
    print(md)
    summary_file = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary_file:
        with open(summary_file, "a", encoding="utf-8") as f:
            f.write(md + "\n")
    return 1 if any(not r["ok"] for r in rules) else 0


def build_parser() -> argparse.ArgumentParser:
    ap = argparse.ArgumentParser(prog="evalmint", description="Regression tests for AI agents, built from production traces.")
    ap.add_argument("--version", action="version", version=f"evalmint {__version__}")
    sub = ap.add_subparsers(dest="command", required=True)

    p = sub.add_parser("import", help="normalize a trace export into traces.jsonl")
    p.add_argument("path")
    p.add_argument("--format", default="jsonl", choices=sorted(registry()))
    p.add_argument("--out", default="data/traces.jsonl")
    p.add_argument("--redact", action="store_true", help="redact PII in the stored traces")
    p.add_argument("--strict", action="store_true", help="fail on any bad entry")
    p.add_argument("--config")
    p.set_defaults(fn=cmd_import)

    p = sub.add_parser("run", help="run a case suite against an agent and score it")
    p.add_argument("--cases", required=True)
    tgt = p.add_mutually_exclusive_group(required=True)
    tgt.add_argument("--command", help="agent command: JSON case on stdin, JSON result on stdout")
    tgt.add_argument("--traces", help="score outputs already recorded in a traces.jsonl")
    p.add_argument("--out", required=True, help="run directory (records.jsonl, summary.json)")
    p.add_argument("--name")
    p.add_argument("--config")
    p.add_argument("--timeout", type=float)
    p.add_argument("--only-approved", action="store_true")
    p.set_defaults(fn=cmd_run)

    p = sub.add_parser("gate", help="compare a candidate run with a baseline; exit 1 if blocked")
    p.add_argument("--baseline", required=True)
    p.add_argument("--candidate", required=True)
    p.add_argument("--config", default="evalmint.toml")
    p.add_argument("--calibration", help="calibration.json; without it, grader-only failures are advisory")
    p.set_defaults(fn=cmd_gate)
    return ap


def main(argv: list[str] | None = None) -> int:
    a = build_parser().parse_args(argv)
    try:
        return a.fn(a)
    except (ConfigError, SchemaError, FileNotFoundError, ValueError) as e:
        print(f"error: {e}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    raise SystemExit(main())
