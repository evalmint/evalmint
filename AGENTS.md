# AGENTS.md

Guidance for contributors — human or AI coding agents — working in this repository.

## What this is

`evalmint` turns an AI agent's production traces into a regression test suite. `import`
normalizes a trace export, `run` scores a case suite against an agent, and `gate` compares
a candidate run with a baseline and exits non-zero when the agent regresses. It is a single
static Go binary with no runtime services and no telemetry.

## Layout

- `cmd/evalmint/` — CLI entry point.
- `internal/` — the implementation packages:
  - `cli` — commands, flags and exit codes
  - `importers`, `schema` — reading traces and the data model
  - `checks` — deterministic checks (free, run first)
  - `grader`, `llm` — the optional LLM grader and its OpenAI-compatible client
  - `run`, `gate` — scoring a suite and comparing two runs
  - `redact`, `calibrate`, `generate`, `switchverdict`, `targets` — supporting packages
- `examples/` — synthetic traces, a case suite and a toy agent used by the demo and tests.
- `evalmint.toml` — the config (gate thresholds, grader, redaction). Unknown keys are errors.

## Build, test, lint

- `make build` — build the binary (Go 1.27, `CGO_ENABLED=0`).
- `make test` — unit and end-to-end tests. No network, no API key, no spend.
- `make vet` — `gofmt` check plus `go vet`. Keep both clean.
- `make demo` — `import → run (v1) → run (v2) → gate`; the candidate is blocked on purpose.

## Conventions

- **Standard library first.** The only dependency is a TOML parser. Add a dependency only
  if it is official and saves real code, and list it in `go.mod`.
- **Tests required.** Non-trivial logic ships with a test. Run one test suite at a time and
  avoid high `-parallel`/`-p` on shared machines.
- **Complexity cap.** A test fails when a function exceeds the cyclomatic cap
  (`internal/cyclo`). Refactor rather than raise it.
- **No secrets or personal data** in code, tests or fixtures. Fixtures use synthetic data
  and reserved `@example.*` addresses; redaction runs before any model call.
- **Determinism.** Checks key on trace content and recorded tool calls, never on hidden
  labels. The grader never rescues a case that already failed a deterministic check.

## Commits and pull requests

- Clear, imperative subject; the body explains the *why*.
- **No AI attribution trailers** — no `Co-Authored-By`, no tool signatures.
- Keep commits focused. Run `make test` and `make vet` before pushing.
- Do not commit build output (`/evalmint`), `demo/` or `runs/` (see `.gitignore`).

## License

This project is source-available under the Functional Source License
([FSL-1.1-ALv2](LICENSE.md)); it converts to Apache 2.0 two years after each release. By
contributing you agree your contributions are licensed under the same terms.
