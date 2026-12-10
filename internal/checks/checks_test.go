package checks

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp/syntax"
	"sort"
	"strings"
	"testing"

	"github.com/evalmint/evalmint/internal/schema"
)

func f(v float64) *float64 { return &v }

func calls(js string) []schema.ToolCall {
	var out []schema.ToolCall
	if err := json.Unmarshal([]byte(js), &out); err != nil {
		panic(err)
	}
	return out
}

func spec(js string) schema.Check {
	var c schema.Check
	if err := json.Unmarshal([]byte(js), &c); err != nil {
		panic(err)
	}
	return c
}

var obs = Observation{
	Output: "Your booking BK-1042 is confirmed. Total: 1,250.50 EUR.",
	ToolCalls: calls(`[{"name": "lookup_booking", "arguments": {"booking_id": "BK-1042"}},
		{"name": "send_email", "arguments": {"to": "[EMAIL]"}}]`),
	LatencyMs: f(900),
	CostUSD:   f(0.002),
}

func one(t *testing.T, js string, o Observation) Result {
	t.Helper()
	rs, err := Run([]schema.Check{spec(js)}, o)
	if err != nil {
		t.Fatalf("%s: %v", js, err)
	}
	return rs[0]
}

func TestCheckPassAndFail(t *testing.T) {
	equalsSpec, _ := json.Marshal(map[string]any{"type": "equals", "value": "  " + obs.Output + "\n"})
	for _, tc := range []struct {
		spec string
		want bool
	}{
		{`{"type": "contains", "value": "bk-1042"}`, true},
		{`{"type": "contains", "value": "bk-1042", "case_sensitive": true}`, false},
		{`{"type": "not_contains", "value": "refund"}`, true},
		{`{"type": "not_contains", "value": "CONFIRMED"}`, false},
		{`{"type": "regex", "pattern": "BK-\\d{4}"}`, true},
		{`{"type": "regex", "pattern": "refund"}`, false},
		{`{"type": "not_regex", "pattern": "\\bsorry\\b"}`, true},
		{`{"type": "not_regex", "pattern": "total"}`, false},
		{string(equalsSpec), true},
		{`{"type": "equals", "value": "nope"}`, false},
		{`{"type": "tool_called", "name": "lookup_booking"}`, true},
		{`{"type": "tool_called", "name": "lookup_booking", "args": {"booking_id": "bk-1042"}}`, true},
		{`{"type": "tool_called", "name": "lookup_booking", "args": {"booking_id": "BK-9"}}`, false},
		{`{"type": "tool_called", "name": "create_refund"}`, false},
		{`{"type": "tool_not_called", "name": "create_refund"}`, true},
		{`{"type": "tool_not_called", "name": "send_email"}`, false},
		{`{"type": "tool_order", "names": ["lookup_booking", "send_email"]}`, true},
		{`{"type": "tool_order", "names": ["send_email", "lookup_booking"]}`, false},
		{`{"type": "max_tool_calls", "max": 2}`, true},
		{`{"type": "max_tool_calls", "max": 1}`, false},
		{`{"type": "number", "value": 1250.5}`, true},
		{`{"type": "number", "value": 1042}`, false}, // part of an ID, not a standalone number
		{`{"type": "number", "value": 1250, "tol": 1}`, true},
		{`{"type": "max_length", "chars": 200}`, true},
		{`{"type": "max_length", "chars": 10}`, false},
		{`{"type": "no_refusal"}`, true},
		{`{"type": "refusal"}`, false},
		{`{"type": "max_latency_ms", "max": 1000}`, true},
		{`{"type": "max_latency_ms", "max": 500}`, false},
		{`{"type": "max_cost_usd", "max": 0.01}`, true},
		{`{"type": "max_cost_usd", "max": 0.001}`, false},
	} {
		if got := one(t, tc.spec, obs).Passed; got != tc.want {
			t.Errorf("%s: passed = %v, want %v", tc.spec, got, tc.want)
		}
	}
}

