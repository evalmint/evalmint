// Package cli is the evalmint command line.
//
//	evalmint import traces.jsonl --out data/traces.jsonl [--redact]
//	evalmint generate --traces data/traces.jsonl --out cases.jsonl --config evalmint.toml
//	evalmint cases approve --cases cases.jsonl --all
//	evalmint label --cases cases.jsonl --traces data/traces.jsonl
//	evalmint calibrate --cases cases.jsonl --traces data/traces.jsonl --config evalmint.toml
//	evalmint run --cases cases.jsonl --command "python my_agent.py" --out runs/pr
//	evalmint run --cases cases.jsonl --traces data/traces.jsonl --out runs/prod
//	evalmint gate --baseline runs/main --candidate runs/pr --config evalmint.toml
//	evalmint switch --baseline runs/main --candidate runs/qwen --out switch.md
//
// Exit codes: 0 ok or PASS, 1 BLOCKED (gate) or import/generate failure, 2 usage or config error.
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
	"strings"
	"time"

	"github.com/evalmint/evalmint/internal/config"
	"github.com/evalmint/evalmint/internal/gate"
	"github.com/evalmint/evalmint/internal/grader"
	"github.com/evalmint/evalmint/internal/importers"
	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/redact"
	"github.com/evalmint/evalmint/internal/run"
	"github.com/evalmint/evalmint/internal/schema"
	"github.com/evalmint/evalmint/internal/targets"
)

// Version is the evalmint version.
const Version = "0.1.0"

const usage = `usage: evalmint <command> [options]

Regression tests for AI agents, built from production traces.

commands:
  import     normalize a trace export into traces.jsonl
  generate   propose draft cases from traces with an LLM
  cases      manage cases (approve)
  label      label cases pass/fail interactively
  calibrate  measure LLM grader agreement against human labels
  run        run a case suite against an agent and score it
  gate       compare a candidate run with a baseline; exit 1 if blocked
  switch     compare candidate models against a baseline and write switch.md

Run "evalmint <command> -h" for the options of a command.
`

// errUsage means the usage error was already printed.
var errUsage = errors.New("usage error")

type cmdIO struct {
	stdin          io.Reader
	stdout, stderr io.Writer
}

type cmdFunc func(ctx context.Context, args []string, io cmdIO) (int, error)

var commands = map[string]cmdFunc{
	"import": func(ctx context.Context, a []string, io cmdIO) (int, error) {
		return cmdImport(ctx, a, io.stdout, io.stderr)
	},
	"generate": func(ctx context.Context, a []string, io cmdIO) (int, error) {
		return cmdGenerate(ctx, a, io.stdout, io.stderr)
	},
	"cases": func(_ context.Context, a []string, io cmdIO) (int, error) { return cmdCases(a, io.stdout, io.stderr) },
	"label": cmdLabel,
	"calibrate": func(ctx context.Context, a []string, io cmdIO) (int, error) {
		return cmdCalibrate(ctx, a, io.stdout, io.stderr)
	},
	"run": func(ctx context.Context, a []string, io cmdIO) (int, error) {
		return cmdRun(ctx, a, io.stdout, io.stderr)
	},
	"gate": func(ctx context.Context, a []string, io cmdIO) (int, error) {
		return cmdGate(ctx, a, io.stdout, io.stderr)
	},
	"switch": func(ctx context.Context, a []string, io cmdIO) (int, error) {
		return cmdSwitch(ctx, a, io.stdout, io.stderr)
	},
}

// Main runs the CLI with a background context and os.Stdin, returning the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	return MainContext(context.Background(), args, stdout, stderr)
}

// MainContext runs the CLI with ctx (reading os.Stdin) and returns the exit code.
func MainContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return MainWithInput(ctx, args, os.Stdin, stdout, stderr)
}

// MainWithInput runs the CLI with ctx and an explicit stdin reader (used by tests).
func MainWithInput(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "--version", "version":
		fmt.Fprintf(stdout, "evalmint %s\n", Version)
		return 0
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "evalmint: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	code, err := cmd(ctx, args[1:], cmdIO{stdin: stdin, stdout: stdout, stderr: stderr})
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	case err != nil:
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	return code
}

func newFlags(name, args string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("evalmint "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: evalmint %s %s\n\noptions:\n", name, args)
		fs.PrintDefaults()
	}
	return fs
}

// parse parses flags that may come before or after positional arguments. A flag error
// is printed by the flag package and returned as errUsage.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
			return nil, err
		} else if err != nil {
			return nil, errUsage
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
}

// usageErr prints a usage error the way the flag package does.
func usageErr(fs *flag.FlagSet, format string, a ...any) error {
	fmt.Fprintf(fs.Output(), format+"\n", a...)
	fs.Usage()
	return errUsage
}

