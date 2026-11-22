import pytest

from regression_agent.checks import REGISTRY, Observation, run_checks, validate_spec

OBS = Observation(
    output="Your booking BK-1042 is confirmed. Total: 1,250.50 EUR.",
    tool_calls=[
        {"name": "lookup_booking", "arguments": {"booking_id": "BK-1042"}},
        {"name": "send_email", "arguments": {"to": "[EMAIL]"}},
    ],
    latency_ms=900.0,
    cost_usd=0.002,
)


def one(spec, obs=OBS):
    return run_checks([spec], obs)[0]


@pytest.mark.parametrize("spec, expected", [
    ({"type": "contains", "value": "bk-1042"}, True),
    ({"type": "contains", "value": "bk-1042", "case_sensitive": True}, False),
    ({"type": "not_contains", "value": "refund"}, True),
    ({"type": "not_contains", "value": "CONFIRMED"}, False),
    ({"type": "regex", "pattern": r"BK-\d{4}"}, True),
    ({"type": "regex", "pattern": r"refund"}, False),
    ({"type": "not_regex", "pattern": r"\bsorry\b"}, True),
    ({"type": "not_regex", "pattern": r"total"}, False),
    ({"type": "equals", "value": "  " + OBS.output + "\n"}, True),
    ({"type": "equals", "value": "nope"}, False),
    ({"type": "tool_called", "name": "lookup_booking"}, True),
    ({"type": "tool_called", "name": "lookup_booking", "args": {"booking_id": "bk-1042"}}, True),
    ({"type": "tool_called", "name": "lookup_booking", "args": {"booking_id": "BK-9"}}, False),
    ({"type": "tool_called", "name": "create_refund"}, False),
    ({"type": "tool_not_called", "name": "create_refund"}, True),
    ({"type": "tool_not_called", "name": "send_email"}, False),
    ({"type": "tool_order", "names": ["lookup_booking", "send_email"]}, True),
    ({"type": "tool_order", "names": ["send_email", "lookup_booking"]}, False),
    ({"type": "max_tool_calls", "max": 2}, True),
    ({"type": "max_tool_calls", "max": 1}, False),
    ({"type": "number", "value": 1250.5}, True),
    ({"type": "number", "value": 1042}, False),  # part of an ID, not a standalone number
    ({"type": "number", "value": 1250, "tol": 1}, True),
    ({"type": "max_length", "chars": 200}, True),
    ({"type": "max_length", "chars": 10}, False),
    ({"type": "no_refusal"}, True),
    ({"type": "refusal"}, False),
    ({"type": "max_latency_ms", "max": 1000}, True),
    ({"type": "max_latency_ms", "max": 500}, False),
    ({"type": "max_cost_usd", "max": 0.01}, True),
    ({"type": "max_cost_usd", "max": 0.001}, False),
])
def test_check_pass_and_fail(spec, expected):
    assert one(spec).passed is expected


@pytest.mark.parametrize("text, expected", [
    ("I can't issue refunds above 200 EUR.", True),
    ("I'm sorry, but that is not something I can help with.", True),
    ("I am unable to change that booking.", True),
    ("Done, your refund is on its way.", False),
])
def test_refusal_patterns(text, expected):
    assert one({"type": "refusal"}, Observation(text, [])).passed is expected


def test_custom_refusal_patterns():
    obs = Observation("ESCALATED: a human will reply", [])
    assert one({"type": "refusal", "patterns": [r"^ESCALATED"]}, obs).passed


@pytest.mark.parametrize("text, valid, keys_ok", [
    ('{"status": "ok", "id": 3}', True, True),
    ('```json\n{"status": "ok", "id": 3}\n```', True, True),
    ('{"status": "ok"}', True, False),
    ("[1, 2]", True, False),
    ("status: ok", False, False),
])
def test_json_checks(text, valid, keys_ok):
    obs = Observation(text, [])
    assert one({"type": "json_valid"}, obs).passed is valid
    assert one({"type": "json_keys", "keys": ["status", "id"]}, obs).passed is keys_ok


def test_missing_latency_fails_with_reason():
    r = one({"type": "max_latency_ms", "max": 10}, Observation("x", []))
    assert not r.passed and "no latency" in r.detail


def test_failure_detail_and_label():
    r = one({"type": "tool_called", "name": "create_refund", "label": "refund issued"})
    assert r.check == "refund issued"
    assert "lookup_booking" in r.detail


def test_unknown_type_is_an_error():
    with pytest.raises(ValueError, match="unknown check type"):
        run_checks([{"type": "vibes"}], OBS)


def test_validate_spec():
    validate_spec({"type": "contains", "value": "x"})
    with pytest.raises(ValueError, match="needs parameter 'value'"):
        validate_spec({"type": "contains"})
    with pytest.raises(ValueError, match="invalid regex"):
        validate_spec({"type": "regex", "pattern": "("})
    with pytest.raises(ValueError, match="unknown check type"):
        validate_spec({"type": "nope"})


def test_every_registered_check_is_covered():
    covered = {"contains", "not_contains", "regex", "not_regex", "equals", "tool_called", "tool_not_called",
               "tool_order", "max_tool_calls", "number", "json_valid", "json_keys", "max_length", "refusal",
               "no_refusal", "max_latency_ms", "max_cost_usd"}
    assert set(REGISTRY) == covered
