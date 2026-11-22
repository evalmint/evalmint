import json

import pytest

from regression_agent.schema import Case, RunRecord, SchemaError, Trace, load_cases, write_jsonl


def trace_dict(**kw):
    d = {"id": "t1", "input": "hi", "output": "hello", "tool_calls": [{"name": "lookup", "arguments": {"id": 1}, "result": {"ok": True}}]}
    d.update(kw)
    return d


def test_trace_round_trip():
    t = Trace.from_dict(trace_dict(latency_ms=120))
    assert t.tool_calls[0].name == "lookup"
    assert t.tool_calls[0].result == '{"ok": true}'  # non-string results are serialized
    assert Trace.from_dict(t.to_dict()) == t


def test_trace_int_id_becomes_string():
    assert Trace.from_dict(trace_dict(id=7)).id == "7"


@pytest.mark.parametrize("bad, msg", [
    ({"input": ""}, "'input'"),
    ({"output": None}, "'output'"),
    ({"tool_calls": "x"}, "'tool_calls'"),
    ({"tool_calls": [{"arguments": {}}]}, "tool_calls[0]"),
    ({"latency_ms": "fast"}, "'latency_ms'"),
    ({"latency_ms": True}, "'latency_ms'"),
])
def test_trace_validation_errors(bad, msg):
    with pytest.raises(SchemaError, match=msg.replace("[", r"\[").replace("]", r"\]")):
        Trace.from_dict(trace_dict(**bad))


def test_case_requires_check_or_rubric():
    with pytest.raises(SchemaError, match="at least one check or a rubric"):
        Case.from_dict({"id": "c1", "input": "x"})
    assert Case.from_dict({"id": "c1", "input": "x", "rubric": "polite"}).rubric == "polite"


@pytest.mark.parametrize("bad", [{"status": "live"}, {"label": "maybe"}, {"checks": [{"value": 1}]}])
def test_case_validation_errors(bad):
    d = {"id": "c1", "input": "x", "checks": [{"type": "contains", "value": "a"}], **bad}
    with pytest.raises(SchemaError):
        Case.from_dict(d)


def test_load_cases_rejects_duplicate_ids(tmp_path):
    p = tmp_path / "cases.jsonl"
    row = {"id": "c1", "input": "x", "checks": [{"type": "contains", "value": "a"}]}
    p.write_text(json.dumps(row) + "\n" + json.dumps(row) + "\n")
    with pytest.raises(SchemaError, match="duplicate case id"):
        load_cases(p)


def test_write_jsonl_and_runrecord_round_trip(tmp_path):
    r = RunRecord(case_id="c1", category="x", passed=True, checks=[{"check": "a", "passed": True}])
    write_jsonl(tmp_path / "r.jsonl", [r])
    back = RunRecord.from_dict(json.loads((tmp_path / "r.jsonl").read_text()))
    assert back == r
