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
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/smartywak/evalmint/internal/config"
	"github.com/smartywak/evalmint/internal/gate"
	"github.com/smartywak/evalmint/internal/importers"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/redact"
	"github.com/smartywak/evalmint/internal/run"
	"github.com/smartywak/evalmint/internal/schema"
	"github.com/smartywak/evalmint/internal/targets"
)

// Version is the evalmint version, shared with the Python package.
const Version = "0.1.0"

const topUsage = "usage: evalmint [-h] [--version] {import,run,gate} ..."

var importCmd = command{
	prog: "evalmint import",
	options: []option{
		{name: "--format", metavar: "{" + strings.Join(importers.Names(), ",") + "}", def: "jsonl"},
		{name: "--out", metavar: "OUT", def: "data/traces.jsonl"},
		{name: "--redact", flag: true, help: "redact PII in the stored traces"},
		{name: "--strict", flag: true, help: "fail on any bad entry"},
		{name: "--config", metavar: "CONFIG"},
	},
	positionals: []string{"path"},
}

var runCmd = command{
	prog: "evalmint run",
	options: []option{
		{name: "--cases", metavar: "CASES", required: true},
		{name: "--command", metavar: "COMMAND", help: "agent command: JSON case on stdin, JSON result on stdout"},
		{name: "--traces", metavar: "TRACES", help: "score outputs already recorded in a traces.jsonl"},
		{name: "--out", metavar: "OUT", required: true, help: "run directory (records.jsonl, summary.json)"},
		{name: "--name", metavar: "NAME"},
		{name: "--config", metavar: "CONFIG"},
		{name: "--timeout", metavar: "TIMEOUT", isFloat: true},
		{name: "--only-approved", flag: true},
	},
	group: []string{"--command", "--traces"},
}

var gateCmd = command{
	prog: "evalmint gate",
	options: []option{
		{name: "--baseline", metavar: "BASELINE", required: true},
		{name: "--candidate", metavar: "CANDIDATE", required: true},
		{name: "--config", metavar: "CONFIG", def: "evalmint.toml"},
		{name: "--calibration", metavar: "CALIBRATION", help: "calibration.json; without it, grader-only failures are advisory"},
	},
}

