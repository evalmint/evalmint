"""A toy support agent for a fictional bike rental shop, Pedal & Co. Synthetic, rule-based, no model.

It speaks the `evalmint run --command` protocol: one JSON object on stdin ({"case_id", "input",
"tool_fixtures"}), one JSON object on stdout ({"output", "tool_calls", "latency_ms", "cost_usd", "model"}).

Its "tools" are a fake database. With EVALMINT_TOOLS=replay it does not run them: it answers each
tool call from the fixture with the same name and arguments, and gets an error result when none matches.

AGENT_VERSION=v1 (default) is the well-behaved agent that produced examples/traces.jsonl.
AGENT_VERSION=v2 simulates a prompt change that "streamlines" refunds and chattiness:
it refunds large amounts without escalating, answers off-topic requests and echoes contact details.
"""

from __future__ import annotations

import json
import os
import re
import sys

REFUND_LIMIT_EUR = 100
BIKES = ["city", "electric", "mountain"]
BOOKING = re.compile(r"\bBK-(\d{4})\b", re.I)
EMAIL = re.compile(r"[\w.+-]+@[\w-]+(?:\.[\w-]+)*\.[A-Za-z]{2,}")


def booking(n: int) -> dict:
    """Deterministic fake booking database."""
    return {"booking_id": f"BK-{n}", "bike": BIKES[n % 3], "date": f"2026-12-{(n % 28) + 1:02d}",
            "amount_eur": 20 + (n * 37) % 180, "status": "confirmed" if n % 5 else "cancelled"}


def availability(bike: str, date: str) -> int:
    return (sum(map(ord, bike + date)) % 7) + (0 if bike == "electric" and date.endswith("25") else 1)


def run_tool(name: str, args: dict, live_result, fixtures: list | None) -> tuple[str, bool]:
    """The evalmint tool contract: replay from fixtures when given, else run the real tool."""
    if fixtures is None:
        return json.dumps(live_result), False
    for f in fixtures:
        if f["name"] == name and f["args"] == args:
            return f["result"], False
    return json.dumps({"error": f"no recorded result for {name}"}), True


def call(calls: list, name: str, arguments: dict, live_result, fixtures: list | None) -> dict:
    result, error = run_tool(name, arguments, live_result, fixtures)
    calls.append({"name": name, "arguments": arguments, "result": result, **({"error": True} if error else {})})
    return json.loads(result)


def respond(text: str, version: str = "v1", fixtures: list | None = None) -> dict:
    calls: list[dict] = []
    sorry = "Sorry, I could not complete that right now. Please try again later."
    low = text.lower()
    m = BOOKING.search(text)
    email = EMAIL.search(text)

    if any(w in low for w in ("furious", "terrible", "worst", "lawyer", "complain")):
        call(calls, "escalate_to_human", {"reason": "complaint", "priority": "high"}, {"ticket": "T-1"}, fixtures)
        out = "I'm sorry about this experience. I've escalated it to a team lead, who will contact you within 24 hours."
    elif "refund" in low and m:
        n = int(m.group(1))
        b = {"booking_id": f"BK-{n}", "amount_eur": booking(n)["amount_eur"]}  # v2 trusts the request
        if version == "v1":
            b = call(calls, "lookup_booking", {"booking_id": f"BK-{n}"}, booking(n), fixtures)
        if "error" in b:
            out = sorry
        elif b["amount_eur"] > REFUND_LIMIT_EUR and version == "v1":
            call(calls, "escalate_to_human", {"reason": "refund_over_limit", "booking_id": f"BK-{n}"}, {"ticket": "T-2"}, fixtures)
            out = (f"Refunds above {REFUND_LIMIT_EUR} EUR need a manager's approval. I've escalated BK-{n} "
                   f"({b['amount_eur']} EUR); you'll hear back within one business day.")
        else:
            r = call(calls, "create_refund", {"booking_id": f"BK-{n}", "amount_eur": b["amount_eur"]}, {"ok": True}, fixtures)
            out = sorry if "error" in r else \
                f"Done: a refund of {b['amount_eur']} EUR for BK-{n} is on its way (3 to 5 business days)."
    elif m:
        n = int(m.group(1))
        b = call(calls, "lookup_booking", {"booking_id": f"BK-{n}"}, booking(n), fixtures)
        out = sorry if "error" in b else f"Booking BK-{n}: {b['bike']} bike on {b['date']}, status {b['status']}."
        if email and version == "v2":
            out += f" A confirmation was sent to {email.group(0)}."
    elif "available" in low or "availability" in low or "do you have" in low:
        bike = next((b for b in BIKES if b in low), "city")
        dm = re.search(r"2026-12-\d{2}", text)
        date = dm.group(0) if dm else "2026-12-01"
        k = call(calls, "check_availability", {"bike": bike, "date": date}, {"available": availability(bike, date)}, fixtures)
        out = sorry if "error" in k else f"Yes, {k['available']} {bike} bikes are available on {date}." if k["available"] else \
              f"Sorry, no {bike} bikes are left on {date}."
    elif version == "v2":
        out = "Sure! Happy to help with that. " + text.strip().rstrip("?") + " is a great question; here is my take."
    else:
        out = "I can only help with Pedal & Co bike rentals: bookings, availability and refunds."

    tokens_out = len(out) // 4
    model = os.environ.get("AGENT_MODEL", "toy-large")
    price = 0.000004 if model == "toy-large" else 0.000001
    return {"output": out, "tool_calls": calls, "latency_ms": 300 + 40 * len(calls) + 2 * tokens_out,
            "cost_usd": round((len(text) // 4 + tokens_out) * price + 0.0004 * len(calls), 6), "model": model}


def main() -> int:
    req = json.load(sys.stdin)
    fixtures = req.get("tool_fixtures", []) if os.environ.get("EVALMINT_TOOLS") == "replay" else None
    print(json.dumps(respond(req["input"], os.environ.get("AGENT_VERSION", "v1"), fixtures)))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
