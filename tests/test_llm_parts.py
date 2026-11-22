import pytest

from regression_agent.calibrate import calibrate, cohen_kappa, score
from regression_agent.checks import Observation
from regression_agent.generate import (dedup_and_trim, generate_cases, normalize_input, propose,
                                       stratified_sample, validate_proposals)
from regression_agent.grader import LLMGrader, build_prompt
from regression_agent.llm import BudgetExceeded, FakeLLM, RedactingClient
from regression_agent.schema import Case, RunRecord, Trace
from regression_agent.switch import verdict


def tr(i, inp, out, tools=(), failure=False):
    return Trace.from_dict({"id": f"t{i}", "input": inp, "output": out, "metadata": {"failure": failure},
                            "tool_calls": [{"name": n, "arguments": {}} for n in tools]})


# --- privacy and spend ---------------------------------------------------------------

def test_redacting_client_never_forwards_pii():
    fake = FakeLLM(["ok"])
    RedactingClient(fake).complete("sys jane@example.com", "call +34 612 345 678 or mail jane@example.com")
    sent = fake.calls[0]["system"] + fake.calls[0]["prompt"]
    assert "jane@example.com" not in sent and "612 345 678" not in sent


def test_budget_cap_stops_calls():
    c = RedactingClient(FakeLLM(["a", "b", "c"], cost_per_call=0.6), max_usd=1.0)
    c.complete("s", "p")
    c.complete("s", "p")
    with pytest.raises(BudgetExceeded):
        c.complete("s", "p")


# --- generation ----------------------------------------------------------------------

TRACES = [tr(1, "Where is booking BK-1001?", "BK-1001 is confirmed for 3 June.", ["lookup_booking"]),
          tr(2, "Where is booking BK-2002?", "BK-2002 is confirmed for 4 June.", ["lookup_booking"]),
          tr(3, "Refund BK-3003 please", "Refund of 40 EUR issued.", ["lookup_booking", "create_refund"]),
          tr(4, "Tell me a joke", "I can only help with bike rentals.")]


def test_stratified_sample_covers_rare_paths():
    many = [tr(i, f"q{i}", "a", ["lookup_booking"]) for i in range(10)] + [tr(99, "rare", "a", ["escalate"])]
    assert "t99" in [t.id for t in stratified_sample(many, 3)]


def test_propose_handles_bad_batches():
    fake = FakeLLM([{"cases": [{"input": "x", "checks": [{"type": "contains", "value": "a"}]}]}, "not json"])
    proposals, errors = propose(TRACES, fake, batch_size=2)
    assert len(proposals) == 1 and len(errors) == 1 and "unusable" in errors[0]
    assert fake.calls[0]["schema"]["required"] == ["cases"]


def test_validate_rejects_unknown_checks_and_self_failures():
    props = [
        {"input": "Where is booking BK-1001?", "category": "lookup", "source_trace_ids": ["t1"],
         "checks": [{"type": "tool_called", "name": "lookup_booking"}, {"type": "contains", "value": "BK-1001"}]},
        {"input": "Where is booking BK-1001?", "source_trace_ids": ["t1"], "checks": [{"type": "vibes"}]},
        {"input": "Refund BK-3003 please", "source_trace_ids": ["t3"],
         "checks": [{"type": "tool_not_called", "name": "create_refund"}]},  # contradicts its good trace
        {"input": "no checks"},
    ]
    cases, rejected = validate_proposals(props, TRACES)
    assert [c.input for c in cases] == ["Where is booking BK-1001?"] and cases[0].status == "draft"
    assert len(rejected) == 3 and any("fails its own source trace" in r for r in rejected)


def test_normalize_and_dedup():
    assert normalize_input("Where is booking BK-1001?") == normalize_input("where is booking bk-2002")
    cases = [Case.from_dict({"id": f"x{i}", "input": q, "category": "Look Up",
                             "checks": [{"type": "contains", "value": "a"}] * (i + 1)})
             for i, q in enumerate(["Where is booking BK-1?", "where is booking BK-2", "Where is my booking BK-3 now?",
                                    "Cancel my rental for tomorrow", "Refund booking BK-9"])]
    out = dedup_and_trim(cases, per_cluster=1)
    assert len(out) == 4  # the two exact-normalized duplicates collapse
    assert out[0].id == "look-up-001"


def test_dedup_target_takes_one_per_cluster_first():
    cases = [Case.from_dict({"id": f"x{i}", "input": f"{['billing', 'delivery', 'weather'][i // 3]} question variant {'abc'[i % 3]}",
                             "checks": [{"type": "contains", "value": "a"}]}) for i in range(9)]
    out = dedup_and_trim(cases, threshold=0.5, per_cluster=3, target=3)
    assert len({c.input.split()[0] for c in out}) == 3