// Main runs the CLI and returns the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "%s\nevalmint: error: the following arguments are required: command\n", topUsage)
		return 2
	}
	switch args[0] {
	case "-h", "--help":
		fmt.Fprintf(stdout, "%s\n\nRegression tests for AI agents, built from production traces.\n\npositional arguments:\n  {import,run,gate}\n    import           normalize a trace export into traces.jsonl\n    run              run a case suite against an agent and score it\n    gate             compare a candidate run with a baseline; exit 1 if blocked\n\noptions:\n  -h, --help         show this help message and exit\n  --version          show program's version number and exit\n", topUsage)
		return 0
	case "--version":
		fmt.Fprintf(stdout, "evalmint %s\n", Version)
		return 0
	}
	var cmd *command
	var fn func(*parsed, io.Writer, io.Writer) (int, error)
	switch args[0] {
	case "import":
		cmd, fn = &importCmd, cmdImport
	case "run":
		cmd, fn = &runCmd, cmdRun
	case "gate":
		cmd, fn = &gateCmd, cmdGate
	default:
		if strings.HasPrefix(args[0], "-") {
			fmt.Fprintf(stderr, "%s\nevalmint: error: the following arguments are required: command\n", topUsage)
		} else {
			fmt.Fprintf(stderr, "%s\nevalmint: error: argument command: invalid choice: %s (choose from import, run, gate)\n", topUsage, pyc.StrRepr(args[0]))
		}
		return 2
	}
	p, err := cmd.parse(args[1:])
	if err == errHelp {
		fmt.Fprint(stdout, cmd.help())
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	code, err := fn(p, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	return code
}

func cmdImport(a *parsed, stdout, stderr io.Writer) (int, error) {
	cfg := pyc.NewObject()
	if c := a.str("--config"); c != "" {
		var err error
		if cfg, err = config.Load(c); err != nil {
			return 0, err
		}
	}
	imp, err := importers.Get(a.str("--format"))
	if err != nil {
		return 0, err
	}
	path := a.pos[0]
	res, err := imp.Load(path)
	if err != nil {
		return 0, err
	}
	rcfg := cfg.Obj("redact")
	redacting := a.flags["--redact"] || pyc.Truthy(rcfg.GetOr("on_import", nil))
	if redacting {
		hook, _ := rcfg.GetOr("hook", nil).(string)
		r, err := redact.LoadHook(hook)
		if err != nil {
			return 0, err
		}
		for _, t := range res.Traces {
			redact.Trace(t, r)
		}
	}
	for i, e := range res.Errors {
		if i == 20 {
			break
		}
		fmt.Fprintf(stderr, "  skipped: %s\n", e)
	}
	if len(res.Errors) > 20 {
		fmt.Fprintf(stderr, "  ... and %d more\n", len(res.Errors)-20)
	}
	if a.flags["--strict"] && len(res.Errors) > 0 {
		fmt.Fprintf(stderr, "error: %d bad entries and --strict is set; nothing written\n", len(res.Errors))
		return 1, nil
	}
	if len(res.Traces) == 0 {
		fmt.Fprintln(stderr, "error: no valid traces found")
		return 1, nil
	}
	out := a.str("--out")
	n, err := schema.WriteJSONL(out, res.Traces)
	if err != nil {
		return 0, err
	}
	tools := 0
	for _, t := range res.Traces {
		tools += len(t.ToolCalls)
	}
	line := fmt.Sprintf("imported %d traces (%d tool calls) from %s -> %s; %d skipped", n, tools, path, out, len(res.Errors))
	if redacting {
		line += "; redacted"
	}
	fmt.Fprintln(stdout, line)
	return 0, nil
}

func cmdRun(a *parsed, stdout, stderr io.Writer) (int, error) {
	cfg := pyc.NewObject()
	if c := a.str("--config"); c != "" {
		var err error
		if cfg, err = config.Load(c); err != nil {
			return 0, err
		}
	}
	rcfg := cfg.Obj("run")
	casesFile := a.str("--cases")
	cases, err := schema.LoadCases(casesFile)
	if err != nil {
		return 0, err
	}
	var target targets.Target
	var desc string
	if tr := a.str("--traces"); tr != "" {
		traces, err := schema.LoadTraces(tr)
		if err != nil {
			return 0, err
		}
		target, desc = targets.NewReplay(traces), "replay:"+tr
	} else {
		v := rcfg.GetOr("timeout_s", 60.0)
		timeout, ok := pyc.Number(v)
		if !ok {
			return 0, fmt.Errorf("[run] timeout_s must be a number, got %s", pyc.Repr(v))
		}
		if a.set["--timeout"] {
			timeout, _ = strconv.ParseFloat(strings.TrimSpace(a.str("--timeout")), 64)
		}
		if !(timeout > 0) {
			return 0, errors.New("timeout must be greater than 0 seconds")
		}
		cmd, err := targets.NewCommand(a.str("--command"), timeout, nil)
		if err != nil {
			return 0, err
		}
		target, desc = cmd, "command:"+a.str("--command")
	}
	onlyApproved := a.flags["--only-approved"] || pyc.Truthy(rcfg.GetOr("only_approved", false))
	rubricOnly := 0
	for _, c := range cases {
		if c.HasRubric() {
			rubricOnly++
		}
	}
	records, err := run.Suite(cases, target, nil, onlyApproved)
	if err != nil {
		return 0, err
	}
	if len(records) == 0 {
		fmt.Fprintln(stderr, "error: no cases selected (are any cases approved?)")
		return 2, nil
	}
	out := a.str("--out")
	name := a.str("--name")
	if name == "" {
		name = pyc.PathName(out)
	}
	meta := pyc.NewObject("name", name, "target", desc, "cases_file", casesFile,
		"git_sha", run.GitSHA(), "evalmint_version", Version)
	s, err := run.Write(out, records, meta)
	if err != nil {
		return 0, err
	}
	line := fmt.Sprintf("%s: %d/%d passed (%s)", name, s.Passed, s.N, pyc.FmtPct(s.PassRate, 0))
	if s.Skipped > 0 {
		line += fmt.Sprintf(", %d skipped", s.Skipped)
	}
	line += fmt.Sprintf("; p95 %s ms -> %s", pyc.FmtF(pyc.F(s.P95), 0, false), out)
	fmt.Fprintln(stdout, line)
	for _, cat := range s.CategoryNames() {
		c := s.Categories[cat]
		fmt.Fprintf(stdout, "  %-20s %d/%d\n", cat, c.Passed, c.N)
	}
	if rubricOnly > 0 {
		fmt.Fprintf(stderr, "note: %d case(s) have a rubric; the LLM grader is not wired into the CLI yet, "+
			"so only their deterministic checks ran.\n", rubricOnly)
	}
	return 0, nil
}

func cmdGate(a *parsed, stdout, stderr io.Writer) (int, error) {
	cfg, err := config.Load(a.str("--config"))
	if err != nil {
		return 0, err
	}
	baseDir, candDir := a.str("--baseline"), a.str("--candidate")
	base, err := run.Load(baseDir)
	if err != nil {
		return 0, err
	}
	cand, err := run.Load(candDir)
	if err != nil {
		return 0, err
	}
	var calib *pyc.Object
	if c := a.str("--calibration"); c != "" {
		text, err := pyc.ReadText(c)
		if err != nil {
			return 0, err
		}
		v, err := pyc.Loads(text)
		if err != nil {
			return 0, err
		}
		o, ok := v.(*pyc.Object)
		if !ok {
			return 0, errors.New("calibration file must hold a JSON object")
		}
		calib = o
	}
	rules, notes, err := gate.Evaluate(base, cand, cfg, calib, nil)
	if err != nil {
		return 0, err
	}
	md := gate.Render(rules, notes, pyc.PathName(baseDir), pyc.PathName(candDir), cand)
	if err := pyc.WriteText(pyc.PathJoin(candDir, "gate.md"), md); err != nil {
		return 0, err
	}
	fmt.Fprintln(stdout, md)
	if f := os.Getenv("GITHUB_STEP_SUMMARY"); f != "" {
		fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return 0, &pyc.FileError{Err: err, Name: f}
		}
		_, werr := fh.WriteString(md + "\n")
		cerr := fh.Close()
		if werr != nil || cerr != nil {
			return 0, errors.Join(werr, cerr)
		}
	}
	if gate.Blocked(rules) {
		return 1, nil
	}
	return 0, nil
}
