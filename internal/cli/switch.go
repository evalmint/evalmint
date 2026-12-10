package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/evalmint/evalmint/internal/config"
	"github.com/evalmint/evalmint/internal/gate"
	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/run"
	"github.com/evalmint/evalmint/internal/schema"
	"github.com/evalmint/evalmint/internal/switchverdict"
	"github.com/evalmint/evalmint/internal/targets"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

type switchOpts struct {
	baseline, cases, config, calib, out, runsDir string
	candidates                                   stringList
	onlyApproved, grade                          bool
}

func parseSwitch(args []string, stderr io.Writer) (*switchOpts, error) {
	fs := newFlags("switch", "--baseline DIR (--candidate DIR ... | --cases FILE) [options]", stderr)
	o := &switchOpts{}
	fs.StringVar(&o.baseline, "baseline", "", "baseline run directory (required)")
	fs.Var(&o.candidates, "candidate", "candidate run directory (repeatable)")
	fs.StringVar(&o.cases, "cases", "", "cases.jsonl for running [[switch.candidates]] models directly")
	fs.StringVar(&o.config, "config", "evalmint.toml", "evalmint.toml")
	fs.StringVar(&o.calib, "calibration", "", "calibration.json; without it, grader-only failures are advisory")
	fs.StringVar(&o.out, "out", "switch.md", "where to write the markdown switch report")
	fs.StringVar(&o.runsDir, "runs-dir", "", "optional directory to save records for direct model runs")
	fs.BoolVar(&o.onlyApproved, "only-approved", false, "run only approved cases when running model candidates")
	fs.BoolVar(&o.grade, "grade", false, "run the LLM grader on rubric cases for direct model runs")
	pos, err := parse(fs, args)
	if err != nil {
		return nil, err
	}
	switch {
	case len(pos) > 0:
		return nil, usageErr(fs, "unexpected arguments: %v", pos)
	case o.baseline == "":
		return nil, usageErr(fs, "--baseline is required")
	case len(o.candidates) == 0 && o.cases == "":
		return nil, usageErr(fs, "give at least one --candidate DIR or --cases FILE with [[switch.candidates]]")
	}
	return o, nil
}

// buildLLMClient builds an OpenAI-compatible or Anthropic client wrapped in RedactingClient.
func buildLLMClient(section, provider, baseURL, model, apiKeyEnv string, inPrice, outPrice float64, maxUSD *float64) (*llm.RedactingClient, error) {
	key := ""
	if apiKeyEnv != "" {
		key = os.Getenv(apiKeyEnv)
	}
	var inner llm.Client
	if provider == "anthropic" {
		if model == "" {
			return nil, fmt.Errorf("%s model is required", section)
		}
		a := llm.NewAnthropic(baseURL, model, key)
		a.InPricePer1K, a.OutPricePer1K = inPrice, outPrice
		inner = a
	} else {
		if baseURL == "" || model == "" {
			return nil, fmt.Errorf("%s base_url and model are required", section)
		}
		oa := llm.NewOpenAI(baseURL, model, key)
		oa.InPricePer1K, oa.OutPricePer1K = inPrice, outPrice
		inner = oa
	}
	client := llm.NewRedacting(inner)
	if maxUSD != nil {
		client.MaxUSD = *maxUSD
	}
	return client, nil
}

func evaluateDirCandidates(dirs []string, base []*schema.RunRecord, cfg *config.Config, calib *gate.Calibration) ([]switchverdict.CandidateResult, error) {
	var results []switchverdict.CandidateResult
	for _, dir := range dirs {
		cand, err := run.Load(dir)
		if err != nil {
			return nil, err
		}
		results = append(results, switchverdict.EvaluateCandidate(filepath.Base(dir), base, cand, cfg, calib))
	}
	return results, nil
}

func runModelCandidate(ctx context.Context, sc config.SwitchCandidate, cases []*schema.Case, g run.Grader, onlyApproved bool, runsDir, casesPath string) (string, []*schema.RunRecord, error) {
	name := sc.Name
	if name == "" {
		name = sc.Model
	}
	client, err := buildLLMClient("[[switch.candidates]] "+name, sc.Provider, sc.BaseURL, sc.Model, sc.APIKeyEnv, sc.InPricePer1K, sc.OutPricePer1K, sc.MaxUSD)
	if err != nil {
		return "", nil, err
	}
	target := targets.NewModel(client, sc.System)
	records, err := run.Suite(ctx, cases, target, g, onlyApproved)
	if err != nil {
		return "", nil, err
	}
	if runsDir != "" {
		meta := run.Meta{Name: name, Target: target.Name(), CasesFile: casesPath, GitSHA: run.GitSHA(), EvalmintVersion: Version}
		if _, err := run.Write(filepath.Join(runsDir, name), records, meta); err != nil {
			return "", nil, err
		}
	}
	return name, records, nil
}

func evaluateModelCandidates(ctx context.Context, o *switchOpts, base []*schema.RunRecord, cfg *config.Config, calib *gate.Calibration) ([]switchverdict.CandidateResult, error) {
	if o.cases == "" {
		return nil, nil
	}
	if len(cfg.Switch.Candidates) == 0 {
		return nil, errors.New("--cases was given but no [[switch.candidates]] are configured")
	}
	cases, err := schema.LoadCases(o.cases)
	if err != nil {
		return nil, err
	}
	onlyApproved := o.onlyApproved || cfg.Run.OnlyApproved
	var g run.Grader
	if o.grade {
		if g, _, err = buildGrader(cfg.Grader); err != nil {
			return nil, err
		}
	}
	var results []switchverdict.CandidateResult
	for _, sc := range cfg.Switch.Candidates {
		name, records, err := runModelCandidate(ctx, sc, cases, g, onlyApproved, o.runsDir, o.cases)
		if err != nil {
			return nil, err
		}
		results = append(results, switchverdict.EvaluateCandidate(name, base, records, cfg, calib))
	}
	return results, nil
}

func cmdSwitch(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	o, err := parseSwitch(args, stderr)
	if err != nil {
		return 0, err
	}
	cfg, err := config.Load(o.config)
	if err != nil {
		return 0, err
	}
	base, err := run.Load(o.baseline)
	if err != nil {
		return 0, err
	}
	calib, err := loadCalibration(o.calib)
	if err != nil {
		return 0, err
	}
	results, err := evaluateDirCandidates(o.candidates, base, cfg, calib)
	if err != nil {
		return 0, err
	}
	modelResults, err := evaluateModelCandidates(ctx, o, base, cfg, calib)
	if err != nil {
		return 0, err
	}
	results = append(results, modelResults...)
	trust := gate.GraderTrusted(calib, cfg.Gate.Grader)
	baseSummary := run.Summarize(gate.Effective(base, trust))
	md := switchverdict.Render(filepath.Base(o.baseline), baseSummary, results)
	if err := publish(md, o.out, stdout); err != nil {
		return 0, err
	}
	return 0, nil
}
