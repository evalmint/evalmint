package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/evalmint/evalmint/internal/config"
	"github.com/evalmint/evalmint/internal/generate"
	"github.com/evalmint/evalmint/internal/schema"
)

type generateOpts struct {
	traces, out, config       string
	sample, batchSize, target int
	llm                       llmOverrides
}

func parseGenerate(args []string, stderr io.Writer) (*generateOpts, error) {
	fs := newFlags("generate", "--traces FILE --out FILE [options]", stderr)
	o := &generateOpts{}
	fs.StringVar(&o.traces, "traces", "", "normalized traces.jsonl (required)")
	fs.StringVar(&o.out, "out", "", "where to write generated draft cases.jsonl (required)")
	fs.StringVar(&o.config, "config", "", "evalmint.toml (uses [grader] for the LLM endpoint)")
	fs.IntVar(&o.sample, "sample", generate.DefaultOptions.Sample, "max traces to sample across tool signatures")
	fs.IntVar(&o.batchSize, "batch-size", generate.DefaultOptions.BatchSize, "traces per LLM call")
	fs.IntVar(&o.target, "target", generate.DefaultOptions.Target, "max draft cases to keep after dedup and clustering")
	addLLMFlags(fs, &o.llm)
	pos, err := parse(fs, args)
	if err != nil {
		return nil, err
	}
	fs.Visit(func(f *flag.Flag) { o.llm.maxUSDSet = o.llm.maxUSDSet || f.Name == "max-usd" })
	switch {
	case len(pos) > 0:
		return nil, usageErr(fs, "unexpected arguments: %v", pos)
	case o.traces == "" || o.out == "":
		return nil, usageErr(fs, "--traces and --out are required")
	case o.sample <= 0 || o.batchSize <= 0 || o.target <= 0:
		return nil, usageErr(fs, "--sample, --batch-size and --target must be greater than 0")
	}
	return o, nil
}

func cmdGenerate(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	o, err := parseGenerate(args, stderr)
	if err != nil {
		return 0, err
	}
	cfg, err := config.Load(o.config)
	if err != nil {
		return 0, err
	}
	client, err := buildGraderClient(cfg.Grader, o.llm, "generate")
	if err != nil {
		return 0, err
	}
	traces, err := schema.LoadTraces(o.traces)
	if err != nil {
		return 0, err
	}
	if len(traces) == 0 {
		return 0, errors.New("no traces found in " + o.traces)
	}
	opts := generate.Options{Sample: o.sample, BatchSize: o.batchSize, Target: o.target}
	cases, rejected, err := generate.Cases(ctx, traces, client, opts)
	if err != nil {
		return 0, err
	}
	reportList("rejected", rejected, stderr)
	if len(cases) == 0 {
		fmt.Fprintln(stderr, "error: no valid cases generated")
		return 1, nil
	}
	n, err := schema.WriteJSONL(o.out, cases)
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(stdout, "generated %d draft case(s) from %d trace(s) -> %s; %d rejected; model %s, $%.4f spent\n",
		n, len(traces), o.out, len(rejected), client.Model(), client.SpentUSD)
	return 0, nil
}

func reportList(label string, items []string, stderr io.Writer) {
	for _, e := range items[:min(20, len(items))] {
		fmt.Fprintf(stderr, "  %s: %s\n", label, e)
	}
	if len(items) > 20 {
		fmt.Fprintf(stderr, "  ... and %d more\n", len(items)-20)
	}
}
