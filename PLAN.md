# Regression agent: v1 build plan

Written 2026-11-22. Local only: no remote, no publishing, no paid services.

Working names: product "regression agent", Python package `regression_agent`, CLI `regress`. The public name is an open decision (see the end).

## 1. What v1 does

A team that runs a text or tool-calling AI agent in production points `regress` at its traces. The tool:

1. Imports the traces into one normalized schema (JSONL first; OpenTelemetry GenAI spans, Langfuse and LangSmith exports behind the same interface).
2. Proposes 50 to 100 test cases from them: an LLM drafts cases, deterministic dedup and clustering trims them, the team reviews.
3. Scores every case with deterministic checks first. An LLM grader runs only on cases that carry a rubric and only after the deterministic checks pass.
4. Calibrates the grader against about 20 cases the team labels pass or fail (agreement and Cohen's kappa). An uncalibrated grader cannot block a merge.
5. Runs the suite in CI on every pull request and blocks regressions against a stored baseline, with thresholds in one config file.
6. Re-runs the suite weekly on cheaper or open-weight candidate models and prints a switch, wait or stay verdict per candidate.

The wedge against Braintrust, LangSmith and Catalyst Auto Evals: they host evals or apply fixed rubrics. This tool writes and maintains the customer's own suite and calibrates the grader to the customer's labels.

## 2. Architecture

CLI first. Everything the GitHub Action and the later web report do is a CLI command underneath.

```
traces (JSONL | OTel | Langfuse | LangSmith)
   |  importers/  (one Importer interface)        redact hook (PII) on import, optional
   v
traces.jsonl  (normalized Trace records, stays on the customer's machine or CI runner)
   |  generate.py  (LLM proposes cases)  ->  dedup + cluster (deterministic)  ->  human review
   v
cases.jsonl   (Case records: input, deterministic checks, optional rubric)
   |  run.py: target = recorded outputs | shell command | model adapter
   v
runs/<name>/records.jsonl + summary.json
   |  checks.py (deterministic, free)  ->  grader.py (LLM, only where a rubric exists)
   v
gate.py: candidate vs baseline + regress.toml thresholds  ->  gate.md, exit 0 PASS / 1 BLOCKED
switch.py: baseline model vs candidate models  ->  weekly switch / wait / stay report
```

Modules (all in `src/regression_agent/`):

| Module | Role | Status after day 1 |
|---|---|---|
| `schema.py` | `Trace`, `ToolCall`, `Case`, `CheckSpec`, `RunRecord` dataclasses, JSONL read and write | built |
| `importers/` | `Importer` protocol, registry, `jsonl` importer | jsonl built; otel, langfuse, langsmith in week 2 |
| `redact.py` | PII redaction hook (email, phone, card, IBAN patterns; pluggable callable) | built |
| `checks.py` | deterministic check registry and runner | built |
| `targets.py` | how a case gets an output: replay recorded traces, or a shell command speaking JSON on stdin and stdout | built |
| `run.py` | run cases against a target, score, write records and summary | built |
| `config.py` | load `regress.toml` | built |
| `gate.py` | regression gate | built |
| `llm.py` | `LLMClient` protocol, `FakeLLM`, `RedactingClient` wrapper | interface plus fake |
| `generate.py` | case proposal (LLM) plus deterministic dedup and clustering | interface plus dedup |
| `grader.py` | LLM grader with a JSON verdict | interface plus fake-backed tests |
| `calibrate.py` | agreement, Cohen's kappa, confusion matrix | built (pure math) |
| `switch.py` | switch, wait or stay verdict from two summaries | built (pure logic); model adapters week 3 |
| `cli.py` | `regress import`, `run`, `gate` (later `generate`, `label`, `calibrate`, `switch`) | three commands built |

Runtime dependencies on day 1: none outside the standard library (Python 3.11+, `tomllib`, `argparse`, `json`, `urllib`). Dev: `pytest`. The Anthropic SDK becomes an optional extra in week 2; the OpenAI-compatible adapter uses `urllib` so vLLM, Ollama and any compatible server work without another SDK. No torch, no transformers, no embeddings model: clustering is lexical (token sets, Jaccard) in v1.

Later, optional: a small static HTML report generated from `summary.json` and `gate.md` (no server). A hosted web app is out of scope for v1.

## 3. Data model

### Trace (one production agent run)

| Field | Type | Notes |
|---|---|---|
| `id` | str | required, unique per import |
| `input` | str | the user request that started the run (last user message for chats) |
| `output` | str | the agent's final reply |
| `messages` | list of `{role, content}` | optional full conversation |
| `tool_calls` | list of `ToolCall` | in call order |
| `model` | str or null | model that served the run |
| `timestamp` | str or null | ISO 8601 |
| `latency_ms`, `cost_usd`, `input_tokens`, `output_tokens` | number or null | when the source has them |
| `metadata` | dict | anything else (user tier, route, feature flag), kept but never required |
| `source` | str | importer name, for provenance |

`ToolCall`: `name`, `arguments` (dict), `result` (str or null), `error` (bool).

The JSONL importer accepts common aliases (`prompt`/`question` for `input`, `response`/`answer`/`completion` for `output`, `tools` for `tool_calls`, `args`/`input` for tool arguments) and reports bad lines with line numbers instead of failing the whole file (`--strict` makes any bad line fatal).

### Case (one test)

| Field | Type | Notes |
|---|---|---|
| `id` | str | stable, e.g. `refund-003` |
| `input` | str | the request replayed to the agent |
| `category` | str | cluster or behaviour family, used for per-category gate rules |
| `checks` | list of `{type, ...params}` | deterministic checks, all must pass |
| `rubric` | str or null | one criterion for the LLM grader; null means no grader |
| `reference_output` | str or null | a known-good reply, for the grader and for humans |
| `source_trace_ids` | list of str | provenance back to production |
| `tags` | list of str | `critical` cases must always pass |
| `status` | `draft` or `approved` | only approved cases run in CI |
| `label` | `pass`, `fail` or null | human label, used for grader calibration |

### RunRecord and summary

One record per case per run: case id, output, tool calls, each check result, grader verdict, passed, latency, cost, error. `summary.json` holds the pass rate overall and per category, latency p50 and p95, mean cost per case, and run metadata (target, model, git sha when present). The gate reads two run directories (summary plus records), so it can name the exact cases that went from pass to fail.

## 4. Trace importers

One protocol:

```python
class Importer(Protocol):
    name: str
    def load(self, path: Path) -> ImportResult: ...   # traces plus per-line errors
```

Order of work:

1. **JSONL** (day 1): one run per line, aliases as above.
2. **OpenTelemetry GenAI spans** (week 2): OTLP JSON export. Group spans by trace id; the root `invoke_agent` or `chat` span gives input and output (`gen_ai.input.messages`, `gen_ai.output.messages`, or the older prompt and completion attributes); `execute_tool` child spans give tool calls (`gen_ai.tool.name`, arguments, result); usage from `gen_ai.usage.input_tokens` and `output_tokens`; model from `gen_ai.request.model`. The semantic conventions are still marked experimental, so the importer reads both the current and the older attribute names and is tested on fixtures built from the published spec.
3. **Langfuse export** (week 2): traces with observations; generations give model and usage, spans named after tools give tool calls.
4. **LangSmith export** (week 2): runs with `run_type` chain, llm and tool; the root run is the trace, tool child runs are tool calls.

Fixtures for 2 to 4 are written by hand from public documentation, never from a customer or employer export.

## 5. Case generation flow

1. **Sample.** Stratify traces by tool-call signature (the ordered set of tools used) and by error flag, so rare paths are not drowned by the common one. Cap at about 300 traces per proposal batch to bound cost.
2. **Redact.** Every trace passes the redaction hook before it reaches a model (enforced by `RedactingClient`, not by convention).
3. **Propose.** The LLM gets a batch of traces and a JSON schema and returns candidate cases: input, category, deterministic checks drawn from the trace (tools that must be called, numbers or IDs that must appear, format, refusal or no refusal), and a rubric only when no deterministic check can capture the behaviour.
4. **Validate.** Drop proposals whose checks reference unknown check types or fail against their own source trace when the trace was a good run (a case that the known-good production output fails is a broken case).
5. **Dedup and cluster (deterministic).** Normalize inputs (lowercase, collapse numbers and IDs to placeholders, strip punctuation), drop exact duplicates, then greedy Jaccard clustering on token sets (threshold 0.8 by default). Keep at most N cases per cluster, preferring cases with more deterministic checks. Target 50 to 100 cases.
6. **Review and label.** The team approves cases (`status: approved`) and labels about 20 of them pass or fail against the current agent's output. Labelling is a CLI flow in week 2 (`regress label`, one case at a time in the terminal, writes `label`); a small local HTML page is a stretch goal.

Cost guard: every LLM-backed command takes `--max-usd` (default 1.00) and stops before a call that would exceed it, using token counts times the configured price table.

## 6. Check types

Deterministic (built on day 1):

| Type | Params | Passes when |
|---|---|---|
| `contains` / `not_contains` | `value`, `case_sensitive` | substring present or absent in the output |
| `regex` / `not_regex` | `pattern` | pattern found or not found |
| `equals` | `value` | output equals value after trimming |
| `tool_called` | `name`, optional `args` (subset match) | some call to the tool matches |
| `tool_not_called` | `name` | no call to the tool |
| `tool_order` | `names` | the tools appear in this relative order |
| `max_tool_calls` | `max` | total calls at most `max` |
| `number` | `value`, `tol` | a number in the output is within `tol` |
| `json_valid` | none | output parses as JSON |
| `json_keys` | `keys` | output is a JSON object with these keys |
| `max_length` | `chars` | output at most this long |
| `refusal` / `no_refusal` | optional `patterns` | the output does or does not read as a refusal |
| `max_latency_ms` / `max_cost_usd` | `max` | when the target reports them |

LLM grader (week 2): a single-criterion rubric, verdict `pass` or `fail` with a one-sentence reason, structured JSON output. Prompt pattern reused from the public eval sample: grade one criterion only, partial means fail, tool results are ground truth. The grader never rescues a case that failed a deterministic check.

## 7. Grader calibration

- The team labels about 20 cases (aim for at least 6 of each label so kappa is meaningful).
- `regress calibrate` runs the grader on those cases and writes `calibration.json`: agreement, Cohen's kappa, confusion matrix, per-item disagreements with both reasons.
- Trust rule (config): agreement at least 0.85 and kappa at least 0.6. Below that, grader verdicts are reported but are advisory: the gate ignores grader-only failures and says so.
- Recalibrate when the grader model, the grader prompt or more than 20% of the rubric cases change. The gate can require a calibration no older than N days.

## 8. Regression gate

`regress.toml`, `[gate]` section (defaults ship in the example config):

```toml
[gate.absolute]
min_pass_rate = 0.80
max_p95_latency_ms = 30000
max_mean_cost_usd = 0.05

[gate.relative]                 # candidate vs baseline
max_pass_rate_drop_pp = 3.0
max_category_cases_lost = 1     # counts cases, not points: small categories make percentages jumpy
max_newly_failing = 2           # cases that passed in baseline and fail now
max_cost_increase_pct = 25.0
max_p95_latency_increase_pct = 25.0

[gate.floors]                   # per-category minimum pass rates
refusal = 1.0

[gate.critical]
tag = "critical"                # every case with this tag must pass

[gate.grader]
min_agreement = 0.85
min_kappa = 0.6
```

`regress gate --baseline runs/base --candidate runs/pr --config regress.toml` writes `gate.md` next to the candidate, prints it, appends it to `$GITHUB_STEP_SUMMARY` when that variable exists, and exits 0 for PASS or 1 for BLOCKED. A missing section disables its rules; an unknown key is an error, so a typo cannot silently switch a rule off.

GitHub Action (week 2): a composite `action.yml` that installs with `uv`, runs `regress run` against the PR and `regress gate` against the baseline committed on the default branch (`.regress/baseline/`). The baseline is refreshed only by an explicit, reviewed commit. Workflow pattern reused from the public eval sample: offline job always, model job only when the secret exists.

## 9. Model-switch comparison

- **Adapters** behind one interface, `ModelAdapter.complete(messages, tools) -> reply + tool calls + usage + latency`:
  - `anthropic`: Messages API through the official SDK (optional extra).
  - `openai_compatible`: `base_url`, `model`, optional key, chat completions with tools over `urllib`. Covers vLLM, Ollama, LM Studio, OpenRouter and hosted OpenAI-compatible APIs.
- **Replay harness.** For model comparison the tool needs to run the customer's agent with a different model. Two ways: (a) the customer's agent reads the model from an environment variable and runs as a `command` target (preferred, exercises the real agent code), or (b) a built-in single-agent loop with the customer's system prompt and tool schemas, where tool results come from the recorded trace when the same tool is called with the same arguments, and the case is marked "off-trace" otherwise. (a) is v1; (b) is week 3 if time allows.
- **Verdict** per candidate, computed by deterministic rules in `switch.py` from the baseline and candidate summaries:
  - **switch**: the candidate passes the same gate rules as a PR would (no critical failures, pass-rate drop within tolerance, no category loses more than the allowed cases) and is cheaper by at least `min_savings_pct` (default 20%) or faster by at least `min_speedup_pct`.
  - **wait**: within reach (pass-rate gap at most `wait_gap_pp`, default 5 points, and no critical failures) but not yet passing the gate, or passing without enough savings to justify the change.
  - **stay**: anything else.
- Weekly report: markdown with one row per candidate (pass rate, gap, cost per case, p95 latency, verdict, top newly failing cases). Scheduled by a GitHub Actions cron in the customer's repo, so traces and keys stay with the customer.

## 10. Privacy

- Customer traces stay on the customer's machine or CI runner. v1 has no hosted component and no telemetry.
- `redact.py` provides a default redactor (emails, phone numbers, payment card numbers with a Luhn check, IBANs) and accepts a custom callable from config (`redact.hook = "mypkg.module:function"`). The `RedactingClient` wrapper applies it to every prompt before any model call; tests assert that a fake client never receives an unredacted email.
- `regress import --redact` also redacts at rest, for teams that want the normalized file clean.
- API keys come from environment variables only, are never written to records or reports, and are never printed.

## 11. Build order (3 weeks at agent speed)

Engineering loop from `agent-run-company-os.md`: Claude Code implements on branches, Codex reviews (a different model), tests gate the merge, the founder merges. One test suite run at a time across all agents; pytest without xdist or at `-n 2` at most on this machine. Worktrees reuse the main `.venv`.

**Week 1: deterministic core (started 2026-11-22)**
- Day 1 (done): skeleton, trace and case schemas, JSONL importer, redaction, deterministic checks, run against replay and command targets, gate with TOML config, CLI `import`, `run`, `gate`, synthetic traces and a toy agent for the demo, LLM interfaces with a fake client, calibration math, switch verdict logic.
- Days 2 to 3: `regress generate` end to end against `FakeLLM` (sampling, prompt, schema validation, self-check against the source trace, dedup, clustering), `regress cases approve` and `regress label` (terminal flow).
- Days 4 to 5: grader with the Anthropic adapter, `regress calibrate`, the gate's grader trust rule wired to `calibration.json`. One real calibration run on the synthetic set, capped at USD 1.

**Week 2: importers and CI**
- OpenTelemetry GenAI, Langfuse and LangSmith importers with fixtures from public docs.
- Composite GitHub Action and an example workflow; tested locally with `act` only if it is light enough, otherwise by running the same commands in a shell.
- Nightly mode: `regress run --target replay` on freshly imported traffic, to catch drift in production without a code change.
- Codex review pass on everything from week 1.

**Week 3: model switch and polish**
- `openai_compatible` and `anthropic` model adapters; `regress switch` with a weekly markdown report.
- Static HTML report from summaries (optional).
- Docs: quick start against a team's own JSONL, check reference, config reference.
- Design-partner dry run: the founder runs the whole flow on a public agent dataset (or the public eval sample's traces) as a rehearsal of the 48-hour regression report.

## 12. Test strategy

- Unit tests per module: schema round trips and validation errors, importer aliases and bad-line reporting, each check type pass and fail, gate rules one by one on hand-built summaries, kappa against hand-computed values, switch verdict boundaries.
- End-to-end tests through the CLI on the synthetic data: import, run the toy agent v1 and v2 as command targets, gate passes v1 against itself and blocks v2.
- LLM-backed code is tested only through `FakeLLM` (scripted replies, records every prompt). No test reaches the network. A single opt-in smoke test (`REGRESS_LIVE=1`) may call a real model later, with a spend cap.
- Privacy tests: the fake client must never see unredacted PII.
- Fast: the full suite should stay under 10 seconds, no xdist needed.
- Later: the product evaluates itself. A small gold set of trace batches with known-good cases checks that `generate` keeps finding them as prompts change.

## 13. Out of scope for v1

- Hosted SaaS, accounts, billing, multi-tenant storage. (Pricing USD 299 and 999 a month comes later.)
- Voice agents (Coval, Cekura and Hamming own that).
- Embedding-based clustering, fine-tuned graders, pairwise preference grading.
- Live production monitoring and alerting beyond the nightly replay run.
- Automatic prompt or agent fixes.
- On-prem Helm install for regulated firms (the later "candidate 3" path).
- A web labelling UI (terminal labelling only; a local HTML page is a stretch goal).
- Importers beyond the four listed.

## 14. Decisions needed from the founder

1. Public product name and CLI name (`regress` is a placeholder and may clash on PyPI).
2. Licence: decided 22 Nov 2026, FSL-1.1-ALv2 (source-available, no competing use, converts to Apache 2.0 after two years). Paid hosted features later sit on top.
3. Default grader model and spend cap per run for design partners.
4. Whether the week 2 Codex review runs on this code (it sends source to OpenAI; the code is synthetic and clean-room, so the risk is low).
