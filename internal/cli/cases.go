package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/run"
	"github.com/evalmint/evalmint/internal/schema"
	"github.com/evalmint/evalmint/internal/targets"
)

const casesUsage = `usage: evalmint cases <subcommand> [options]

subcommands:
  approve   mark draft cases as approved (by ID or --all)

Run "evalmint cases <subcommand> -h" for options.
`

func cmdCases(args []string, stdout, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		fmt.Fprint(stderr, casesUsage)
		return 0, errUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, casesUsage)
		return 0, nil
	case "approve":
		return cmdCasesApprove(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "evalmint cases: unknown subcommand %q\n\n%s", args[0], casesUsage)
		return 0, errUsage
	}
}

func cmdCasesApprove(args []string, stdout, stderr io.Writer) (int, error) {
	fs := newFlags("cases approve", "--cases FILE (--all | ID [ID ...]) [options]", stderr)
	casesPath := fs.String("cases", "", "cases.jsonl to update (required)")
	all := fs.Bool("all", false, "approve all draft cases")
	outPath := fs.String("out", "", "write updated cases to FILE (default: overwrite --cases)")
	ids, err := parse(fs, args)
	if err != nil {
		return 0, err
	}
	switch {
	case *casesPath == "":
		return 0, usageErr(fs, "--cases is required")
	case *all && len(ids) > 0:
		return 0, usageErr(fs, "give either --all or case IDs, not both")
	case !*all && len(ids) == 0:
		return 0, usageErr(fs, "give --all or at least one case ID")
	}
	cases, err := schema.LoadCases(*casesPath)
	if err != nil {
		return 0, err
	}
	approved, already, err := applyApprove(cases, *all, ids)
	if err != nil {
		return 0, err
	}
	dest := *outPath
	if dest == "" {
		dest = *casesPath
	}
	if _, err := schema.WriteJSONL(dest, cases); err != nil {
		return 0, err
	}
	fmt.Fprintf(stdout, "approved %d case(s) (%d already approved) -> %s\n", approved, already, dest)
	return 0, nil
}

