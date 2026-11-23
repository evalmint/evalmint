// Package targets decides how a case gets an agent output.
//
//   - Replay scores outputs already recorded in traces (nightly checks on production
//     traffic, or scoring the production baseline itself).
//   - Command runs the team's own agent as a subprocess: one JSON object on stdin
//     ({"case_id", "input"}), one JSON object on stdout ({"output", "tool_calls",
//     optional "latency_ms", "cost_usd", "model"}). Language-agnostic, and it exercises
//     the real agent code.
//   - Model adapters for the switch comparison arrive in week 3 behind the same interface.
package targets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/smartywak/evalmint/internal/checks"
	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/schema"
)

// Result is a target's answer for one case. Error is empty on success.
type Result struct {
	Obs   checks.Observation
	Error string
}

// Target produces an observation for a case.
type Target interface {
	Name() string
	Run(c *schema.Case) Result
}

func empty(err string) Result {
	return Result{Obs: checks.Observation{Output: "", ToolCalls: []any{}}, Error: err}
}

// ObsFrom builds an observation from an agent's JSON reply. fallbackLatency (wall time)
// is used only when the reply has no "latency_ms" key.
func ObsFrom(v any, fallbackLatency any) (checks.Observation, error) {
	d, ok := v.(*pyc.Object)
	if !ok {
		return checks.Observation{}, fmt.Errorf("'%s' object has no attribute 'get'", pyc.TypeName(v))
	}
	out, ok := d.GetOr("output", nil).(string)
	if !ok {
		return checks.Observation{}, errors.New("'output' must be a string")
	}
	callsV := d.GetOr("tool_calls", nil)
	if !pyc.Truthy(callsV) {
		callsV = []any{}
	}
	calls, ok := callsV.([]any)
	if !ok {
		return checks.Observation{}, errors.New("'tool_calls' must be a list")
	}
	lat := d.GetOr("latency_ms", fallbackLatency)
	cost := d.GetOr("cost_usd", nil)
	for _, f := range []struct {
		key string
		v   any
	}{{"latency_ms", lat}, {"cost_usd", cost}} {
		if f.v != nil && !pyc.IsNumber(f.v) {
			return checks.Observation{}, fmt.Errorf("'%s' must be a number", f.key)
		}
	}
	return checks.Observation{Output: out, ToolCalls: calls, LatencyMs: lat, CostUSD: cost}, nil
}

// Replay scores recorded traces: by source trace id first, then by identical input.
type Replay struct {
	byID    map[string]*schema.Trace
	byInput map[string]*schema.Trace
}

// NewReplay indexes traces.
func NewReplay(traces []*schema.Trace) *Replay {
	r := &Replay{byID: map[string]*schema.Trace{}, byInput: map[string]*schema.Trace{}}
	for _, t := range traces {
		r.byID[t.ID] = t
	}
	for _, t := range traces {
		k := pyc.Strip(t.Input)
		if _, ok := r.byInput[k]; !ok {
			r.byInput[k] = t
		}
	}
	return r
}

// Name is "replay".
func (r *Replay) Name() string { return "replay" }

// Run returns the recorded output for c.
func (r *Replay) Run(c *schema.Case) Result {
	var t *schema.Trace
	for _, id := range c.SourceTraceIDs {
		if s, ok := id.(string); ok {
			if tr, ok := r.byID[s]; ok {
				t = tr
				break
			}
		}
	}
	if t == nil {
		t = r.byInput[pyc.Strip(c.Input)]
	}
	if t == nil {
		return empty(fmt.Sprintf("no recorded trace for case '%s'", c.ID))
	}
	var lat, cost any
	if t.LatencyMs != nil {
		lat = *t.LatencyMs
	}
	if t.CostUSD != nil {
		cost = *t.CostUSD
	}
	return Result{Obs: checks.Observation{Output: t.Output, ToolCalls: t.ToolCallObjects(), LatencyMs: lat, CostUSD: cost}}
}

// Command runs an agent command per case.
type Command struct {
	Argv     []string
	Command  string
	TimeoutS float64
	Env      []string
}

// NewCommand splits command like shlex.split. extraEnv is added to the current environment.
func NewCommand(command string, timeoutS float64, extraEnv map[string]string) (*Command, error) {
	argv, err := pyc.ShlexSplit(command)
	if err != nil {
		return nil, err
	}
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	env := os.Environ()
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	return &Command{Argv: argv, Command: command, TimeoutS: timeoutS, Env: env}, nil
}

// Name is "command".
func (c *Command) Name() string { return "command" }

// Run sends the case on stdin and parses the reply on stdout.
func (c *Command) Run(cs *schema.Case) Result {
	payload := pyc.DumpsDefault(pyc.NewObject("case_id", cs.ID, "input", cs.Input))
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(c.TimeoutS*float64(time.Second)))
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.Env = c.Env
	cmd.Stdin = bytes.NewBufferString(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	start := time.Now()
	err := cmd.Run()
	wallMs := float64(time.Since(start).Nanoseconds()) / 1e6
	if ctx.Err() == context.DeadlineExceeded {
		return empty(fmt.Sprintf("timed out after %ss", pyc.FormatG(c.TimeoutS)))
	}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return empty("could not start agent command: " + pyc.OSError(err, c.Argv[0]))
		}
		code := exitErr.ExitCode()
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = -int(ws.Signal())
		}
		tail := pyc.Slice(pyc.Strip(normalizeNewlines(pyc.ValidUTF8(stderr.String()))), -300, 1<<30)
		return empty(fmt.Sprintf("exit code %d: %s", code, tail))
	}
	text := normalizeNewlines(pyc.ValidUTF8(stdout.String()))
	v, err := pyc.Loads(text)
	if err != nil {
		return empty("agent printed invalid JSON: " + err.Error())
	}
	obs, err := ObsFrom(v, wallMs)
	if err != nil {
		return empty("agent printed invalid JSON: " + err.Error())
	}
	return Result{Obs: obs}
}

func normalizeNewlines(s string) string {
	s = string(bytes.ReplaceAll([]byte(s), []byte("\r\n"), []byte("\n")))
	return string(bytes.ReplaceAll([]byte(s), []byte("\r"), []byte("\n")))
}
