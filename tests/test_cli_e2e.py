"""End to end through the CLI on the synthetic examples: import, run v1 and v2, gate."""

import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

from regression_agent.cli import main

ROOT = Path(__file__).resolve().parent.parent
EX = ROOT / "examples"
AGENT = f"{sys.executable} {EX / 'toy_agent.py'}"
CFG = str(ROOT / "regress.toml")


@pytest.fixture(scope="module")
def runs(tmp_path_factory):
    d = tmp_path_factory.mktemp("demo")
    assert main(["import", str(EX / "traces.jsonl"), "--out", str(d / "traces.jsonl"), "--redact"]) == 0
    assert main(["run", "--cases", str(EX / "cases.jsonl"), "--command", AGENT, "--out", str(d / "main"), "--config", CFG]) == 0
    os.environ["AGENT_VERSION"] = "v2"
    try:
        assert main(["run", "--cases", str(EX / "cases.jsonl"), "--command", AGENT, "--out", str(d / "pr"), "--config", CFG]) == 0
    finally:
        del os.environ["AGENT_VERSION"]
    return d


def test_examples_are_reproducible(tmp_path):
    shutil.copytree(EX, tmp_path / "ex", ignore=shutil.ignore_patterns("__pycache__"))
    subprocess.run([sys.executable, str(tmp_path / "ex" / "make_examples.py")], check=True, capture_output=True)
    for f in ("traces.jsonl", "cases.jsonl"):
        assert (tmp_path / "ex" / f).read_text() == (EX / f).read_text(), f"{f} is stale; rerun make_examples.py"


def test_import_redacts_synthetic_pii(runs):
    text = (runs / "traces.jsonl").read_text()
    assert len(text.splitlines()) == 60
    assert "sam.rivera@example.com" not in text and "[EMAIL]" in text and "[PHONE]" in text


def test_v1_passes_everything(runs):
    s = json.loads((runs / "main" / "summary.json").read_text())
    assert s["pass_rate"] == 1.0 and s["n"] == 27 and s["target"].startswith("command:")


def test_replay_of_production_traces_passes(runs, tmp_path):
    assert main(["run", "--cases", str(EX / "cases.jsonl"), "--traces", str(runs / "traces.jsonl"),
                 "--out", str(tmp_path / "prod")]) == 0
    assert json.loads((tmp_path / "prod" / "summary.json").read_text())["pass_rate"] == 1.0


def test_gate_passes_v1_against_itself(runs, capsys):
    assert main(["gate", "--baseline", str(runs / "main"), "--candidate", str(runs / "main"), "--config", CFG]) == 0
    assert "**Verdict: PASS**" in capsys.readouterr().out


def test_gate_blocks_v2_and_names_cases(runs, tmp_path, monkeypatch):
    summary = tmp_path / "step_summary.md"
    monkeypatch.setenv("GITHUB_STEP_SUMMARY", str(summary))
    assert main(["gate", "--baseline", str(runs / "main"), "--candidate", str(runs / "pr"), "--config", CFG]) == 1
    md = (runs / "pr" / "gate.md").read_text()
    assert "BLOCKED" in md and "refund-escalation-001" in md and "'critical' cases all pass | FAIL" in md
    assert "does not echo email" in md
    assert summary.read_text() == md + "\n"


def test_import_errors_and_strict(tmp_path, capsys):
    p = tmp_path / "t.jsonl"
    p.write_text('{"id": "a", "input": "q", "output": "r"}\n{bad\n')
    assert main(["import", str(p), "--out", str(tmp_path / "o.jsonl")]) == 0
    assert "1 skipped" in capsys.readouterr().out
    assert main(["import", str(p), "--out", str(tmp_path / "o2.jsonl"), "--strict"]) == 1
    assert not (tmp_path / "o2.jsonl").exists()
    p.write_text("{bad\n")
    assert main(["import", str(p), "--out", str(tmp_path / "o3.jsonl")]) == 1


def test_usage_errors_exit_2(runs, tmp_path):
    bad = tmp_path / "bad.toml"
    bad.write_text("[gate.absolute]\nmin_pass_rat = 0.8\n")
    assert main(["gate", "--baseline", str(runs / "main"), "--candidate", str(runs / "pr"), "--config", str(bad)]) == 2
    assert main(["gate", "--baseline", str(tmp_path / "nope"), "--candidate", str(runs / "pr"), "--config", CFG]) == 2
    assert main(["run", "--cases", str(tmp_path / "missing.jsonl"), "--command", AGENT, "--out", str(tmp_path / "x")]) == 2