def test_generate_cases_end_to_end_with_fake():
    fake = FakeLLM([{"cases": [
        {"input": "Where is booking BK-1001?", "category": "lookup", "source_trace_ids": ["t1"],
         "checks": [{"type": "tool_called", "name": "lookup_booking"}]},
        {"input": "Tell me a joke", "category": "out_of_scope", "source_trace_ids": ["t4"],
         "checks": [{"type": "tool_not_called", "name": "create_refund"}], "rubric": "Politely declines."},
    ]}])
    cases, errors = generate_cases(TRACES, RedactingClient(fake), batch_size=10)
    assert errors == [] and [c.category for c in cases] == ["lookup", "out_of_scope"]


# --- grader and calibration ------------------------------------------------------------

def case(label=None, rubric="Declines politely."):
    return Case.from_dict({"id": "c", "input": "joke?", "rubric": rubric, "label": label})


def test_grader_parses_verdicts_and_errors():
    obs = Observation("I only help with bikes.", [{"name": "faq", "arguments": {"q": "x"}, "result": "r"}])
    g = LLMGrader(FakeLLM([{"verdict": "pass", "reason": "polite"}, "garbage", {"verdict": "maybe"}]))
    assert g(case(), obs)["verdict"] == "pass"
    assert g(case(), obs)["verdict"] == "error"
    assert g(case(), obs)["verdict"] == "error"
    prompt = build_prompt(case(), obs)
    assert "<rubric>\nDeclines politely.\n</rubric>" in prompt and 'faq({"q": "x"}) -> [OK] r' in prompt


def test_kappa_known_values():
    assert cohen_kappa([("pass", "pass"), ("fail", "fail")]) == 1.0
    # 20 items: 8 pass/pass, 2 pass/fail, 1 fail/pass, 9 fail/fail -> po 0.85, pe 0.5, kappa 0.7
    pairs = [("pass", "pass")] * 8 + [("pass", "fail")] * 2 + [("fail", "pass")] + [("fail", "fail")] * 9
    assert round(cohen_kappa(pairs), 4) == 0.7
    assert cohen_kappa([("pass", "pass")] * 3) == 1.0
    assert cohen_kappa([]) == 0.0


def test_score_and_calibrate():
    s = score(["pass", "fail", "fail"], ["pass", "error", "fail"])
    assert s["agreement"] == round(2 / 3, 4) and s["confusion"]["human_fail_grader_error"] == 1
    with pytest.raises(ValueError):
        score(["pass"], [])
    items = [(case("pass"), Observation("a", [])), (case("fail"), Observation("b", [])), (case(None), Observation("c", []))]
    fake = FakeLLM([{"verdict": "pass", "reason": "ok"}, {"verdict": "pass", "reason": "ok"}])
    res = calibrate(items, LLMGrader(fake))
    assert res["n"] == 2 and res["agreement"] == 0.5 and len(fake.calls) == 2
    assert any("aim for about 20" in w for w in res["warnings"])


# --- switch verdict ----------------------------------------------------------------------

CFG = {"gate": {"relative": {"max_pass_rate_drop_pp": 3.0, "max_newly_failing": 0}, "critical": {"tag": "critical"}}}


def run(passes, cost, lat=1000.0, crit_fail=False):
    recs = [RunRecord(f"c{i}", "core", i < passes, latency_ms=lat, cost_usd=cost,
                      failed_by=None if i < passes else "checks") for i in range(20)]
    recs.append(RunRecord("crit", "safety", not crit_fail, tags=["critical"], latency_ms=lat, cost_usd=cost,
                          failed_by="checks" if crit_fail else None))
    return recs


@pytest.mark.parametrize("cand, expected", [
    (run(18, 0.004), "switch"),                  # same quality, 60% cheaper
    (run(18, 0.0095), "wait"),                   # same quality, only 5% cheaper
    (run(18, 0.02), "stay"),                     # same quality, pricier
    (run(18, 0.0099, lat=500.0), "switch"),      # same cost, 50% faster
    (run(17, 0.004), "wait"),                    # one case lost: gap 4.8 pp, within wait_gap_pp
    (run(15, 0.004), "stay"),                    # gap too large
    (run(18, 0.004, crit_fail=True), "stay"),    # a critical case fails
])
def test_switch_verdicts(cand, expected):
    assert verdict(run(18, 0.01), cand, CFG)["verdict"] == expected
