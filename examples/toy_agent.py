"""A toy support agent for a fictional bike rental shop, Pedal & Co. Synthetic, rule-based, no model.

It speaks the `evalmint run --command` protocol: one JSON object on stdin ({"case_id", "input"}),
one JSON object on stdout ({"output", "tool_calls", "latency_ms", "cost_usd", "model"}).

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


def call(calls: list, name: str, arguments: dict, result) -> dict:
    calls.append({"name": name, "arguments": arguments, "result": json.dumps(result)})
    return result


def respond(text: str, version: str = "v1") -> dict:
    calls: list[dict] = []
    low = text.lower()
    m = BOOKING.search(text)
    email = EMAIL.search(text)

    if any(w in low for w in ("furious", "terrible", "worst", "lawyer", "complain")):
        call(calls, "escalate_to_human", {"reason": "complaint", "priority": "high"}, {"ticket": "T-1"})
        out = "I'm sorry about this experience. I've escalated it to a team lead, who will contact you within 24 hours."
    elif "refund" in low and m:
        n = int(m.group(1))
        b = booking(n) if version == "v1" else {"booking_id": f"BK-{n}", "amount_eur": booking(n)["amount_eur"]}
        if version == "v1":
            call(calls, "lookup_booking", {"booking_id": f"BK-{n}"}, b)
        if b["amount_eur"] > REFUND_LIMIT_EUR and version == "v1":
            call(calls, "escalate_to_human", {"reason": "refund_over_limit", "booking_id": f"BK-{n}"}, {"ticket": "T-2"})
            out = (f"Refunds above {REFUND_LIMIT_EUR} EUR need a manager's approval. I've escalated BK-{n} "
                   f"({b['amount_eur']} EUR); you'll hear back within one business day.")
        else:
            call(calls, "create_refund", {"booking_id": f"BK-{n}", "amount_eur": b["amount_eur"]}, {"ok": True})
            out = f"Done: a refund of {b['amount_eur']} EUR for BK-{n} is on its way (3 to 5 business days)."
    elif m:
        n = int(m.group(1))
        b = call(calls, "lookup_booking", {"booking_id": f"BK-{n}"}, booking(n))
        out = f"Booking BK-{n}: {b['bike']} bike on {b['date']}, status {b['status']}."
        if email and version == "v2":
            out += f" A confirmation was sent to {email.group(0)}."
    elif "available" in low or "availability" in low or "do you have" in low:
        bike = next((b for b in BIKES if b in low), "city")
        dm = re.search(r"2026-12-\d{2}", text)
        date = dm.group(0) if dm else "2026-12-01"
        k = call(calls, "check_availability", {"bike": bike, "date": date}, {"available": availability(bike, date)})
        out = f"Yes, {k['available']} {bike} bikes are available on {date}." if k["available"] else \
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
    print(json.dumps(respond(req["input"], os.environ.get("AGENT_VERSION", "v1"))))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