func cmdImport(_ context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	fs := newFlags("import", "PATH [options]", stderr)
	format := fs.String("format", "jsonl", "trace format: one of "+strings.Join(importers.Names(), ", "))
	out := fs.String("out", "data/traces.jsonl", "where to write the normalized traces")
	redacting := fs.Bool("redact", false, "redact PII in the stored traces")
	strict := fs.Bool("strict", false, "fail on any bad entry")
	cfgPath := fs.String("config", "", "evalmint.toml")
	pos, err := parse(fs, args)
	if err != nil {
		return 0, err
	}
	if len(pos) != 1 {
		return 0, usageErr(fs, "import needs exactly one PATH, got %d", len(pos))
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return 0, err
	}
	imp, err := importers.Get(*format)
	if err != nil {
		return 0, err
	}
	res, err := imp.Load(pos[0])
	if err != nil {
		return 0, err
	}
	*redacting = *redacting || cfg.Redact.OnImport
	if *redacting {
		if err := redactAll(res.Traces, cfg.Redact.Hook); err != nil {
			return 0, err
		}
	}
	reportSkipped(res.Errors, stderr)
	if *strict && len(res.Errors) > 0 {
		fmt.Fprintf(stderr, "error: %d bad entries and --strict is set; nothing written\n", len(res.Errors))
		return 1, nil
	}
	if len(res.Traces) == 0 {
		fmt.Fprintln(stderr, "error: no valid traces found")
		return 1, nil
	}
	n, err := schema.WriteJSONL(*out, res.Traces)
	if err != nil {
		return 0, err
	}
	tools := 0
	for _, t := range res.Traces {
		tools += len(t.ToolCalls)
	}
	fmt.Fprintf(stdout, "imported %d traces (%d tool calls) from %s -> %s; %d skipped%s\n",
		n, tools, pos[0], *out, len(res.Errors), map[bool]string{true: "; redacted"}[*redacting])
	return 0, nil
}

func redactAll(traces []*schema.Trace, hook string) error {
	r, err := redact.LoadHook(hook)
	if err != nil {
		return err
	}
	for _, t := range traces {
		redact.Trace(t, r)
	}
	return nil
}

func reportSkipped(errs []string, stderr io.Writer) {
	for _, e := range errs[:min(20, len(errs))] {
		fmt.Fprintf(stderr, "  skipped: %s\n", e)
	}
	if len(errs) > 20 {
		fmt.Fprintf(stderr, "  ... and %d more\n", len(errs)-20)
	}
}

type runOpts struct {
	cases, command, traces, out, name, config, tools string
	timeout                                          float64
	timeoutSet, onlyApproved, grade                  bool
}

func parseRun(args []string, stderr io.Writer) (*runOpts, error) {
	fs := newFlags("run", "--cases FILE (--command CMD | --traces FILE) --out DIR [options]", stderr)
	o := &runOpts{}
	fs.StringVar(&o.cases, "cases", "", "cases.jsonl (required)")
	fs.StringVar(&o.command, "command", "", "agent command, run with sh -c: JSON case on stdin, JSON result on stdout")
	fs.StringVar(&o.traces, "traces", "", "score outputs already recorded in a traces.jsonl")
	fs.StringVar(&o.out, "out", "", "run directory for records.jsonl and summary.json (required)")
	fs.StringVar(&o.name, "name", "", "run name (default: the base name of --out)")
	fs.StringVar(&o.config, "config", "", "evalmint.toml")
	fs.Float64Var(&o.timeout, "timeout", 0, "seconds per case, greater than 0 (default: [run] timeout_s, or 60)")
	fs.BoolVar(&o.onlyApproved, "only-approved", false, "run only cases with status approved")
	fs.BoolVar(&o.grade, "grade", false, "run the LLM grader on cases with a rubric (needs a [grader] in the config; spends money)")
	fs.StringVar(&o.tools, "tools", "", "replay: agents answer tool calls from the cases' tool_fixtures; live: agents run real tools\n(default: replay when any case has fixtures, else live)")
	pos, err := parse(fs, args)
	if err != nil {
		return nil, err
	}
	fs.Visit(func(f *flag.Flag) { o.timeoutSet = o.timeoutSet || f.Name == "timeout" })
	switch {
	case len(pos) > 0:
		return nil, usageErr(fs, "unexpected arguments: %v", pos)
	case o.cases == "" || o.out == "":
		return nil, usageErr(fs, "--cases and --out are required")
	case (o.command == "") == (o.traces == ""):
		return nil, usageErr(fs, "give exactly one of --command and --traces")
	case o.tools != "" && o.tools != "replay" && o.tools != "live":
		return nil, usageErr(fs, "--tools must be replay or live, got %q", o.tools)
	}
	return o, nil
}

