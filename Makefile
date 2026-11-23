.PHONY: build test vet demo examples clean

build:       ## build the evalmint binary (Go 1.27, no cgo, one TOML dependency)
	CGO_ENABLED=0 go build -o evalmint ./cmd/evalmint

test:        ## Go unit and end-to-end tests, no network, no key
	go test ./...

vet:         ## formatting and static checks
	test -z "$$(gofmt -l cmd internal)" || (gofmt -l cmd internal; exit 1)
	go vet ./...

demo: build  ## import, run v1 and v2 of the toy agent, gate (v2 is blocked on purpose)
	rm -rf demo
	./evalmint import examples/traces.jsonl --out demo/traces.jsonl --redact
	./evalmint run --cases examples/cases.jsonl --command "python3 examples/toy_agent.py" --out demo/runs/main --config evalmint.toml
	AGENT_VERSION=v2 ./evalmint run --cases examples/cases.jsonl --command "python3 examples/toy_agent.py" --out demo/runs/pr-42 --config evalmint.toml
	-./evalmint gate --baseline demo/runs/main --candidate demo/runs/pr-42 --config evalmint.toml

examples:    ## regenerate the synthetic traces and cases (plain python3, standard library)
	python3 examples/make_examples.py

clean:
	rm -rf demo runs evalmint
