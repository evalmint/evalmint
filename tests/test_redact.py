from regression_agent.redact import default_redactor, load_hook, redact_trace
from regression_agent.schema import Trace


def test_redacts_email_phone_card_iban():
    text = ("Mail jane.doe@example.com or call +34 612 345 678. Card 4111 1111 1111 1111, "
            "IBAN ES91 2100 0418 4502 0005 1332.")
    out = default_redactor(text)
    for secret in ("jane.doe@example.com", "612 345 678", "4111 1111 1111 1111", "ES91 2100"):
        assert secret not in out
    assert "[EMAIL]" in out and "[PHONE]" in out and "[CARD]" in out and "[IBAN]" in out


def test_keeps_ordinary_numbers_and_ids():
    text = "Booking BK-1042 costs 45.50 EUR for 3 days, order 2026-11-22."
    assert default_redactor(text) == text


def test_non_luhn_long_number_is_not_a_card():
    assert "[CARD]" not in default_redactor("ref 1234 5678 9012 3456")


def test_redact_trace_covers_all_text_fields():
    t = Trace.from_dict({
        "id": "t", "input": "I am a@b.io", "output": "Sent to a@b.io",
        "messages": [{"role": "user", "content": "a@b.io"}],
        "tool_calls": [{"name": "email", "arguments": {"to": "a@b.io", "n": 1}, "result": "ok a@b.io"}],
    })
    redact_trace(t)
    assert "a@b.io" not in str(t.to_dict())
    assert t.tool_calls[0].arguments["n"] == 1


def test_load_hook_default_and_custom():
    assert load_hook(None) is default_redactor
    assert load_hook("builtins:str")("x") == "x"
