// Package targets decides how a case gets an agent output.
//
//   - Replay scores outputs already recorded in traces (nightly checks on production
//     traffic, or scoring the production baseline itself).
//   - Command runs the team's own agent through sh -c: one JSON object on stdin
//     ({"case_id", "input"}, plus "tool_fixtures" in replay mode), one JSON object on
//     stdout ({"output", "tool_calls", optional "latency_ms", "cost_usd"}).
//     Language-agnostic, and it exercises the real agent code.
//
// Tool modes for Command: in Replay mode evalmint sets EVALMINT_TOOLS=replay and sends
// the case's recorded tool calls as tool_fixtures. The agent answers each tool call from
// the fixture with the same name and exactly the same arguments, and never runs a real
// tool; a call with no fixture gets an error result and makes the case off-trace. In
// Live mode (EVALMINT_TOOLS=live) the agent runs its real tools.
//   - Model adapters for the switch comparison arrive later behind the same interface.
package targets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/evalmint/evalmint/internal/checks"
	"github.com/evalmint/evalmint/internal/schema"
)

// Result is a target's answer for one case. Error is empty on success. OffTrace is set
// in replay mode when the agent made a tool call with no matching fixture.
type Result struct {
	Obs      checks.Observation
	Error    string
	OffTrace bool
}

// ToolMode says whether a command agent replays tool fixtures or runs real tools.
type ToolMode string

// The tool modes.
const (
	ToolsReplay ToolMode = "replay"
	ToolsLive   ToolMode = "live"
)

// Target produces an observation for a case.
type Target interface {
	Name() string
	Run(ctx context.Context, c *schema.Case) Result
}

func failed(err string) Result {
	return Result{Obs: checks.Observation{ToolCalls: []schema.ToolCall{}}, Error: err}
}

// reply is what an agent prints on stdout.
type reply struct {
	Output    *string           `json:"output"`
	ToolCalls []schema.ToolCall `json:"tool_calls"`
	LatencyMs *float64          `json:"latency_ms"`
	CostUSD   *float64          `json:"cost_usd"`
}

// ObsFrom builds an observation from an agent's JSON reply. wallMs is used when the
// reply has no latency_ms.
func ObsFrom(stdout []byte, wallMs float64) (checks.Observation, error) {
	var r reply
	if err := json.Unmarshal(stdout, &r); err != nil {
		return checks.Observation{}, err
	}
	if r.Output == nil {
		return checks.Observation{}, errors.New("'output' must be a string")
	}
	if r.ToolCalls == nil {
		r.ToolCalls = []schema.ToolCall{}
	}
	for i, c := range r.ToolCalls {
		if c.Name == "" {
			return checks.Observation{}, fmt.Errorf("tool_calls[%d] has no name", i)
		}
	}
	if r.LatencyMs == nil {
		r.LatencyMs = &wallMs
	}
	return checks.Observation{Output: *r.Output, ToolCalls: r.ToolCalls, LatencyMs: r.LatencyMs, CostUSD: r.CostUSD}, nil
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
		k := strings.TrimSpace(t.Input)
		if _, ok := r.byInput[k]; !ok {
			r.byInput[k] = t
		}
	}
	return r
}

// Name is "replay".
func (r *Replay) Name() string { return "replay" }

// Run returns the recorded output for c.
func (r *Replay) Run(_ context.Context, c *schema.Case) Result {
	t := r.byInput[strings.TrimSpace(c.Input)]
	for _, id := range c.SourceTraceIDs {
		if tr, ok := r.byID[id]; ok {
			t = tr
			break
		}
	}
	if t == nil {
		return failed(fmt.Sprintf("no recorded trace for case '%s'", c.ID))
	}
	return Result{Obs: checks.Observation{Output: t.Output, ToolCalls: t.ToolCalls, LatencyMs: t.LatencyMs, CostUSD: t.CostUSD}}
}

// Command runs an agent command per case through sh -c.
type Command struct {
	Command string
	Timeout time.Duration
	Tools   ToolMode
	Env     []string
}

// NewCommand returns a command target. EVALMINT_TOOLS and extraEnv are added to the
// current environment.
func NewCommand(command string, timeout time.Duration, tools ToolMode, extraEnv map[string]string) (*Command, error) {
	if strings.TrimSpace(command) == "" {
		return nil, errors.New("empty command")
	}
	if timeout <= 0 {
		return nil, errors.New("timeout must be greater than 0")
	}
	if tools != ToolsReplay && tools != ToolsLive {
		return nil, fmt.Errorf("tool mode must be replay or live, got %q", tools)
	}
	env := append(os.Environ(), "EVALMINT_TOOLS="+string(tools))
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	return &Command{Command: command, Timeout: timeout, Tools: tools, Env: env}, nil
}

// payload is what the agent reads on stdin.
type payload struct {
	CaseID       string                `json:"case_id"`
	Input        string                `json:"input"`
	ToolFixtures *[]schema.ToolFixture `json:"tool_fixtures,omitempty"`
}

func (c *Command) payload(cs *schema.Case) ([]byte, error) {
	p := payload{CaseID: cs.ID, Input: cs.Input}
	if c.Tools == ToolsReplay {
		fixtures := cs.ToolFixtures
		if fixtures == nil {
			fixtures = []schema.ToolFixture{}
		}
		p.ToolFixtures = &fixtures
	}
	return schema.Marshal(p)
}

// Name is "command".
func (c *Command) Name() string { return "command" }

// Run sends the case on stdin and parses the reply on stdout.
func (c *Command) Run(ctx context.Context, cs *schema.Case) Result {
	payload, err := c.payload(cs)
	if err != nil {
		return failed(err.Error())
	}
	runCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "sh", "-c", c.Command)
	cmd.Env = c.Env
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	start := time.Now()
	err = cmd.Run()
	wallMs := float64(time.Since(start).Microseconds()) / 1000
	if runCtx.Err() == context.DeadlineExceeded {
		return failed(fmt.Sprintf("timed out after %v", c.Timeout))
	}
	if err != nil {
		return failed(fmt.Sprintf("agent command failed (%v): %s", err, tail(stderr.String(), 300)))
	}
	obs, err := ObsFrom(stdout.Bytes(), wallMs)
	if err != nil {
		return failed("agent printed invalid JSON: " + err.Error())
	}
	return Result{Obs: obs, OffTrace: c.Tools == ToolsReplay && schema.OffTrace(cs.ToolFixtures, obs.ToolCalls)}
}

func tail(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	return string(r[max(0, len(r)-n):])
}
