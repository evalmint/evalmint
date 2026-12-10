package generate

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/evalmint/evalmint/internal/llm"
	"github.com/evalmint/evalmint/internal/schema"
)

func tr(t *testing.T, i int, input, output string, tools ...string) *schema.Trace {
	t.Helper()
	tc := &schema.Trace{ID: fmt.Sprintf("t%d", i), Input: input, Output: output, Metadata: map[string]any{"failure": false}}
	for _, n := range tools {
		tc.ToolCalls = append(tc.ToolCalls, schema.ToolCall{Name: n})
	}
	if err := tc.Validate("trace"); err != nil {
		t.Fatal(err)
	}
	return tc
}

func traces(t *testing.T) []*schema.Trace {
	return []*schema.Trace{
		tr(t, 1, "Where is booking BK-1001?", "BK-1001 is confirmed for 3 June.", "lookup_booking"),
		tr(t, 2, "Where is booking BK-2002?", "BK-2002 is confirmed for 4 June.", "lookup_booking"),
		tr(t, 3, "Refund BK-3003 please", "Refund of 40 EUR issued.", "lookup_booking", "create_refund"),
		tr(t, 4, "Tell me a joke", "I can only help with bike rentals."),
	}
}

func objs(t *testing.T, js string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal([]byte(js), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStratifiedSampleCoversRarePaths(t *testing.T) {
	var many []*schema.Trace
	for i := 0; i < 10; i++ {
		many = append(many, tr(t, i, fmt.Sprintf("q%d", i), "a", "lookup_booking"))
	}
	many = append(many, tr(t, 99, "rare", "a", "escalate"))
	found := false
	for _, s := range StratifiedSample(many, 3) {
		found = found || s.ID == "t99"
	}
	if !found {
		t.Error("rare path not sampled")
	}
}

func TestProposeHandlesBadBatches(t *testing.T) {
	fake := llm.NewFake(`{"cases": [{"input": "x", "checks": [{"type": "contains", "value": "a"}]}]}`, "not json")
	proposals, errs, err := Propose(context.Background(), traces(t), fake, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(proposals) != 1 || len(errs) != 1 || !strings.Contains(errs[0], "unusable") {
		t.Fatalf("proposals %d errors %v", len(proposals), errs)
	}
	if req := fake.Calls[0].Schema["required"]; !reflect.DeepEqual(req, []any{"cases"}) {
		t.Errorf("schema required = %v", req)
	}
}

func TestValidateRejectsUnknownChecksAndSelfFailures(t *testing.T) {
	props := objs(t, `[
		{"input": "Where is booking BK-1001?", "category": "lookup", "source_trace_ids": ["t1"],
		 "checks": [{"type": "tool_called", "name": "lookup_booking"}, {"type": "contains", "value": "BK-1001"}]},
		{"input": "Where is booking BK-1001?", "source_trace_ids": ["t1"], "checks": [{"type": "vibes"}]},
		{"input": "Refund BK-3003 please", "source_trace_ids": ["t3"],
		 "checks": [{"type": "tool_not_called", "name": "create_refund"}]},
		{"input": "no checks"}]`)
	cases, rejected := ValidateProposals(props, traces(t))
	if len(cases) != 1 || cases[0].Input != "Where is booking BK-1001?" || cases[0].Status != "draft" {
		t.Fatalf("cases = %v", cases)
	}
	selfFail := false
	for _, r := range rejected {
		selfFail = selfFail || strings.Contains(r, "fails its own source trace")
	}
	if len(rejected) != 3 || !selfFail {
		t.Errorf("rejected = %v", rejected)
	}
}

func mkCase(t *testing.T, id, input, category string, nChecks int) *schema.Case {
	t.Helper()
	c := &schema.Case{ID: id, Input: input, Category: category}
	for i := 0; i < nChecks; i++ {
		c.Checks = append(c.Checks, schema.Check{"type": "contains", "value": "a"})
	}
	if err := c.Validate("case"); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNormalizeAndDedup(t *testing.T) {
	if NormalizeInput("Where is booking BK-1001?") != NormalizeInput("where is booking bk-2002") {
		t.Error("ids not normalized")
	}
	var cases []*schema.Case
	for i, q := range []string{"Where is booking BK-1?", "where is booking BK-2", "Where is my booking BK-3 now?",
		"Cancel my rental for tomorrow", "Refund booking BK-9"} {
		cases = append(cases, mkCase(t, fmt.Sprintf("x%d", i), q, "Look Up", i+1))
	}
	out := DedupAndTrim(cases, 0.8, 1, 100)
	if len(out) != 4 { // the two exact-normalized duplicates collapse
		t.Fatalf("len = %d", len(out))
	}
	if out[0].ID != "look-up-001" {
		t.Errorf("id = %s", out[0].ID)
	}
}

func TestDedupTargetTakesOnePerClusterFirst(t *testing.T) {
	var cases []*schema.Case
	for i := 0; i < 9; i++ {
		word := []string{"billing", "delivery", "weather"}[i/3]
		cases = append(cases, mkCase(t, fmt.Sprintf("x%d", i), fmt.Sprintf("%s question variant %c", word, "abc"[i%3]), "", 1))
	}
	out := DedupAndTrim(cases, 0.5, 3, 3)
	first := map[string]bool{}
	for _, c := range out {
		first[strings.Fields(c.Input)[0]] = true
	}
	if len(first) != 3 {
		t.Errorf("clusters covered = %v", first)
	}
}

func TestGenerateCasesEndToEndWithFake(t *testing.T) {
	fake := llm.NewFake(`{"cases": [
		{"input": "Where is booking BK-1001?", "category": "lookup", "source_trace_ids": ["t1"],
		 "checks": [{"type": "tool_called", "name": "lookup_booking"}]},
		{"input": "Tell me a joke", "category": "out_of_scope", "source_trace_ids": ["t4"],
		 "checks": [{"type": "tool_not_called", "name": "create_refund"}], "rubric": "Politely declines."}]}`)
	o := DefaultOptions
	o.BatchSize = 10
	cases, errs, err := Cases(context.Background(), traces(t), llm.NewRedacting(fake), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 0 || len(cases) != 2 || cases[0].Category != "lookup" || cases[1].Category != "out_of_scope" {
		t.Fatalf("cases = %v errors = %v", cases, errs)
	}
}

func TestValidatedCasesCarrySourceFixtures(t *testing.T) {
	trs := traces(t)
	res := "{\"booking_id\": \"BK-3003\"}"
	trs[2].ToolCalls[0].Arguments, trs[2].ToolCalls[0].Result = map[string]any{"booking_id": "BK-3003"}, &res
	cases, rejected := ValidateProposals(objs(t, `[{"input": "Refund BK-3003 please", "source_trace_ids": ["t3"],
		"checks": [{"type": "tool_called", "name": "create_refund"}]}]`), trs)
	if len(cases) != 1 || len(rejected) != 0 {
		t.Fatalf("cases %v rejected %v", cases, rejected)
	}
	fx := cases[0].ToolFixtures
	if len(fx) != 2 || fx[0].Name != "lookup_booking" || fx[0].Args["booking_id"] != "BK-3003" || *fx[0].Result != res {
		t.Errorf("fixtures = %+v", fx)
	}
}
