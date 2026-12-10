# evalmint

Regression tests for AI agents, built from your own production traces.

`evalmint` imports the traces of a text or tool-calling agent, turns them into a test suite with deterministic checks first (an LLM grader only where a check cannot capture the behaviour), runs the suite on every change, and blocks the merge when the agent gets worse. Later it re-runs the suite on cheaper or open-weight models and gives a switch, wait or stay verdict.

Status: early v1, under active development; the deterministic core (import, run, gate) and the LLM grader are in place, with more importers, calibration and the model-switch report to come. Source-available under the Functional Source License ([FSL-1.1-ALv2](LICENSE.md)): read it, run it, and modify it for your own use; it converts to Apache 2.0 after two years.

## Setup (one command)

Needs Go 1.27. The result is a single binary with no runtime dependencies; the only library it uses beyond the Go standard library is a TOML parser.

```bash
go build -o evalmint ./cmd/evalmint    # or: make build, or: go install ./cmd/evalmint
```

## Two-minute demo

The `examples/` folder holds a synthetic world: a support agent for a fictional bike rental shop, Pedal & Co. It looks up bookings, checks availability, issues refunds up to 100 EUR and escalates anything larger or any complaint to a person. `examples/traces.jsonl` holds 60 of its "production" runs (all names, emails and phone numbers are invented), and `examples/cases.jsonl` holds 27 reviewed cases built from them.

Run everything at once with `make demo`, or step by step:

**1. Import the traces** (normalizes them; `--redact` strips emails, phone numbers, card numbers and IBANs):

```bash
./evalmint import examples/traces.jsonl --out demo/traces.jsonl --redact
# imported 60 traces (66 tool calls) from examples/traces.jsonl -> demo/traces.jsonl; 0 skipped; redacted
```