func timeout(o *runOpts, cfg *config.Config) (time.Duration, error) {
	t := 60.0
	if cfg.Run.TimeoutS != nil {
		t = *cfg.Run.TimeoutS
	}
	if o.timeoutSet {
		t = o.timeout
	}
	if !(t > 0) {
		return 0, errors.New("timeout must be greater than 0 seconds")
	}
	return time.Duration(t * float64(time.Second)), nil
}

// toolMode is --tools, or replay when any case has tool fixtures, else live.
func toolMode(o *runOpts, cases []*schema.Case) targets.ToolMode {
	if o.tools != "" {
		return targets.ToolMode(o.tools)
	}
	for _, c := range cases {
		if len(c.ToolFixtures) > 0 {
			return targets.ToolsReplay
		}
	}
	return targets.ToolsLive
}

func makeTarget(o *runOpts, cfg *config.Config, cases []*schema.Case, meta *run.Meta) (targets.Target, error) {
	if o.traces != "" {
		traces, err := schema.LoadTraces(o.traces)
		meta.Target = "replay:" + o.traces
		return targets.NewReplay(traces), err
	}
	t, err := timeout(o, cfg)
	if err != nil {
		return nil, err
	}
	meta.Target, meta.Tools = "command:"+o.command, string(toolMode(o, cases))
	return targets.NewCommand(o.command, t, targets.ToolMode(meta.Tools), nil)
}

func cmdRun(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	o, err := parseRun(args, stderr)
	if err != nil {
		return 0, err
	}
	cfg, err := config.Load(o.config)
	if err != nil {
		return 0, err
	}
	cases, err := schema.LoadCases(o.cases)
	if err != nil {
		return 0, err
	}
	onlyApproved := o.onlyApproved || cfg.Run.OnlyApproved
	rubrics := countRubrics(cases, onlyApproved)

	var g run.Grader
	var client *llm.RedactingClient
	if o.grade {
		if rubrics == 0 {
			return 0, errors.New("--grade was given but no case to run has a rubric")
		}
		if g, client, err = buildGrader(cfg.Grader); err != nil {
			return 0, err
		}
	}

	meta := run.Meta{CasesFile: o.cases, EvalmintVersion: Version}
	target, err := makeTarget(o, cfg, cases, &meta)
	if err != nil {
		return 0, err
	}
	records, err := run.Suite(ctx, cases, target, g, onlyApproved)
	if err != nil {
		return 0, err
	}
	if len(records) == 0 {
		fmt.Fprintln(stderr, "error: no cases selected (are any cases approved?)")
		return 2, nil
	}
	meta.Name, meta.GitSHA = o.name, run.GitSHA()
	if meta.Name == "" {
		meta.Name = filepath.Base(o.out)
	}
	s, err := run.Write(o.out, records, meta)
	if err != nil {
		return 0, err
	}
	printRun(s, o.out, records, rubrics, o.grade, client, stdout, stderr)
	return 0, nil
}

// countRubrics counts cases that will actually run (respecting --only-approved) and carry
// a rubric, so notes about grading match the set that ran.
func countRubrics(cases []*schema.Case, onlyApproved bool) int {
	n := 0
	for _, c := range cases {
		if onlyApproved && c.Status != "approved" {
			continue
		}
		if c.Rubric != "" {
			n++
		}
	}
	return n
}

// llmOverrides holds optional CLI overrides for the [grader] LLM client config.
type llmOverrides struct {
	baseURL, model, apiKeyEnv string
	maxUSD                    float64
	maxUSDSet                 bool
}

func addLLMFlags(fs *flag.FlagSet, o *llmOverrides) {
	fs.StringVar(&o.baseURL, "base-url", "", "OpenAI-compatible endpoint URL (overrides [grader] base_url)")
	fs.StringVar(&o.model, "model", "", "model name (overrides [grader] model)")
	fs.StringVar(&o.apiKeyEnv, "api-key-env", "", "env var holding the API key (overrides [grader] api_key_env)")
	fs.Float64Var(&o.maxUSD, "max-usd", 0, "best-effort spend cap in USD (overrides [grader] max_usd)")
}

func mergeLLMConfig(gc config.GraderClient, ov llmOverrides) (config.GraderClient, error) {
	if ov.baseURL != "" {
		gc.BaseURL = ov.baseURL
	}
	if ov.model != "" {
		gc.Model = ov.model
	}
	if ov.apiKeyEnv != "" {
		gc.APIKeyEnv = ov.apiKeyEnv
	}
	if ov.maxUSDSet {
		if !(ov.maxUSD > 0) {
			return gc, errors.New("--max-usd must be greater than 0")
		}
		v := ov.maxUSD
		gc.MaxUSD = &v
	}
	return gc, nil
}

