package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/evalmint/evalmint/internal/calibrate"
	"github.com/evalmint/evalmint/internal/config"
	"github.com/evalmint/evalmint/internal/gate"
	"github.com/evalmint/evalmint/internal/grader"
	"github.com/evalmint/evalmint/internal/schema"
)

type calibrateOpts struct {
	cases, traces, runDir, out, config string
	llm                                llmOverrides
}

func parseCalibrate(args []string, stderr io.Writer) (*calibrateOpts, error) {
	fs := newFlags("calibrate", "--cases FILE (--traces FILE | --run DIR) [options]", stderr)
	o := &calibrateOpts{}
	fs.StringVar(&o.cases, "cases", "", "cases.jsonl with human-labelled rubric cases (required)")
	fs.StringVar(&o.traces, "traces", "", "traces.jsonl holding the outputs that were labelled")
	fs.StringVar(&o.runDir, "run", "", "run directory (records.jsonl) holding the outputs that were labelled")
	fs.StringVar(&o.out, "out", "calibration.json", "where to write calibration.json")
	fs.StringVar(&o.config, "config", "", "evalmint.toml (uses [grader] and [gate.grader])")
	addLLMFlags(fs, &o.llm)
	pos, err := parse(fs, args)
	if err != nil {
		return nil, err
	}
	fs.Visit(func(f *flag.Flag) { o.llm.maxUSDSet = o.llm.maxUSDSet || f.Name == "max-usd" })
	switch {
	case len(pos) > 0:
		return nil, usageErr(fs, "unexpected arguments: %v", pos)
	case o.cases == "":
		return nil, usageErr(fs, "--cases is required")
	case (o.traces == "") == (o.runDir == ""):
		return nil, usageErr(fs, "give exactly one of --traces and --run")
	}
	return o, nil
}

type calibrationReport struct {
	calibrate.Result
	Model string `json:"model,omitempty"`
}

func buildCalibrationItems(cases []*schema.Case, tracesPath, runDir string) ([]calibrate.Labelled, error) {
	lookup, err := buildObsLookup(tracesPath, runDir)
	if err != nil {
		return nil, err
	}
	var items []calibrate.Labelled
	for _, c := range cases {
		if c.Label == "" || c.Rubric == "" {
			continue
		}
		obs, ok := lookup(c)
		if !ok {
			return nil, fmt.Errorf("no output found for labelled case '%s'", c.ID)
		}
		items = append(items, calibrate.Labelled{Case: c, Obs: obs})
	}
	if len(items) == 0 {
		return nil, errors.New("no labelled rubric cases found; label rubric cases with `evalmint label` first")
	}
	return items, nil
}

func cmdCalibrate(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	o, err := parseCalibrate(args, stderr)
	if err != nil {
		return 0, err
	}
	cfg, err := config.Load(o.config)
	if err != nil {
		return 0, err
	}
	client, err := buildGraderClient(cfg.Grader, o.llm, "calibrate")
	if err != nil {
		return 0, err
	}
	cases, err := schema.LoadCases(o.cases)
	if err != nil {
		return 0, err
	}
	items, err := buildCalibrationItems(cases, o.traces, o.runDir)
	if err != nil {
		return 0, err
	}
	res, err := calibrate.Calibrate(ctx, items, grader.LLM{Client: client}.Grade)
	if err != nil {
		return 0, err
	}
	report := calibrationReport{Result: res, Model: client.Model()}
	if err := writeJSON(o.out, report); err != nil {
		return 0, err
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	trusted := gate.GraderTrusted(&gate.Calibration{Agreement: res.Agreement, Kappa: res.Kappa}, cfg.Gate.Grader)
	status := "not trusted (advisory)"
	if trusted {
		status = "trusted"
	}
	fmt.Fprintf(stdout, "calibrated %s on %d case(s): agreement %.1f%%, kappa %.4f (%s); $%.4f spent -> %s\n",
		client.Model(), res.N, res.Agreement*100, res.Kappa, status, client.SpentUSD, o.out)
	return 0, nil
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