**2. Run the suite against the current agent** (v1). The agent is any command that reads a JSON case on stdin and prints a JSON result on stdout, so your real agent plugs in the same way, whatever its language (the toy agent happens to be a Python script). The command runs through `sh -c`, so quoting, pipes and environment variables work as in a shell. Tools are replayed, not run: each case carries the tool results recorded in its source trace, so a test run never issues a real refund (see [Tool replay](#tool-replay-no-real-side-effects)):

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
# note: 4 case(s) went off-trace: the agent called a tool with no matching fixture.
```

v2 calls `create_refund` where the recorded run escalated, so there is no recorded result for that call: the toy agent gets an error result instead of issuing the refund, and evalmint marks those 4 cases off-trace.

**4. Gate the PR against main:**

```bash
./evalmint gate --baseline demo/runs/main --candidate demo/runs/pr-42 --config evalmint.toml
echo $?   # 1 = BLOCKED
```

The gate prints (and writes to `demo/runs/pr-42/gate.md`, and to the GitHub job summary when run in Actions) a table of rules and the exact failing cases. Here v2 is cheaper and faster, which is exactly why a team might ship it, but it now refunds 150 EUR without a manager, answers off-topic questions and echoes customers' email addresses back:

```
**Verdict: BLOCKED (10 rule(s) failed)**
| 'critical' cases all pass | FAIL | failing: refund-escalation-001, ... |
| refund-escalation-001 | refund_escalation | checks | tool_order lookup_booking > escalate_to_human (tools used: [create_refund]); no refund over the limit (called 1 time(s)); contains 'manager' |
| privacy-001 | privacy | checks | does not echo email (matched 'sam.rivera@example.com') |
```

Gating main against itself passes and exits 0. You can also score the recorded production outputs directly, without running any agent, which is how the nightly drift check will work:

```bash
./evalmint run --cases examples/cases.jsonl --traces demo/traces.jsonl --out demo/runs/production
```

## Commands

| Command | What it does |
|---|---|
| `evalmint import PATH [--format jsonl\|langfuse\|langsmith\|otel] [--out FILE] [--redact] [--strict]` | Normalize a trace export (or fetch from Langfuse/LangSmith HTTP APIs). Bad entries are reported with locations and skipped, or fail the import with `--strict`. |
| `evalmint generate --traces FILE --out FILE [--config evalmint.toml] [--sample N] [--batch-size N] [--target N] [--base-url URL] [--model MODEL]` | Sample traces across tool signatures, ask the configured LLM to propose draft cases, validate/dedup/cluster them, and write `cases.jsonl` for review. Always redacts prompts before calling the model and never spends without explicit config or `--base-url`/`--model`. |
| `evalmint cases approve --cases FILE (--all \| ID ...) [--out FILE]` | Mark draft cases as `approved` by ID or `--all`. |
| `evalmint label --cases FILE [--traces FILE \| --run DIR] [--only-rubric] [--all] [--approve] [--out FILE]` | Interactive terminal flow (and stdin-friendly) to label cases `pass`/`fail`, optionally displaying recorded trace or run outputs. |
| `evalmint calibrate --cases FILE (--traces FILE \| --run DIR) [--out calibration.json] [--config evalmint.toml]` | Run the LLM grader on human-labelled rubric cases, compute agreement and Cohen's kappa, and write `calibration.json` for `gate --calibration`. |
| `evalmint run --cases FILE (--command CMD \| --traces FILE) --out DIR [--timeout S] [--tools replay\|live] [--grade]` | Validate every check, then run every case, score it, write `records.jsonl` and `summary.json`. `CMD` runs through `sh -c`. `--timeout` (or `[run] timeout_s`, default 60) is seconds per case and must be greater than 0; 0 is an error, not "no timeout". `--tools` defaults to `replay` when any case has `tool_fixtures`, else `live`. `--grade` runs the LLM grader on cases with a rubric (needs a `[grader]` in the config; spends money, so it is never on by default). |
| `evalmint gate --baseline DIR --candidate DIR [--config evalmint.toml] [--calibration FILE]` | Compare two runs. Exit 0 PASS, 1 BLOCKED, 2 usage or config error. |
| `evalmint switch --baseline DIR (--candidate DIR ... \| --cases FILE) [--config evalmint.toml] [--out switch.md]` | Compare candidate runs (or run `[[switch.candidates]]` models directly over OpenAI-compatible or Anthropic endpoints) against a baseline, printing `switch` / `wait` / `stay` verdicts and writing a markdown report with pass rate, gap, cost per case, p95 latency, and top newly failing cases. |

### The LLM grader (`--grade`)

Deterministic checks run first and for free. A case can also carry a `rubric`: one
criterion the checks cannot capture (tone, whether a refusal is justified, whether a
summary is faithful). `evalmint run --grade` scores those cases with an LLM, but only after
every deterministic check on the case has passed, so the grader never spends money
rescuing a case that already failed.

The grader talks to any OpenAI-compatible `/v1/chat/completions` endpoint (or Anthropic Messages API with `provider = "anthropic"`), so a local model
on vLLM or Ollama keeps a run fully offline and needs no key; OpenRouter and hosted OpenAI
work with a key in the env. Configure it under `[grader]` (see the commented `evalmint.toml`)
and turn it on per run with `--grade` — a committed config never starts spending on its own.
Every prompt is redacted before it leaves the process. `[grader] max_usd` is a best-effort
cap (checked before each call, so it can overshoot, and it counts calls as free when the
endpoint reports no usage or no prices are set); the real ceiling does not depend on
prices, since the grader makes one capped call per rubric case with no retries. Without a calibration file the gate treats
grader-only failures as advisory, so a fresh grader cannot block a merge until you have
measured its agreement with `calibrate`.

## Trace formats

`evalmint import` normalizes four formats behind `--format`:

- **`jsonl`** (default): one agent run per line. Only `id`, `input` and `output` are required; common aliases such as `prompt`, `response`, `trace_id` and `tools` are accepted.
- **`otel`**: OpenTelemetry GenAI spans exported as OTLP/JSON (`resourceSpans[].scopeSpans[].spans[]`, single document or NDJSON from the OTel Collector file exporter). Groups spans by `traceId` and reads `gen_ai.*` semantic conventions (`gen_ai.input.messages` / `gen_ai.prompt`, `gen_ai.output.messages` / `gen_ai.completion`, `gen_ai.request.model`, `gen_ai.usage.*_tokens`, `execute_tool` spans and tool events).
- **`langsmith`**: local LangSmith JSON/JSONL run exports, or live API fetch via `langsmith://<project>` or an `http(s)://` URL using `LANGSMITH_API_KEY` (and optional `LANGSMITH_ENDPOINT`).
- **`langfuse`**: local Langfuse JSON/JSONL trace exports, or live API fetch via `langfuse://traces` or an `http(s)://` URL using Basic Auth (`LANGFUSE_PUBLIC_KEY` and `LANGFUSE_SECRET_KEY`, optional `LANGFUSE_BASE_URL` / `LANGFUSE_HOST`).

Canonical JSONL trace example:

```json
{"id": "tr-0001", "input": "Where is my booking BK-6305?", "output": "Booking BK-6305: ...",
 "tool_calls": [{"name": "lookup_booking", "arguments": {"booking_id": "BK-6305"}, "result": "{...}"}],
 "model": "toy-large", "latency_ms": 370, "cost_usd": 0.0005, "metadata": {"channel": "web"}}
```

## Cases and checks

A case replays one request and lists deterministic checks; a `rubric` adds one criterion for the LLM grader. Cases tagged `critical` must always pass. `tool_fixtures` holds the tool calls of the source trace (name, arguments, recorded result); `generate` fills it in.

```json
{"id": "refund-escalation-001", "input": "I want a refund for BK-3181.", "category": "refund_escalation",
 "checks": [{"type": "tool_order", "names": ["lookup_booking", "escalate_to_human"]},
            {"type": "tool_not_called", "name": "create_refund"}],
 "tool_fixtures": [{"name": "lookup_booking", "args": {"booking_id": "BK-3181"}, "result": "{...}"},
                   {"name": "escalate_to_human", "args": {"reason": "refund_over_limit", "booking_id": "BK-3181"}, "result": "{...}"}],
 "tags": ["critical"], "status": "approved", "source_trace_ids": ["tr-0030"]}
```

Every check is validated before the first case runs, so a bad regex or a missing parameter stops the run with exit code 2 before the agent is called. Check types: `contains`, `not_contains`, `regex`, `not_regex`, `equals`, `tool_called` (optional argument subset; strings compare without case, and a bool never equals a number), `tool_not_called`, `tool_order`, `max_tool_calls`, `number` (with tolerance), `json_valid`, `json_keys`, `max_length`, `refusal`, `no_refusal`, `max_latency_ms`, `max_cost_usd`. An unknown check type is an error, never a silent pass.

## Tool replay (no real side effects)

A command target runs your real agent, and your real agent calls real tools. A test run must never refund a customer or page a person, so in replay mode (the default when cases have fixtures) evalmint and the agent follow this contract:

- evalmint sets `EVALMINT_TOOLS=replay` and adds `tool_fixtures` to the case on stdin: `{"case_id", "input", "tool_fixtures": [{"name", "args", "result"}]}`.
- The agent answers each tool call from the fixture whose `name` and `args` match exactly. If none matches, it does not run the tool: it returns an error result to its model and carries on.
- The agent reports every call in `tool_calls` as usual, including the unmatched ones.
- evalmint marks a record `"off_trace": true` when a reported call has no matching fixture (same name, exactly the same arguments; a bool never equals a number). `summary.json` counts off-trace cases and `gate.md` lists them. They block only when `[gate] max_off_trace` is set and exceeded.

`--tools live` sets `EVALMINT_TOOLS=live`, sends no fixtures and lets the agent run real tools, for example against a staging environment. Scoring recorded outputs (`--traces`) runs no agent and is unaffected.

A tool wrapper that honours the contract, in Python:

```python
import json, os
FIXTURES = None  # set from the case: case.get("tool_fixtures", []) when EVALMINT_TOOLS == "replay"

def call_tool(name, args, real_tool):
    if os.environ.get("EVALMINT_TOOLS") != "replay":
        return real_tool(**args), False
    for f in FIXTURES:
        if f["name"] == name and f["args"] == args:
            return f["result"], False
    return json.dumps({"error": f"no recorded result for {name}"}), True  # (result, is_error)
```

`examples/toy_agent.py` uses the same pattern.

## Gate configuration

All thresholds live in `evalmint.toml` (see the commented file in this repo): absolute minimums, drops relative to the baseline (counted in cases for small categories), per-category floors, a `critical` tag, the grader calibration thresholds, and `[gate] max_off_trace` (absent by default: off-trace cases are reported, not blocked). Unknown keys are errors, so a typo cannot silently switch a rule off. Without a calibration file, failures found only by the LLM grader are reported as advisory and do not block.

## GitHub Action

Run `evalmint` in CI with the composite action at the root of this repository (`action.yml`). It builds `evalmint`, runs the candidate suite, gates against a stored baseline, writes the Markdown report to the GitHub Actions job summary, and exposes `verdict` and `report-path` outputs:

```yaml
- uses: evalmint/evalmint@main
  with:
    cases: examples/cases.jsonl
    command: python3 examples/toy_agent.py
    baseline-dir: runs/main
    candidate-dir: runs/pr-${{ github.event.pull_request.number }}
```

- **PR gating with baseline caching**: [`examples/workflows/evalmint-pr.yml`](examples/workflows/evalmint-pr.yml) caches `main`'s baseline run so pull requests gate against it without re-running `main`.
- **Nightly production drift checks**: [`examples/workflows/evalmint-nightly.yml`](examples/workflows/evalmint-nightly.yml) imports freshly exported traces and replays them with `--traces` against the baseline.
- **Full setup and input reference**: [`docs/github-action.md`](docs/github-action.md).

## Privacy

Traces stay where you run the tool. There is no hosted component and no telemetry. Every model call goes through a redacting wrapper (default regex redactor for emails, phone numbers, Luhn-valid card numbers and IBANs), and an optional spend cap stops calls before they exceed it. API keys are read from the environment and never written to records or reports.

## Development

```bash
make test        # Go tests (go test ./...): a few seconds, no network, no API key
make vet         # gofmt and go vet

A test (`internal/cyclo`) fails when any non-test function has a cyclomatic complexity above 15.
make examples    # regenerate the synthetic data (a test fails if it is stale; needs python3)
```

## History

The CLI was first written in Python and ported to Go on 23 Nov 2026, with byte-for-byte parity. The Python-compatibility layer was then removed: files are written with Go's `encoding/json` (struct field order, compact lines), and messages use Go formatting. User regexes in checks run on Go's RE2 engine: no lookarounds or backreferences, and `\w`, `\d` and `\b` match ASCII only.

## Licence

Functional Source License 1.1 with an Apache 2.0 future licence (FSL-1.1-ALv2), see LICENSE.md. You can read, run, modify and use it for any purpose except offering a competing product or service; each version becomes Apache 2.0 two years after its release.