// buildGraderClient builds a RedactingClient from [grader] config with optional CLI
// overrides, honoring the configured provider (openai or anthropic). PII is redacted
// before every call and spend stops at the cap.
func buildGraderClient(gc config.GraderClient, ov llmOverrides, caller string) (*llm.RedactingClient, error) {
	gc, err := mergeLLMConfig(gc, ov)
	if err != nil {
		return nil, err
	}
	if gc.Provider != "anthropic" && (gc.BaseURL == "" || gc.Model == "") {
		return nil, fmt.Errorf("%s needs [grader] base_url and model in the config (or --base-url and --model)", caller)
	}
	return buildLLMClient(caller, gc.Provider, gc.BaseURL, gc.Model, gc.APIKeyEnv, gc.InPricePer1K, gc.OutPricePer1K, gc.MaxUSD)
}

// buildGrader builds the LLM grader from [grader] config, wrapped in a RedactingClient so
// PII is redacted before every call and spend stops at the cap. The max_usd cap is
// best-effort: it is checked before each call, so the last call can overshoot, and an
// endpoint that reports no usage (or has no prices set) counts as free. The real ceiling
// does not depend on prices: one call per rubric case, no retries, each with a capped
// output, so the worst case is (rubric cases) bounded calls.
func buildGrader(gc config.GraderClient) (run.Grader, *llm.RedactingClient, error) {
	client, err := buildGraderClient(gc, llmOverrides{}, "--grade needs [grader]")
	if err != nil {
		return nil, nil, err
	}
	return grader.LLM{Client: client}.Grade, client, nil
}

func printRun(s *run.Summary, out string, records []*schema.RunRecord, rubrics int, graded bool,
	client *llm.RedactingClient, stdout, stderr io.Writer) {
	skipped := ""
	if s.Skipped > 0 {
		skipped = fmt.Sprintf(", %d skipped", s.Skipped)
	}
	fmt.Fprintf(stdout, "%s: %d/%d passed (%.0f%%)%s; p95 %.0f ms -> %s\n",
		s.Name, s.Passed, s.N, s.PassRate*100, skipped, s.Latency.P95, out)
	for _, cat := range s.CategoryNames() {
		c := s.Categories[cat]
		fmt.Fprintf(stdout, "  %-20s %d/%d\n", cat, c.Passed, c.N)
	}
	if s.OffTrace > 0 {
		fmt.Fprintf(stderr, "note: %d case(s) went off-trace: the agent called a tool with no matching fixture.\n", s.OffTrace)
	}
	if graded {
		n := 0
		for _, r := range records {
			if r.Grader != nil {
				n++
			}
		}
		fmt.Fprintf(stderr, "grader: %d case(s) graded with %s, $%.4f spent.\n", n, client.Model(), client.SpentUSD)
	} else if rubrics > 0 {
		fmt.Fprintf(stderr, "note: %d case(s) have a rubric; run again with --grade (and a [grader] config) "+
			"to score them with the LLM grader.\n", rubrics)
	}
}

func loadCalibration(path string) (*gate.Calibration, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &gate.Calibration{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func cmdGate(_ context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	fs := newFlags("gate", "--baseline DIR --candidate DIR [options]", stderr)
	baseDir := fs.String("baseline", "", "baseline run directory (required)")
	candDir := fs.String("candidate", "", "candidate run directory (required)")
	cfgPath := fs.String("config", "evalmint.toml", "evalmint.toml")
	calibPath := fs.String("calibration", "", "calibration.json; without it, grader-only failures are advisory")
	pos, err := parse(fs, args)
	if err != nil {
		return 0, err
	}
	if len(pos) > 0 || *baseDir == "" || *candDir == "" {
		return 0, usageErr(fs, "--baseline and --candidate are required, and nothing else")
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return 0, err
	}
	base, err := run.Load(*baseDir)
	if err != nil {
		return 0, err
	}
	cand, err := run.Load(*candDir)
	if err != nil {
		return 0, err
	}
	calib, err := loadCalibration(*calibPath)
	if err != nil {
		return 0, err
	}
	rules, notes := gate.Evaluate(base, cand, cfg.Gate, calib, nil)
	md := gate.Render(rules, notes, filepath.Base(*baseDir), filepath.Base(*candDir), cand)
	if err := publish(md, filepath.Join(*candDir, "gate.md"), stdout); err != nil {
		return 0, err
	}
	if gate.Blocked(rules) {
		return 1, nil
	}
	return 0, nil
}

// publish writes a markdown report (gate.md or switch.md), prints it, and appends it to
// the GitHub job summary when set.
func publish(md, path string, stdout io.Writer) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
		return err
	}
	fmt.Fprintln(stdout, md)
	f := os.Getenv("GITHUB_STEP_SUMMARY")
	if f == "" {
		return nil
	}
	fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := fh.WriteString(md + "\n")
	return errors.Join(werr, fh.Close())
}
