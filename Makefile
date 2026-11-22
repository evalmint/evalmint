.PHONY: setup test demo examples clean

setup:      ## create the local venv (about 8 MB)
	uv sync

test:       ## unit and end-to-end tests, no network, no key
	uv run pytest

examples:   ## regenerate the synthetic traces and cases
	uv run python examples/make_examples.py

demo:       ## import, run v1 and v2 of the toy agent, gate (v2 is blocked on purpose)
	rm -rf demo
	uv run regress import examples/traces.jsonl --out demo/traces.jsonl --redact
	uv run regress run --cases examples/cases.jsonl --command "python examples/toy_agent.py" --out demo/runs/main --config regress.toml
	AGENT_VERSION=v2 uv run regress run --cases examples/cases.jsonl --command "python examples/toy_agent.py" --out demo/runs/pr-42 --config regress.toml
	-uv run regress gate --baseline demo/runs/main --candidate demo/runs/pr-42 --config regress.toml

clean:
	rm -rf demo runs
