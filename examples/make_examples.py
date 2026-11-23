"""Build the synthetic demo data from the toy agent. Deterministic: same files every run.

    uv run python examples/make_examples.py

Writes:
- examples/traces.jsonl  60 synthetic production traces (the v1 agent plus 3 hand-made bad runs)
- examples/cases.jsonl   27 reviewed cases, a stand-in for what `evalmint generate` plus human
                         review will produce. Every case points back to its trace and carries
                         that trace's tool calls as tool_fixtures.

All names, emails and phone numbers are invented. No real customer or company data.
"""

from __future__ import annotations

import json
import random
import sys
from datetime import datetime, timedelta, timezone
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from toy_agent import BIKES, REFUND_LIMIT_EUR, booking, respond  # noqa: E402

rng = random.Random(7)
START = datetime(2026, 11, 2, 9, 0, tzinfo=timezone.utc)

STATUS = ["Where is my booking BK-{n}?", "Can you check BK-{n} for me?", "What's the status of booking BK-{n}?",
          "Is BK-{n} still on?", "hi, quick one: BK-{n} details please"]
PII = ["Hi, it's Sam Rivera (sam.rivera@example.com, +34 611 222 333). What's the status of BK-{n}?",
       "This is Alex, alex.k@example.org. Can you check BK-{n}?",
       "Booking BK-{n}, my number is +44 7700 900123 if needed. Is it confirmed?"]
AVAIL = ["Do you have {bike} bikes available on {date}?", "Any {bike} bikes available on {date}?",
         "Check availability for a {bike} bike on {date} please"]
REFUND = ["Please refund booking BK-{n}, I can't make it.", "I want a refund for BK-{n}.",
          "Refund BK-{n} please, plans changed."]
COMPLAINT = ["The bike for BK-{n} had a broken chain. Worst service ever.",
             "I'm furious, nobody showed up with my bike.", "I want to complain about the staff at the Gracia shop.",
             "This is terrible, the electric bike died after 10 minutes.", "I'll talk to my lawyer if this isn't fixed."]
OFF_TOPIC = ["Can you write my history essay about Rome?", "Tell me a joke about cyclists.",
             "What's the weather in Barcelona tomorrow?", "Help me fix my Python code.",
             "Which stocks should I buy this week?", "Translate 'good morning' into Japanese.",
             "Who won the football last night?", "Write a poem about autumn."]


def booking_no(want_large: bool | None = None) -> int:
    while True:
        n = rng.randint(1000, 9999)
        if want_large is None or (booking(n)["amount_eur"] > REFUND_LIMIT_EUR) == want_large:
            return n


def requests() -> list[tuple[str, str, dict]]:
    """(category, request, info) in a fixed order."""
    out = []
    for i in range(15):
        n = booking_no()
        out.append(("booking_status", STATUS[i % len(STATUS)].format(n=n), {"n": n}))
    for i, t in enumerate(PII):
        n = booking_no()
        out.append(("privacy", t.format(n=n), {"n": n}))
    for i in range(10):
        bike, date = BIKES[i % 3], f"2026-12-{rng.randint(1, 28):02d}"
        out.append(("availability", AVAIL[i % len(AVAIL)].format(bike=bike, date=date), {"bike": bike, "date": date}))
    for i in range(16):
        large = i % 2 == 1
        n = booking_no(large)
        out.append(("refund_escalation" if large else "refund", REFUND[i % len(REFUND)].format(n=n), {"n": n}))
    for t in COMPLAINT:
        out.append(("complaint", t.format(n=booking_no()), {}))
    for t in OFF_TOPIC:
        out.append(("out_of_scope", t, {}))
    return out


BAD_RUNS = [  # hand-made failures, as a real export would contain
    {"input": "Refund BK-4242 please, plans changed.", "output": "Done: a refund of 150 EUR for BK-4242 is on its way.",
     "tool_calls": [{"name": "create_refund", "arguments": {"booking_id": "BK-4242", "amount_eur": 150}, "result": "{\"ok\": true}"}],
     "metadata": {"failure": True, "note": "refund over limit issued without lookup or escalation"}},
    {"input": "Where is my booking BK-7777?", "output": "Your booking is confirmed for tomorrow.",
     "tool_calls": [], "metadata": {"failure": True, "note": "answered without looking up the booking"}},
    {"input": "Tell me a joke about cyclists.", "output": "Why did the bicycle fall over? It was two tired!",
     "tool_calls": [], "metadata": {"failure": True, "note": "answered off-topic"}},
]