func applyApprove(cases []*schema.Case, all bool, ids []string) (approved, already int, err error) {
	byID := map[string]*schema.Case{}
	for _, c := range cases {
		byID[c.ID] = c
	}
	if all {
		for _, c := range cases {
			if c.Status == "approved" {
				already++
			} else {
				c.Status = "approved"
				approved++
			}
		}
		return approved, already, nil
	}
	var missing []string
	for _, id := range ids {
		if _, ok := byID[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return 0, 0, fmt.Errorf("unknown case id(s): %s", strings.Join(missing, ", "))
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		c := byID[id]
		if c.Status == "approved" {
			already++
		} else {
			c.Status = "approved"
			approved++
		}
	}
	return approved, already, nil
}

type labelOpts struct {
	cases, out, traces, runDir string
	all, onlyRubric, approve   bool
}

func parseLabel(args []string, stderr io.Writer) (*labelOpts, error) {
	fs := newFlags("label", "--cases FILE [options]", stderr)
	o := &labelOpts{}
	fs.StringVar(&o.cases, "cases", "", "cases.jsonl to label (required)")
	fs.StringVar(&o.out, "out", "", "write updated cases to FILE (default: overwrite --cases)")
	fs.StringVar(&o.traces, "traces", "", "traces.jsonl to display recorded outputs alongside cases")
	fs.StringVar(&o.runDir, "run", "", "run directory (records.jsonl) to display agent outputs alongside cases")
	fs.BoolVar(&o.all, "all", false, "include cases that already have a label")
	fs.BoolVar(&o.onlyRubric, "only-rubric", false, "only label cases that have a rubric")
	fs.BoolVar(&o.approve, "approve", false, "also mark labelled cases as approved")
	pos, err := parse(fs, args)
	if err != nil {
		return nil, err
	}
	switch {
	case len(pos) > 0:
		return nil, usageErr(fs, "unexpected arguments: %v", pos)
	case o.cases == "":
		return nil, usageErr(fs, "--cases is required")
	case o.traces != "" && o.runDir != "":
		return nil, usageErr(fs, "give at most one of --traces and --run")
	}
	return o, nil
}

type obsLookup func(*schema.Case) (checks.Observation, bool)

func buildObsLookup(tracesPath, runDir string) (obsLookup, error) {
	if tracesPath != "" {
		traces, err := schema.LoadTraces(tracesPath)
		if err != nil {
			return nil, err
		}
		replay := targets.NewReplay(traces)
		return func(c *schema.Case) (checks.Observation, bool) {
			res := replay.Run(context.Background(), c) // replay is in-memory; it ignores ctx
			return res.Obs, res.Error == ""
		}, nil
	}
	if runDir != "" {
		recs, err := run.Load(runDir)
		if err != nil {
			return nil, err
		}
		byID := map[string]*schema.RunRecord{}
		for _, r := range recs {
			byID[r.CaseID] = r
		}
		return func(c *schema.Case) (checks.Observation, bool) {
			r, ok := byID[c.ID]
			if !ok {
				return checks.Observation{}, false
			}
			return checks.Observation{
				Output: r.Output, ToolCalls: r.ToolCalls, LatencyMs: r.LatencyMs, CostUSD: r.CostUSD,
			}, true
		}, nil
	}
	return func(c *schema.Case) (checks.Observation, bool) {
		if c.ReferenceOutput != "" {
			return checks.Observation{Output: c.ReferenceOutput}, true
		}
		return checks.Observation{}, false
	}, nil
}

func selectForLabel(cases []*schema.Case, all, onlyRubric bool) []*schema.Case {
	var out []*schema.Case
	for _, c := range cases {
		if !all && c.Label != "" {
			continue
		}
		if onlyRubric && c.Rubric == "" {
			continue
		}
		out = append(out, c)
	}
	return out
}

func cmdLabel(_ context.Context, args []string, io cmdIO) (int, error) {
	o, err := parseLabel(args, io.stderr)
	if err != nil {
		return 0, err
	}
	cases, err := schema.LoadCases(o.cases)
	if err != nil {
		return 0, err
	}
	lookup, err := buildObsLookup(o.traces, o.runDir)
	if err != nil {
		return 0, err
	}
	selected := selectForLabel(cases, o.all, o.onlyRubric)
	if len(selected) == 0 {
		fmt.Fprintln(io.stdout, "no cases to label")
		return 0, nil
	}
	stats, err := labelLoop(selected, lookup, o.approve, io)
	if err != nil {
		return 0, err
	}
	dest := o.out
	if dest == "" {
		dest = o.cases
	}
	if stats.changed > 0 || dest != o.cases {
		if _, err := schema.WriteJSONL(dest, cases); err != nil {
			return 0, err
		}
	}
	fmt.Fprintf(io.stdout, "labelled %d case(s) (%d skipped, %d cleared) -> %s\n",
		stats.labelled, stats.skipped, stats.cleared, dest)
	return 0, nil
}

type labelStats struct {
	labelled, skipped, cleared, changed int
}

func labelLoop(selected []*schema.Case, lookup obsLookup, approve bool, io cmdIO) (labelStats, error) {
	sc := bufio.NewScanner(io.stdin)
	var st labelStats
	for i, c := range selected {
		printCaseForLabel(i+1, len(selected), c, lookup, io.stdout)
		action, ok := readLabelAction(sc, io.stdout, io.stderr)
		if !ok || action == "quit" {
			break
		}
		applyLabelAction(c, action, approve, &st)
	}
	return st, sc.Err()
}

func printCaseForLabel(idx, total int, c *schema.Case, lookup obsLookup, stdout io.Writer) {
	cur := ""
	if c.Label != "" {
		cur = " label=" + c.Label
	}
	fmt.Fprintf(stdout, "\n[%d/%d] %s (%s) [%s%s]\n", idx, total, c.ID, c.Category, c.Status, cur)
	fmt.Fprintf(stdout, "Input:  %s\n", c.Input)
	if obs, ok := lookup(c); ok {
		fmt.Fprintf(stdout, "Output: %s\n", obs.Output)
		if len(obs.ToolCalls) > 0 {
			names := make([]string, len(obs.ToolCalls))
			for i, tc := range obs.ToolCalls {
				names[i] = tc.Name
			}
			fmt.Fprintf(stdout, "Tools:  %s\n", strings.Join(names, ", "))
		}
	}
	if c.Rubric != "" {
		fmt.Fprintf(stdout, "Rubric: %s\n", c.Rubric)
	}
}

func readLabelAction(sc *bufio.Scanner, stdout, stderr io.Writer) (string, bool) {
	for {
		fmt.Fprint(stdout, "Label [p(ass)/f(ail)/s(kip)/c(lear)/q(uit)]: ")
		if !sc.Scan() {
			return "", false
		}
		switch strings.ToLower(strings.TrimSpace(sc.Text())) {
		case "p", "pass":
			return "pass", true
		case "f", "fail":
			return "fail", true
		case "s", "skip", "":
			return "skip", true
		case "c", "clear":
			return "clear", true
		case "q", "quit":
			return "quit", true
		default:
			fmt.Fprintln(stderr, "  enter p (pass), f (fail), s (skip), c (clear), or q (quit)")
		}
	}
}

func applyLabelAction(c *schema.Case, action string, approve bool, st *labelStats) {
	switch action {
	case "pass", "fail":
		c.Label = action
		if approve {
			c.Status = "approved"
		}
		st.labelled++
		st.changed++
	case "clear":
		if c.Label != "" {
			c.Label = ""
			st.cleared++
			st.changed++
		}
	case "skip":
		st.skipped++
	}
}