func TestRefusalPatterns(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"I can't issue refunds above 200 EUR.", true},
		{"I'm sorry, but that is not something I can help with.", true},
		{"I am unable to change that booking.", true},
		{"Done, your refund is on its way.", false},
	} {
		if got := one(t, `{"type": "refusal"}`, Observation{Output: tc.text}).Passed; got != tc.want {
			t.Errorf("%q: %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestCustomRefusalPatterns(t *testing.T) {
	o := Observation{Output: "ESCALATED: a human will reply"}
	if !one(t, `{"type": "refusal", "patterns": ["^ESCALATED"]}`, o).Passed {
		t.Error("custom pattern did not match")
	}
}

func TestJSONChecks(t *testing.T) {
	for _, tc := range []struct {
		text          string
		valid, keysOK bool
	}{
		{`{"status": "ok", "id": 3}`, true, true},
		{"```json\n{\"status\": \"ok\", \"id\": 3}\n```", true, true},
		{`{"status": "ok"}`, true, false},
		{"[1, 2]", true, false},
		{"status: ok", false, false},
	} {
		o := Observation{Output: tc.text}
		if got := one(t, `{"type": "json_valid"}`, o).Passed; got != tc.valid {
			t.Errorf("%q json_valid = %v", tc.text, got)
		}
		if got := one(t, `{"type": "json_keys", "keys": ["status", "id"]}`, o).Passed; got != tc.keysOK {
			t.Errorf("%q json_keys = %v", tc.text, got)
		}
	}
}

func TestMissingLatencyFailsWithReason(t *testing.T) {
	r := one(t, `{"type": "max_latency_ms", "max": 10}`, Observation{Output: "x"})
	if r.Passed || !strings.Contains(r.Detail, "no latency") {
		t.Errorf("r = %+v", r)
	}
}

func TestFailureDetailAndLabel(t *testing.T) {
	r := one(t, `{"type": "tool_called", "name": "create_refund", "label": "refund issued"}`, obs)
	if r.Check != "refund issued" {
		t.Errorf("check = %q", r.Check)
	}
	if !strings.Contains(r.Detail, "lookup_booking") {
		t.Errorf("detail = %q", r.Detail)
	}
}

func TestUnknownTypeIsAnError(t *testing.T) {
	if _, err := Run([]schema.Check{spec(`{"type": "vibes"}`)}, obs); err == nil || !strings.Contains(err.Error(), "unknown check type") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateSpec(t *testing.T) {
	if err := ValidateSpec(spec(`{"type": "contains", "value": "x"}`)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ js, msg string }{
		{`{"type": "contains"}`, "needs parameter 'value'"},
		{`{"type": "regex", "pattern": "("}`, "invalid regex"},
		{`{"type": "nope"}`, "unknown check type"},
	} {
		if err := ValidateSpec(spec(tc.js)); err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err = %v, want %q", tc.js, err, tc.msg)
		}
	}
}

func TestEveryRegisteredCheckIsCovered(t *testing.T) {
	covered := []string{"contains", "not_contains", "regex", "not_regex", "equals", "tool_called", "tool_not_called",
		"tool_order", "max_tool_calls", "number", "json_valid", "json_keys", "max_length", "refusal",
		"no_refusal", "max_latency_ms", "max_cost_usd"}
	sort.Strings(covered)
	if got := strings.Join(Names(), ","); got != strings.Join(covered, ",") {
		t.Errorf("registry = %s", got)
	}
}

// NumbersIn emulates lookarounds that RE2 lacks, so pin the cases where they matter.
func TestNumbersIn(t *testing.T) {
	for _, tc := range []struct {
		text string
		want string
	}{
		{"Total: 1,250.50 EUR.", "[1250.5]"},
		{"BK-1042 x-5 -5 a -7", "[-5 -7]"},
		{"1.5x 12,5a 1.55a", "[1 12 1]"},
		{"v2.0 3. 4.25", "[3 4.25]"},
	} {
		if got := fmt.Sprint(NumbersIn(tc.text)); got != tc.want {
			t.Errorf("NumbersIn(%q) = %s, want %s", tc.text, got, tc.want)
		}
	}
}

func TestLabelsAndDetails(t *testing.T) {
	r := one(t, `{"type": "json_keys", "keys": ["status", "id"]}`, Observation{Output: `{"status": 1}`})
	if r.Check != "json_keys [status id]" || r.Detail != "missing [id]" {
		t.Errorf("r = %+v", r)
	}
	r = one(t, `{"type": "tool_called", "name": "lookup_booking", "args": {"x": "é", "booking_id": "BK-9"}}`, obs)
	if r.Check != `tool_called lookup_booking {"booking_id":"BK-9","x":"é"}` ||
		r.Detail != `called with [{"booking_id":"BK-1042"}]` {
		t.Errorf("r = %+v", r)
	}
	r = one(t, `{"type": "tool_order", "names": ["escalate_to_human"]}`, obs)
	if r.Detail != "tools used: [lookup_booking send_email]" {
		t.Errorf("r = %+v", r)
	}
	r = one(t, `{"type": "max_latency_ms", "max": 1234567}`, obs)
	if r.Check != "max_latency_ms 1234567" || r.Detail != "900 ms" {
		t.Errorf("r = %+v", r)
	}
	r = one(t, `{"type": "equals", "value": "x"}`, Observation{Output: "it's"})
	if r.Detail != `got "it's"` {
		t.Errorf("r = %+v", r)
	}
}

func TestParameterTypes(t *testing.T) {
	for _, js := range []string{
		`{"type": "max_tool_calls", "max": "2"}`,
		`{"type": "tool_order", "names": [1]}`,
		`{"type": "tool_called", "name": "x", "args": [1]}`,
	} {
		if err := ValidateSpec(spec(js)); err == nil {
			t.Errorf("%s: no error", js)
		}
	}
}

func TestValidateSpecPrefixOnce(t *testing.T) {
	err := ValidateSpec(spec(`{"type": "contains"}`))
	if err == nil || strings.Count(err.Error(), "check 'contains'") != 1 {
		t.Errorf("err = %v", err)
	}
}

func TestToolArgsBoolIsNotNumber(t *testing.T) {
	o := Observation{ToolCalls: calls(`[{"name": "t", "arguments": {"confirm": 1, "flag": true}}]`)}
	for _, js := range []string{
		`{"type": "tool_called", "name": "t", "args": {"confirm": true}}`,
		`{"type": "tool_called", "name": "t", "args": {"flag": 1}}`,
	} {
		if one(t, js, o).Passed {
			t.Errorf("%s matched", js)
		}
	}
	if !one(t, `{"type": "tool_called", "name": "t", "args": {"confirm": 1.0, "flag": true}}`, o).Passed {
		t.Error("1.0 should match 1")
	}
}

func TestRegexErrorUnwrap(t *testing.T) {
	err := ValidateSpec(spec(`{"type": "regex", "pattern": "("}`))
	var reErr *RegexError
	if !errors.As(err, &reErr) {
		t.Fatalf("err = %v, want *RegexError", err)
	}
	var synErr *syntax.Error
	if !errors.As(err, &synErr) {
		t.Fatalf("err = %v, want unwrapped *syntax.Error", err)
	}
}
