// Package config loads evalmint.toml. Unknown keys are errors, so a typo cannot silently
// switch a gate rule off. A rule whose key is absent is off.
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

// Error is a configuration error.
type Error struct {
	Msg string
	Err error
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Err }

func errf(format string, a ...any) *Error {
	err := fmt.Errorf(format, a...)
	return &Error{Msg: err.Error(), Err: errors.Unwrap(err)}
}

// Absolute holds the [gate.absolute] limits on the candidate alone.
type Absolute struct {
	MinPassRate     *float64 `toml:"min_pass_rate"`
	MaxP95LatencyMs *float64 `toml:"max_p95_latency_ms"`
	MaxMeanCostUSD  *float64 `toml:"max_mean_cost_usd"`
}

// Relative holds the [gate.relative] limits, candidate against baseline.
type Relative struct {
	MaxPassRateDropPP        *float64 `toml:"max_pass_rate_drop_pp"`
	MaxCategoryCasesLost     *float64 `toml:"max_category_cases_lost"`
	MaxNewlyFailing          *float64 `toml:"max_newly_failing"`
	MaxCostIncreasePct       *float64 `toml:"max_cost_increase_pct"`
	MaxP95LatencyIncreasePct *float64 `toml:"max_p95_latency_increase_pct"`
}

// Grader holds the [gate.grader] calibration thresholds.
type Grader struct {
	MinAgreement *float64 `toml:"min_agreement"`
	MinKappa     *float64 `toml:"min_kappa"`
}

// Gate is the [gate] section.
type Gate struct {
	Absolute Absolute           `toml:"absolute"`
	Relative Relative           `toml:"relative"`
	Floors   map[string]float64 `toml:"floors"`
	Critical struct {
		Tag string `toml:"tag"`
	} `toml:"critical"`
	Grader Grader `toml:"grader"`
	// MaxOffTrace blocks when more candidate cases than this went off-trace (called a
	// tool with no matching fixture). Absent means report only.
	MaxOffTrace *float64 `toml:"max_off_trace"`
}

// GraderClient is the [grader] section: how to reach the LLM grader. It is used only when
// `evalmint run --grade` is given; committed config alone never starts spending.
type GraderClient struct {
	Provider      string   `toml:"provider"` // "openai" (default) or "anthropic"
	BaseURL       string   `toml:"base_url"`
	Model         string   `toml:"model"`
	APIKeyEnv     string   `toml:"api_key_env"`
	MaxUSD        *float64 `toml:"max_usd"`
	InPricePer1K  float64  `toml:"input_price_per_1k"`
	OutPricePer1K float64  `toml:"output_price_per_1k"`
}

// SwitchCandidate is a [[switch.candidates]] entry for running a model directly in
// `evalmint switch`.
type SwitchCandidate struct {
	Name          string   `toml:"name"`
	Provider      string   `toml:"provider"` // "openai" (default) or "anthropic"
	BaseURL       string   `toml:"base_url"`
	Model         string   `toml:"model"`
	APIKeyEnv     string   `toml:"api_key_env"`
	System        string   `toml:"system"`
	MaxUSD        *float64 `toml:"max_usd"`
	InPricePer1K  float64  `toml:"input_price_per_1k"`
	OutPricePer1K float64  `toml:"output_price_per_1k"`
}

// Switch is the [switch] section.
type Switch struct {
	MinSavingsPct *float64          `toml:"min_savings_pct"`
	MinSpeedupPct *float64          `toml:"min_speedup_pct"`
	WaitGapPP     *float64          `toml:"wait_gap_pp"`
	Candidates    []SwitchCandidate `toml:"candidates"`
}

// Config is the whole file.
type Config struct {
	Project map[string]any `toml:"project"`
	Gate    Gate           `toml:"gate"`
	Grader  GraderClient   `toml:"grader"`
	Redact  struct {
		Hook     string `toml:"hook"`
		OnImport bool   `toml:"on_import"`
	} `toml:"redact"`
	Switch Switch `toml:"switch"`
	Run    struct {
		TimeoutS     *float64 `toml:"timeout_s"`
		OnlyApproved bool     `toml:"only_approved"`
	} `toml:"run"`
}

// Parse decodes and validates TOML text.
func Parse(text string) (*Config, error) {
	c := &Config{}
	md, err := toml.Decode(text, c)
	if err != nil {
		return nil, &Error{Msg: err.Error(), Err: err}
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		return nil, unknown(keys[0])
	}
	for cat, v := range c.Gate.Floors {
		if v < 0 || v > 1 {
			return nil, errf("[gate.floors] %s must be a pass rate between 0 and 1", cat)
		}
	}
	if err := validateModelClient("[grader]", c.Grader.Provider, c.Grader.MaxUSD, c.Grader.InPricePer1K, c.Grader.OutPricePer1K); err != nil {
		return nil, err
	}
	for i, sc := range c.Switch.Candidates {
		sec := fmt.Sprintf("[[switch.candidates]][%d]", i)
		if err := validateModelClient(sec, sc.Provider, sc.MaxUSD, sc.InPricePer1K, sc.OutPricePer1K); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func validateModelClient(section, provider string, maxUSD *float64, inPrice, outPrice float64) error {
	if provider != "" && provider != "openai" && provider != "anthropic" {
		return errf("%s provider must be openai or anthropic, got %q", section, provider)
	}
	if maxUSD != nil && !(*maxUSD > 0) {
		return errf("%s max_usd must be greater than 0", section)
	}
	if inPrice < 0 || outPrice < 0 {
		return errf("%s prices must not be negative", section)
	}
	return nil
}

func unknown(k toml.Key) error {
	parent := strings.Join(k[:len(k)-1], ".")
	switch parent {
	case "":
		return errf("unknown section [%s]; known: gate, grader, project, redact, run, switch", k[0])
	case "gate":
		return errf("unknown section or key [%s]", k)
	}
	return errf("unknown key '%s' in [%s]", k[len(k)-1], parent)
}

// Load reads and validates a config file. An empty path means no config.
func Load(path string) (*Config, error) {
	if path == "" {
		return &Config{}, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errf("config file %s not found", path)
	}
	if err != nil {
		return nil, err
	}
	c, err := Parse(string(b))
	if err != nil {
		return nil, errf("%s: %w", path, err)
	}
	return c, nil
}
