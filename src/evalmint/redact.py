"""PII redaction hook. Applied to every prompt before a model call (see llm.RedactingClient)
and optionally to traces at import time.

The default redactor is regex-based and deliberately conservative. Teams with stricter needs
plug in their own callable: `[redact] hook = "package.module:function"` in evalmint.toml.
"""

from __future__ import annotations

import importlib
import re
from typing import Callable

from .schema import Trace

Redactor = Callable[[str], str]

EMAIL = re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}")
IBAN = re.compile(r"\b[A-Z]{2}\d{2}(?:[ ]?[A-Z0-9]{4}){2,7}(?:[ ]?[A-Z0-9]{1,4})?\b")
CARD = re.compile(r"\b(?:\d[ -]?){13,19}\b")
PHONE = re.compile(r"(?<![\w])\+?\d[\d ().-]{7,}\d(?![\w])")


def _luhn_ok(digits: str) -> bool:
    total, alt = 0, False
    for ch in reversed(digits):
        d = int(ch)
        if alt:
            d *= 2
            if d > 9:
                d -= 9
        total += d
        alt = not alt
    return total % 10 == 0


def _card(m: re.Match) -> str:
    digits = re.sub(r"\D", "", m.group(0))
    return "[CARD]" if 13 <= len(digits) <= 19 and _luhn_ok(digits) else m.group(0)


def default_redactor(text: str) -> str:
    if not text:
        return text
    text = EMAIL.sub("[EMAIL]", text)
    text = IBAN.sub("[IBAN]", text)
    text = CARD.sub(_card, text)
    text = PHONE.sub(lambda m: "[PHONE]" if sum(c.isdigit() for c in m.group(0)) >= 9 else m.group(0), text)
    return text


def load_hook(spec: str | None) -> Redactor:
    """'pkg.module:function' -> callable. None or '' -> default redactor."""
    if not spec:
        return default_redactor
    mod, _, fn = spec.partition(":")
    if not fn:
        raise ValueError(f"redact hook must look like 'package.module:function', got {spec!r}")
    return getattr(importlib.import_module(mod), fn)


def redact_trace(t: Trace, redactor: Redactor = default_redactor) -> Trace:
    t.input = redactor(t.input)
    t.output = redactor(t.output)
    for c in t.tool_calls:
        if c.result is not None:
            c.result = redactor(c.result)
        c.arguments = {k: redactor(v) if isinstance(v, str) else v for k, v in c.arguments.items()}
    t.messages = [{**m, "content": redactor(m["content"])} if isinstance(m.get("content"), str) else m for m in t.messages]
    return t
