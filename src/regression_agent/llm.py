"""LLM client interface used by case generation and the grader.

Real clients (Anthropic Messages API, OpenAI-compatible chat completions) arrive in week 2
and 3. Everything is tested through FakeLLM. Every client used by the product is wrapped in
RedactingClient, so PII redaction before a model call is enforced in code, not by convention.
API keys are read from the environment by real clients and never logged or stored.
"""

from __future__ import annotations

import json
from dataclasses import dataclass, field
from typing import Protocol

from .redact import Redactor, default_redactor


@dataclass
class LLMResponse:
    text: str
    input_tokens: int = 0
    output_tokens: int = 0
    cost_usd: float = 0.0

    def json(self):
        return json.loads(self.text)


class LLMClient(Protocol):
    model: str

    def complete(self, system: str, prompt: str, schema: dict | None = None) -> LLMResponse: ...


class BudgetExceeded(RuntimeError):
    pass


@dataclass
class FakeLLM:
    """Scripted replies in order (str or dict, dicts are JSON-encoded). Records every call."""

    replies: list = field(default_factory=list)
    model: str = "fake"
    cost_per_call: float = 0.0
    calls: list[dict] = field(default_factory=list)

    def complete(self, system: str, prompt: str, schema: dict | None = None) -> LLMResponse:
        self.calls.append({"system": system, "prompt": prompt, "schema": schema})
        if not self.replies:
            raise RuntimeError("FakeLLM has no scripted reply left")
        r = self.replies.pop(0)
        text = r if isinstance(r, str) else json.dumps(r)
        return LLMResponse(text, len(prompt) // 4, len(text) // 4, self.cost_per_call)


class RedactingClient:
    """Wraps any client: redacts system and prompt text, and stops at a spend cap."""

    def __init__(self, inner: LLMClient, redactor: Redactor = default_redactor, max_usd: float = 1.0):
        self.inner = inner
        self.model = inner.model
        self.redactor = redactor
        self.max_usd = max_usd
        self.spent_usd = 0.0

    def complete(self, system: str, prompt: str, schema: dict | None = None) -> LLMResponse:
        if self.spent_usd >= self.max_usd:
            raise BudgetExceeded(f"spend cap ${self.max_usd:.2f} reached (${self.spent_usd:.4f} spent)")
        r = self.inner.complete(self.redactor(system), self.redactor(prompt), schema)
        self.spent_usd += r.cost_usd
        return r
