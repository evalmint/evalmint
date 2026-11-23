// Package cli is the evalmint command line.
//
//	evalmint import traces.jsonl --out data/traces.jsonl [--redact]
//	evalmint run --cases cases.jsonl --command "python my_agent.py" --out runs/pr
//	evalmint run --cases cases.jsonl --traces data/traces.jsonl --out runs/prod
//	evalmint gate --baseline runs/main --candidate runs/pr --config evalmint.toml
//
// Exit codes: 0 ok or PASS, 1 BLOCKED (gate) or import failure, 2 usage or config error.
package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/smartywak/evalmint/internal/config"
	"github.com/smartywak/evalmint/internal/gate"
	"github.com/smartywak/evalmint/internal/importers"
	"github.com/smartywak/evalmint/internal/redact"
	"github.com/smartywak/evalmint/internal/run"
	"github.com/smartywak/evalmint/internal/schema"
	"github.com/smartywak/evalmint/internal/targets"
)

// Version is the evalmint version.
const Version = "0.1.0"

const usage = `usage: evalmint <command> [options]

Regression tests for AI agents, built from production traces.

commands:
  import   normalize a trace export into traces.jsonl
  run      run a case suite against an agent and score it
  gate     compare a candidate run with a baseline; exit 1 if blocked

Run "evalmint <command> -h" for the options of a command.
`

// errUsage means the usage error was already printed.
var errUsage = errors.New("usage error")

type cmdFunc func(args []string, stdout, stderr io.Writer) (int, error)

var commands = map[string]cmdFunc{"import": cmdImport, "run": cmdRun, "gate": cmdGate}

// Main runs the CLI and returns the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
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
	code, err := cmd(args[1:], stdout, stderr)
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

func cmdImport(args []string, stdout, stderr io.Writer) (int, error) {
	fs := newFlags("import", "PATH [options]", stderr)
	format := fs.String("format", "jsonl", "trace format: one of jsonl")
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
	timeoutSet, onlyApproved                         bool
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

func cmdRun(args []string, stdout, stderr io.Writer) (int, error) {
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
	meta := run.Meta{CasesFile: o.cases, EvalmintVersion: Version}
	target, err := makeTarget(o, cfg, cases, &meta)
	if err != nil {
		return 0, err
	}
	records, err := run.Suite(cases, target, nil, o.onlyApproved || cfg.Run.OnlyApproved)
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
	printRun(s, o.out, cases, stdout, stderr)
	return 0, nil
}

func printRun(s *run.Summary, out string, cases []*schema.Case, stdout, stderr io.Writer) {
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
	rubrics := 0
	for _, c := range cases {
		if c.Rubric != "" {
			rubrics++
		}
	}
	if rubrics > 0 {
		fmt.Fprintf(stderr, "note: %d case(s) have a rubric; the LLM grader is not wired into the CLI yet, "+
			"so only their deterministic checks ran.\n", rubrics)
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

func cmdGate(args []string, stdout, stderr io.Writer) (int, error) {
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

// publish writes gate.md, prints it, and appends it to the GitHub job summary when set.
func publish(md, path string, stdout io.Writer) error {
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