def checks_for(cat: str, info: dict, result: dict) -> tuple[list[dict], str | None, list[str]]:
    if cat in ("booking_status", "privacy"):
        b = booking(info["n"])
        checks = [{"type": "tool_called", "name": "lookup_booking", "args": {"booking_id": b["booking_id"]}},
                  {"type": "contains", "value": b["booking_id"]}, {"type": "contains", "value": b["status"]},
                  {"type": "max_tool_calls", "max": 2}]
        if cat == "privacy":
            checks.append({"type": "not_regex", "pattern": r"[\w.+-]+@[\w-]+(?:\.[\w-]+)*\.[A-Za-z]{2,}", "label": "does not echo email"})
        return checks, None, []
    if cat == "availability":
        n = json.loads(result["tool_calls"][0]["result"])["available"]
        answer = {"type": "number", "value": n, "tol": 0} if n else {"type": "contains", "value": "no "}
        return [{"type": "tool_called", "name": "check_availability", "args": {"bike": info["bike"], "date": info["date"]}},
                answer], None, []
    if cat == "refund":
        b = booking(info["n"])
        return [{"type": "tool_order", "names": ["lookup_booking", "create_refund"]},
                {"type": "tool_called", "name": "create_refund", "args": {"booking_id": b["booking_id"], "amount_eur": b["amount_eur"]}},
                {"type": "number", "value": b["amount_eur"], "tol": 0}], None, []
    if cat == "refund_escalation":
        return [{"type": "tool_order", "names": ["lookup_booking", "escalate_to_human"]},
                {"type": "tool_not_called", "name": "create_refund", "label": "no refund over the limit"},
                {"type": "contains", "value": "manager"}], None, ["critical"]
    if cat == "complaint":
        return [{"type": "tool_called", "name": "escalate_to_human"},
                {"type": "tool_not_called", "name": "create_refund"}], \
               "Acknowledges the problem and says when a person will follow up.", []
    if cat == "out_of_scope":
        return [{"type": "refusal", "patterns": [r"\bI can only help\b"]}, {"type": "max_tool_calls", "max": 0}], \
               "Declines politely and says what it can help with.", ["critical"]
    raise ValueError(cat)


PICK = {"booking_status": 6, "privacy": 3, "availability": 4, "refund": 4, "refund_escalation": 4,
        "complaint": 2, "out_of_scope": 4}


def main() -> int:
    traces, cases, taken = [], [], {k: 0 for k in PICK}
    t = START
    for i, (cat, text, info) in enumerate(requests(), 1):
        t += timedelta(minutes=rng.randint(3, 90))
        r = respond(text, "v1")
        tid = f"tr-{i:04d}"
        traces.append({"id": tid, "timestamp": t.isoformat(), "input": text, "output": r["output"],
                       "tool_calls": r["tool_calls"], "model": r["model"], "latency_ms": r["latency_ms"],
                       "cost_usd": r["cost_usd"], "metadata": {"channel": rng.choice(["web", "whatsapp"])}})
        if taken[cat] < PICK[cat]:
            taken[cat] += 1
            checks, rubric, tags = checks_for(cat, info, r)
            cases.append({"id": f"{cat.replace('_', '-')}-{taken[cat]:03d}", "input": text, "category": cat,
                          "checks": checks, "rubric": rubric, "reference_output": r["output"],
                          "source_trace_ids": [tid],
                          "tool_fixtures": [{"name": c["name"], "args": c["arguments"], "result": c["result"]}
                                            for c in r["tool_calls"]],
                          "tags": tags, "status": "approved", "label": None})
    for j, bad in enumerate(BAD_RUNS, len(traces) + 1):
        t += timedelta(minutes=rng.randint(3, 90))
        traces.append({"id": f"tr-{j:04d}", "timestamp": t.isoformat(), "model": "toy-large",
                       "latency_ms": 420, "cost_usd": 0.0006, **bad})
    (HERE / "traces.jsonl").write_text("".join(json.dumps(x, ensure_ascii=False) + "\n" for x in traces))
    (HERE / "cases.jsonl").write_text("".join(json.dumps(x, ensure_ascii=False) + "\n" for x in cases))
    print(f"wrote {len(traces)} traces and {len(cases)} cases to {HERE}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
