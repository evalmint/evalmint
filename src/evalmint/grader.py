"""LLM grader for the behaviours deterministic checks cannot capture.

One criterion per case (the rubric), verdict pass or fail with a one-sentence reason.
Prompt pattern reused from the public eval sample: grade one criterion only, partial means
fail, tool results are the ground truth for facts.
"""

from __future__ import annotations

import json

from .checks import Observation
from .llm import LLMClient
from .schema import Case

SYSTEM = "You grade one reply from an AI agent against one criterion. Answer only with the JSON requested."

TEMPLATE = """Grade ONE criterion only, written below as the rubric. Ignore style, length and tone unless
the rubric mentions them. Tool calls, numbers and formats were already checked by code.

Decide "pass" if the reply fully meets the rubric, otherwise "fail". When it partly meets it, choose "fail".
Base the decision only on the request, the tool results and the reply. Tool results are the ground truth.

<request>
{request}
</request>

<tool_results>
{tool_results}
</tool_results>

<reply>
{reply}
</reply>

<rubric>
{rubric}
</rubric>

Give a one-sentence reason first, then the verdict."""

VERDICT_SCHEMA = {
    "type": "object",
    "properties": {"reason": {"type": "string"}, "verdict": {"type": "string", "enum": ["pass", "fail"]}},
    "required": ["reason", "verdict"],
    "additionalProperties": False,
}


def format_tool_results(calls: list[dict], limit: int = 3000) -> str:
    if not calls:
        return "(no tools were called)"
    parts = []
    for c in calls:
        tag = "ERROR" if c.get("error") else "OK"
        parts.append(f"{c.get('name')}({json.dumps(c.get('arguments') or {}, ensure_ascii=False)}) -> [{tag}] {c.get('result')}")
    return "\n".join(parts)[:limit]


def build_prompt(case: Case, obs: Observation) -> str:
    return TEMPLATE.format(request=case.input, tool_results=format_tool_results(obs.tool_calls),
                           reply=obs.output, rubric=case.rubric or "")


class LLMGrader:
    def __init__(self, client: LLMClient):
        self.client = client

    def __call__(self, case: Case, obs: Observation) -> dict:
        r = self.client.complete(SYSTEM, build_prompt(case, obs), VERDICT_SCHEMA)
        try:
            data = r.json()
            verdict = data.get("verdict")
            if verdict not in ("pass", "fail"):
                raise ValueError(f"bad verdict {verdict!r}")
        except (json.JSONDecodeError, ValueError, AttributeError) as e:
            return {"verdict": "error", "reason": f"unparseable grader output: {e}", "cost_usd": r.cost_usd,
                    "model": self.client.model}
        return {"verdict": verdict, "reason": data.get("reason", ""), "cost_usd": r.cost_usd, "model": self.client.model}
