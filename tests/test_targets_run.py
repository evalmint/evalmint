import json
import sys

from regression_agent.checks import Observation
from regression_agent.run import load_run, run_case, run_suite, summarize, write_run
from regression_agent.schema import Case, RunRecord, Trace
from regression_agent.targets import CommandTarget, ReplayTarget, TargetResult


def case(**kw):
    d = {"id": "c1", "input": "where is BK-1?", "checks": [{"type": "contains", "value": "BK-1"}]}
    d.update(kw)
    return Case.from_dict(d)


class Fixed:
    name = "fixed"

    def __init__(self, output, calls=None, error=None):
        self.r = TargetResult(Observation(output, calls or [], 100.0, 0.001), error)

    def __call__(self, c):
        return self.r


def test_replay_by_trace_id_then_input():
    traces = [Trace.from_dict({"id": "t1", "input": "where is BK-1?", "output": "BK-1 is booked", "latency_ms": 5}),
              Trace.from_dict({"id": "t2", "input": "other", "output": "nope"})]
    rt = ReplayTarget(traces)
    assert rt(case(source_trace_ids=["t2"])).obs.output == "nope"
    assert rt(case()).obs.output == "BK-1 is booked"
    assert rt(case(input="unknown")).error


def test_command_target_round_trip(tmp_path):
    script = tmp_path / "agent.py"
    script.write_text("import json,sys\nd=json.load(sys.stdin)\n"
                      "print(json.dumps({'output': 'echo ' + d['input'], 'tool_calls': [{'name': 't', 'arguments': {}}], 'cost_usd': 0.01}))\n")
    r = CommandTarget(f"{sys.executable} {script}")(case())
    assert r.error is None and r.obs.output == "echo where is BK-1?" and r.obs.cost_usd == 0.01
    assert r.obs.latency_ms is not None  # wall time filled in when the agent reports none


def test_command_target_errors(tmp_path):
    bad = tmp_path / "bad.py"
    bad.write_text("print('not json')\n")
    assert "invalid JSON" in CommandTarget(f"{sys.executable} {bad}")(case()).error
    crash = tmp_path / "crash.py"
    crash.write_text("import sys\nsys.stderr.write('boom')\nsys.exit(3)\n")
    assert "exit code 3: boom" in CommandTarget(f"{sys.executable} {crash}")(case()).error
    slow = tmp_path / "slow.py"
    slow.write_text("import time\ntime.sleep(5)\n")
    assert "timed out" in CommandTarget(f"{sys.executable} {slow}", timeout_s=0.2)(case()).error
    assert "could not start" in CommandTarget("/no/such/binary")(case()).error


def test_run_case_paths():
    assert run_case(case(), Fixed("BK-1 ok")).passed
    r = run_case(case(), Fixed("nothing"))
    assert not r.passed and r.failed_by == "checks"
    r = run_case(case(), Fixed("", error="boom"))
    assert r.failed_by == "error" and r.error == "boom"


def test_grader_only_runs_after_checks_pass():
    calls = []

    def grader(c, obs):
        calls.append(c.id)
        return {"verdict": "fail", "reason": "rude", "cost_usd": 0.0}

    c = case(rubric="polite")
    assert run_case(c, Fixed("nothing"), grader).failed_by == "checks"
    assert calls == []
    r = run_case(c, Fixed("BK-1 ok"), grader)
    assert r.failed_by == "grader" and r.grader["reason"] == "rude" and calls == ["c1"]


def test_rubric_only_case_without_grader_is_skipped():
    r = run_case(Case.from_dict({"id": "c", "input": "x", "rubric": "polite"}), Fixed("hi"))
    assert r.skipped and not r.passed
    assert summarize([r])["n"] == 0


def test_only_approved_filter():
    cases = [case(id="a", status="approved"), case(id="b")]
    assert [r.case_id for r in run_suite(cases, Fixed("BK-1"), only_approved=True)] == ["a"]


def test_summary_and_write_load(tmp_path):
    recs = [RunRecord("a", "x", True, latency_ms=100, cost_usd=0.01),
            RunRecord("b", "x", False, latency_ms=300, cost_usd=0.03, failed_by="checks"),
            RunRecord("c", "y", True, latency_ms=200)]
    s = write_run(tmp_path / "run", recs, {"target": "test"})
    assert s["pass_rate"] == round(2 / 3, 4)
    assert s["categories"]["x"] == {"n": 2, "passed": 1, "pass_rate": 0.5}
    assert s["latency_ms"]["p95"] == 300 and s["cost_usd"]["mean_per_case"] == 0.02
    assert s["failed_by"] == {"checks": 1}
    assert json.loads((tmp_path / "run" / "summary.json").read_text())["target"] == "test"
    assert load_run(tmp_path / "run") == recs
