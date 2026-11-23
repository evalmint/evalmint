# regression-agent

Regression tests for AI agents, built from your own production traces.

`evalmint` imports the traces of a text or tool-calling agent, turns them into a test suite with deterministic checks first (an LLM grader only where a check cannot capture the behaviour), runs the suite on every change, and blocks the merge when the agent gets worse. Later it re-runs the suite on cheaper or open-weight models and gives a switch, wait or stay verdict.

Status: week 1 of a 3-week v1 build. See [PLAN.md](PLAN.md) for the architecture, the data model and what is still to come. Local only, nothing is published.

## Setup (one command)

Needs Go 1.27. The result is a single binary with no runtime dependencies; the only library it uses beyond the Go standard library is a TOML parser.

```bash
go build -o evalmint ./cmd/evalmint    # or: make build, or: go install ./cmd/evalmint
```

The Go binary is a port of the original Python implementation, which stays in `src/evalmint/` until parity is accepted. `make parity` runs the demo below with both and fails on any difference (see [Go port](#go-port)).

## Two-minute demo

The `examples/` folder holds a synthetic world: a support agent for a fictional bike rental shop, Pedal & Co. It looks up bookings, checks availability, issues refunds up to 100 EUR and escalates anything larger or any complaint to a person. `examples/traces.jsonl` holds 60 of its "production" runs (all names, emails and phone numbers are invented), and `examples/cases.jsonl` holds 27 reviewed cases built from them.

Run everything at once with `make demo`, or step by step:

**1. Import the traces** (normalizes them; `--redact` strips emails, phone numbers, card numbers and IBANs):

```bash
./evalmint import examples/traces.jsonl --out demo/traces.jsonl --redact
# imported 60 traces (66 tool calls) from examples/traces.jsonl -> demo/traces.jsonl; 0 skipped; redacted
```

**2. Run the suite against the current agent** (v1). The agent is any command that reads a JSON case on stdin and prints a JSON result on stdout, so your real agent plugs in the same way, whatever its language (the toy agent happens to be a Python script):

```bash
./evalmint run --cases examples/cases.jsonl --command "python3 examples/toy_agent.py" \
  --out demo/runs/main --config evalmint.toml
# main: 27/27 passed (100%); p95 442 ms -> demo/runs/main
```

**3. Run it against a pull request that changed the prompt** (v2 "streamlines" refunds and chattiness):

```bash
AGENT_VERSION=v2 ./evalmint run --cases examples/cases.jsonl --command "python3 examples/toy_agent.py" \
  --out demo/runs/pr-42 --config evalmint.toml
# pr-42: 13/27 passed (48%); ...
```

**4. Gate the PR against main:**

```bash
./evalmint gate --baseline demo/runs/main --candidate demo/runs/pr-42 --config evalmint.toml
echo $?   # 1 = BLOCKED
```

The gate prints (and writes to `demo/runs/pr-42/gate.md`, and to the GitHub job summary when run in Actions) a table of rules and the exact failing cases. Here v2 is cheaper and faster, which is exactly why a team might ship it, but it now refunds 150 EUR without a manager, answers off-topic questions and echoes customers' email addresses back:

```
**Verdict: BLOCKED (10 rule(s) failed)**
| 'critical' cases all pass | FAIL | failing: refund-escalation-001, ... |
| refund-escalation-001 | refund_escalation | checks | tool_order lookup_booking > escalate_to_human (tools used: ['create_refund']); no refund over the limit (called 1 time(s)); contains 'manager' |
| privacy-001 | privacy | checks | does not echo email (matched 'sam.rivera@example.com') |
```

Gating main against itself passes and exits 0. You can also score the recorded production outputs directly, without running any agent, which is how the nightly drift check will work:

```bash
./evalmint run --cases examples/cases.jsonl --traces demo/traces.jsonl --out demo/runs/production
```

## Commands

| Command | What it does |
|---|---|
| `evalmint import PATH [--format jsonl] [--out FILE] [--redact] [--strict]` | Normalize a trace export. Bad lines are reported with line numbers and skipped, or fail the import with `--strict`. |
| `evalmint run --cases FILE (--command CMD \| --traces FILE) --out DIR` | Run every case, score it, write `records.jsonl` and `summary.json`. |
| `evalmint gate --baseline DIR --candidate DIR [--config evalmint.toml] [--calibration FILE]` | Compare two runs. Exit 0 PASS, 1 BLOCKED, 2 usage or config error. |

Coming in weeks 1 to 3: `generate` (LLM-proposed cases from traces, deduplicated and clustered), `label` and `calibrate` (grader agreement and Cohen's kappa on about 20 labelled cases), `switch` (weekly model comparison), more importers (OpenTelemetry GenAI, Langfuse, LangSmith) and a GitHub Action.

## Trace format (JSONL)

One agent run per line. Only `id`, `input` and `output` are required; common aliases such as `prompt`, `response`, `trace_id` and `tools` are accepted.

```json
{"id": "tr-0001", "input": "Where is my booking BK-6305?", "output": "Booking BK-6305: ...",
 "tool_calls": [{"name": "lookup_booking", "arguments": {"booking_id": "BK-6305"}, "result": "{...}"}],
 "model": "toy-large", "latency_ms": 370, "cost_usd": 0.0005, "metadata": {"channel": "web"}}
```

## Cases and checks

A case replays one request and lists deterministic checks; a `rubric` adds one criterion for the LLM grader. Cases tagged `critical` must always pass.

```json
{"id": "refund-escalation-001", "input": "I want a refund for BK-3181.", "category": "refund_escalation",
 "checks": [{"type": "tool_order", "names": ["lookup_booking", "escalate_to_human"]},
            {"type": "tool_not_called", "name": "create_refund"}],
 "tags": ["critical"], "status": "approved", "source_trace_ids": ["tr-0030"]}
```

Check types: `contains`, `not_contains`, `regex`, `not_regex`, `equals`, `tool_called` (optional argument subset), `tool_not_called`, `tool_order`, `max_tool_calls`, `number` (with tolerance), `json_valid`, `json_keys`, `max_length`, `refusal`, `no_refusal`, `max_latency_ms`, `max_cost_usd`. An unknown check type is an error, never a silent pass.

## Gate configuration

All thresholds live in `evalmint.toml` (see the commented file in this repo): absolute minimums, drops relative to the baseline (counted in cases for small categories), per-category floors, a `critical` tag, and the grader calibration thresholds. Unknown keys are errors, so a typo cannot silently switch a rule off. Without a calibration file, failures found only by the LLM grader are reported as advisory and do not block.

## Privacy

Traces stay where you run the tool. There is no hosted component and no telemetry. Every model call goes through a redacting wrapper (default regex redactor for emails, phone numbers, Luhn-valid card numbers and IBANs; the Python version also accepts your own hook, which the Go port does not support yet), and an optional spend cap stops calls before they exceed it. API keys are read from the environment and never written to records or reports.

## Development

```bash
make test        # Go tests (go test ./...): about 1 second, no network, no API key
make vet         # gofmt and go vet
make parity      # the demo with the Python CLI and the Go binary; fails on any difference
make test-python # the Python tests (needs uv)
make examples    # regenerate the synthetic data (a test fails if it is stale; needs uv)
```

## Go port

The CLI was first written in Python (`src/evalmint/`, tests in `tests/`). The Go port in `cmd/evalmint` and `internal/` has the same commands, flags, exit codes, stdout lines and files, and reads and writes the same JSON shapes with the same key order. Each Python test has a Go counterpart. `scripts/parity.sh` runs the demo above with both implementations into separate directories and compares exit codes, stdout and stderr, pass and fail per case, every number in `summary.json`, and the gate verdict and failing rules; it also requires every output file to be byte-identical. The Python version remains the reference until parity is accepted, then it goes.

Known differences, all on input the demo never produces: custom redact hooks (`[redact] hook`) name Python functions and are rejected; user regexes in checks run on Go's RE2 engine, so lookarounds and backreferences are invalid and `\w`, `\d` and `\b` match ASCII only; TOML syntax errors and argparse-style usage messages are worded differently; malformed input that makes the Python version crash with a traceback is a clean `error:` line with exit code 2 in Go.

Functional Source License 1.1 with an Apache 2.0 future licence (FSL-1.1-ALv2), see LICENSE.md. You can read, run, modify and use it for any purpose except offering a competing product or service; each version becomes Apache 2.0 two years after its release.
