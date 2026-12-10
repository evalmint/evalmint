package targets

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/evalmint/evalmint/internal/schema"
)

func ptr[T any](v T) *T { return &v }

func TestObsFrom(t *testing.T) {
	// valid reply: output, tools, explicit latency/cost
	obs, err := ObsFrom([]byte(`{"output":"hi","tool_calls":[{"name":"t"}],"latency_ms":5,"cost_usd":0.1}`), 99)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Output != "hi" || len(obs.ToolCalls) != 1 || *obs.LatencyMs != 5 || *obs.CostUSD != 0.1 {
		t.Errorf("obs = %+v", obs)
	}
	// no latency_ms -> wall time is used
	obs, _ = ObsFrom([]byte(`{"output":"x"}`), 42)
	if *obs.LatencyMs != 42 || obs.ToolCalls == nil {
		t.Errorf("wall latency / nil tools: %+v", obs)
	}
	// errors
	for _, tc := range []struct{ in, want string }{
		{`{"tool_calls":[]}`, "'output' must be a string"},
		{`{"output":"x","tool_calls":[{"name":""}]}`, "tool_calls[0] has no name"},
		{`not json`, "invalid character"},
	} {
		if _, err := ObsFrom([]byte(tc.in), 0); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ObsFrom(%q) err = %v, want %q", tc.in, err, tc.want)
		}
	}
}

func TestReplay(t *testing.T) {
	traces := []*schema.Trace{
		{ID: "tr1", Input: "hello", Output: "world"},
		{ID: "tr2", Input: "other", Output: "second"},
	}
	r := NewReplay(traces)
	if r.Name() != "replay" {
		t.Errorf("name = %q", r.Name())
	}
	// match by input
	if got := r.Run(context.Background(), &schema.Case{ID: "c", Input: " hello "}); got.Obs.Output != "world" {
		t.Errorf("by input: %+v", got)
	}
	// source trace id wins over input
	if got := r.Run(context.Background(), &schema.Case{ID: "c", Input: "hello", SourceTraceIDs: []string{"tr2"}}); got.Obs.Output != "second" {
		t.Errorf("by id: %+v", got)
	}
	// no match -> error result
	if got := r.Run(context.Background(), &schema.Case{ID: "miss", Input: "nope"}); got.Error == "" {
		t.Error("expected a failed result for an unmatched case")
	}
}

func TestNewCommandValidates(t *testing.T) {
	if _, err := NewCommand("  ", time.Second, ToolsReplay, nil); err == nil {
		t.Error("empty command should error")
	}
	if _, err := NewCommand("echo", 0, ToolsReplay, nil); err == nil {
		t.Error("zero timeout should error")
	}
	if _, err := NewCommand("echo", -time.Second, ToolsReplay, nil); err == nil {
		t.Error("negative timeout should error")
	}
	if _, err := NewCommand("echo", time.Second, "bogus", nil); err == nil {
		t.Error("bad tool mode should error")
	}
	c, err := NewCommand("echo", time.Second, ToolsReplay, map[string]string{"FOO": "bar"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(c.Env, "EVALMINT_TOOLS=replay") || !slices.Contains(c.Env, "FOO=bar") {
		t.Errorf("env missing entries: %v", c.Env[len(c.Env)-3:])
	}
}

func TestCommandRun(t *testing.T) {
	ctx := context.Background()
	// a shell agent that echoes a fixed reply
	ct, _ := NewCommand(`cat >/dev/null; printf '%s' '{"output":"ok","tool_calls":[]}'`, 5*time.Second, ToolsLive, nil)
	if got := ct.Run(ctx, &schema.Case{ID: "c", Input: "x"}); got.Error != "" || got.Obs.Output != "ok" {
		t.Errorf("run: %+v", got)
	}
	// invalid JSON on stdout -> failed with a clear message
	bad, _ := NewCommand(`printf 'not json'`, 5*time.Second, ToolsLive, nil)
	if got := bad.Run(ctx, &schema.Case{ID: "c", Input: "x"}); !strings.Contains(got.Error, "invalid JSON") {
		t.Errorf("want invalid JSON error, got %+v", got)
	}
	// off-trace: replay mode, agent calls a tool with no fixture
	ot, _ := NewCommand(`cat >/dev/null; printf '%s' '{"output":"o","tool_calls":[{"name":"surprise"}]}'`, 5*time.Second, ToolsReplay, nil)
	got := ot.Run(ctx, &schema.Case{ID: "c", Input: "x", ToolFixtures: []schema.ToolFixture{}})
	if !got.OffTrace {
		t.Errorf("expected off-trace, got %+v", got)
	}
	// timeout
	slow, _ := NewCommand(`sleep 2`, 100*time.Millisecond, ToolsLive, nil)
	if got := slow.Run(ctx, &schema.Case{ID: "c", Input: "x"}); !strings.Contains(got.Error, "timed out") {
		t.Errorf("want timeout, got %+v", got)
	}
	// parent context cancellation
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if got := ct.Run(cctx, &schema.Case{ID: "c", Input: "x"}); got.Error == "" {
		t.Errorf("expected error for canceled context, got %+v", got)
	}
}
