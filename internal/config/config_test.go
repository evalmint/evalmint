package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseValid(t *testing.T) {
	c, err := Parse(`
[gate.absolute]
min_pass_rate = 0.8
[gate.floors]
refund = 1.0
[grader]
base_url = "http://localhost:11434/v1"
model = "qwen2.5"
api_key_env = "OPENAI_API_KEY"
max_usd = 2.0
input_price_per_1k = 0.001
[run]
only_approved = true
`)
	if err != nil {
		t.Fatal(err)
	}
	if c.Gate.Absolute.MinPassRate == nil || *c.Gate.Absolute.MinPassRate != 0.8 {
		t.Errorf("min_pass_rate = %v", c.Gate.Absolute.MinPassRate)
	}
	if c.Grader.BaseURL != "http://localhost:11434/v1" || c.Grader.Model != "qwen2.5" ||
		c.Grader.APIKeyEnv != "OPENAI_API_KEY" || c.Grader.MaxUSD == nil || *c.Grader.MaxUSD != 2.0 ||
		c.Grader.InPricePer1K != 0.001 {
		t.Errorf("grader = %+v", c.Grader)
	}
	if !c.Run.OnlyApproved {
		t.Error("only_approved not parsed")
	}
}

func TestParseRejectsUnknownKeys(t *testing.T) {
	cases := []struct{ toml, want string }{
		{"[nope]\nx = 1\n", "unknown section"},
		{"[gate]\nbogus = 1\n", "unknown section or key"},
		{"[run]\ntimeout_sec = 1\n", "unknown key"},
		{"[gate.floors]\nrefund = 1.5\n", "between 0 and 1"},
		{"[grader]\nmax_usd = 0\n", "max_usd must be greater than 0"},
		{"[grader]\ninput_price_per_1k = -1\n", "must not be negative"},
		{"[grader]\nprovider = \"bogus\"\n", "provider must be openai or anthropic"},
		{"[[switch.candidates]]\nprovider = \"bogus\"\n", "provider must be openai or anthropic"},
		{"[[switch.candidates]]\nmax_usd = 0\n", "max_usd must be greater than 0"},
	}
	for _, tc := range cases {
		_, err := Parse(tc.toml)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Parse(%q) err = %v, want %q", tc.toml, err, tc.want)
		}
	}
}

func TestLoad(t *testing.T) {
	// empty path -> empty config, no error
	if c, err := Load(""); err != nil || c == nil {
		t.Errorf("Load(\"\") = %v, %v", c, err)
	}
	// missing file -> clear error
	if _, err := Load(filepath.Join(t.TempDir(), "nope.toml")); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("Load(missing) err = %v", err)
	}
	// real file round-trips and the path is in the error on bad content
	p := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(p, []byte("[gate]\nbogus = 1\n"), 0o644)
	_, err := Load(p)
	if err == nil || !strings.Contains(err.Error(), p) {
		t.Errorf("Load(bad) err = %v, want path %q", err, p)
	}
	var cfgErr *Error
	if !errors.As(err, &cfgErr) || errors.Unwrap(err) == nil {
		t.Errorf("Load(bad) err = %v, want wrapped *Error", err)
	}
}
