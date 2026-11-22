import json

import pytest

from regression_agent.importers import get_importer


def write_lines(path, rows):
    path.write_text("\n".join(r if isinstance(r, str) else json.dumps(r) for r in rows) + "\n")


def test_canonical_and_alias_fields(tmp_path):
    p = tmp_path / "t.jsonl"
    write_lines(p, [
        {"id": "a", "input": "q1", "output": "r1"},
        {"trace_id": "b", "prompt": "q2", "response": "r2", "latency_s": 1.5,
         "tools": [{"tool": "search", "args": '{"q": "x"}', "observation": "found", "is_error": True}]},
        {"run_id": "c", "messages": [{"role": "system", "content": "s"}, {"role": "user", "content": "last q"}],
         "answer": "r3"},
    ])
    res = get_importer("jsonl").load(p)
    assert res.errors == []
    a, b, c = res.traces
    assert a.source == "jsonl"
    assert b.input == "q2" and b.latency_ms == 1500
    assert b.tool_calls[0].name == "search" and b.tool_calls[0].arguments == {"q": "x"} and b.tool_calls[0].error
    assert c.input == "last q" and c.output == "r3"


def test_bad_lines_are_reported_not_fatal(tmp_path):
    p = tmp_path / "t.jsonl"
    write_lines(p, [
        {"id": "a", "input": "q", "output": "r"},
        "{not json",
        "[1, 2]",
        {"id": "b", "output": "no input"},
        {"id": "a", "input": "dup", "output": "r"},
        "",
        {"id": "c", "input": "q", "output": "r", "tools": [{"tool": "x", "args": "not json"}]},
    ])
    res = get_importer("jsonl").load(p)
    assert [t.id for t in res.traces] == ["a", "c"]
    assert res.traces[1].tool_calls[0].arguments == {"_raw": "not json"}
    assert len(res.errors) == 4
    assert ":2: invalid JSON" in res.errors[0]
    assert "duplicate trace id" in res.errors[3]


def test_unknown_format():
    with pytest.raises(ValueError, match="available: jsonl"):
        get_importer("csv")
