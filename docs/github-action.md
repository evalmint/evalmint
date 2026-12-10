# GitHub Action

`evalmint` ships a composite GitHub Action (`action.yml`) that builds `evalmint`, runs your regression suite, gates the candidate run against a baseline, writes the gate report to the GitHub Actions job summary (`$GITHUB_STEP_SUMMARY`), and fails the check when the agent regresses.

## Quick start

```yaml
- name: Run evalmint gate
  id: evalmint
  uses: evalmint/evalmint@main
  with:
    cases: examples/cases.jsonl
    command: python3 examples/toy_agent.py
    config: evalmint.toml
    baseline-dir: runs/main
    candidate-dir: runs/pr-${{ github.event.pull_request.number }}
```

Pin to a release tag or commit SHA in production workflows.

## Inputs

| Input | Required | Default | Description |
|---|---|---|---|
| `cases` | Yes | — | Path to the cases JSONL file. |
| `command` | One of `command` or `traces` | `""` | Agent command executed via `sh -c` (JSON case on stdin, JSON result on stdout). |
| `traces` | One of `command` or `traces` | `""` | Path to recorded traces JSONL to score directly without running an agent. |
| `config` | No | `evalmint.toml` | Path to `evalmint.toml`. |
| `baseline-dir` | No | `""` | Baseline run directory (`records.jsonl` and `summary.json`). Omit to run the suite without gating (for example, when recording a baseline on `main`). |
| `candidate-dir` | No | `runs/candidate` | Directory where candidate run outputs (`records.jsonl`, `summary.json`, `gate.md`) are written. |
| `calibration` | No | `""` | Optional path to `calibration.json` for calibrated LLM grader gating. |
| `tools` | No | `""` | Tool execution mode: `replay` or `live`. Defaults to `evalmint`'s automatic selection. |
| `grade` | No | `"false"` | Set to `"true"` to pass `--grade` and run the LLM grader on cases with a rubric (requires `[grader]` in `config`). |
| `go-version` | No | `"1.27"` | Go version used to build `evalmint`. |

## Outputs

| Output | Description |
|---|---|
| `verdict` | Gate verdict: `PASS`, `BLOCKED`, `SKIPPED` (when `baseline-dir` is omitted), or `ERROR`. |
| `report-path` | Path to the generated `<candidate-dir>/gate.md` report, or empty when gating is skipped. |

## Baseline storage for PR gating

Running your agent twice on every pull request (once for `main` and once for the PR) wastes time and API budget. Instead, store `main`'s baseline run in GitHub Actions cache on push and restore it on pull requests:

1. **On push to `main`**: run `evalmint/evalmint` with `candidate-dir: runs/main` and no `baseline-dir`, then save `runs/main` with `actions/cache/save@v4` (keyed by `evalmint-baseline-${{ github.sha }}`) and upload it with `actions/upload-artifact@v4`.
2. **On pull request**: restore `runs/main` with `actions/cache/restore@v4` (keyed by `evalmint-baseline-${{ github.event.pull_request.base.sha }}` with `restore-keys: evalmint-baseline-`), then run `evalmint/evalmint` with `baseline-dir: runs/main`.

Because GitHub Actions allows pull requests to read caches created on the default branch, every PR gates against `main`'s latest run without re-running `main`.

See the complete workflow in [`examples/workflows/evalmint-pr.yml`](../examples/workflows/evalmint-pr.yml).

## Nightly production drift checks

To catch drift in production without re-invoking your agent, schedule a nightly workflow that:

1. Exports recent production traces and normalizes/redacts them with `evalmint import ... --redact`.
2. Restores `main`'s baseline run from cache.
3. Calls `evalmint/evalmint` with `traces: data/traces.jsonl` and `baseline-dir: runs/main`.

`evalmint run --traces` scores the recorded production outputs against your regression suite, and `evalmint gate` flags any regression in the job summary.

See the complete workflow in [`examples/workflows/evalmint-nightly.yml`](../examples/workflows/evalmint-nightly.yml).
