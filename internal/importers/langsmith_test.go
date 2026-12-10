package importers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestLangSmithLocalNestedAndFlat(t *testing.T) {
	nested := `[
  {
    "id": "ls-run-1",
    "trace_id": "ls-trace-1",
    "name": "SupportAgent",
    "run_type": "chain",
    "inputs": {"input": "Where is booking BK-1001?"},
    "outputs": {"output": "Booking BK-1001 is ready."},
    "start_time": "2026-01-15T10:00:00Z",
    "end_time": "2026-01-15T10:00:01.400Z",
    "total_cost": 0.0012,
    "prompt_tokens": 110,
    "completion_tokens": 25,
    "extra": {"metadata": {"ls_model_name": "gpt-4o-mini", "channel": "web"}},
    "tags": ["prod"],
    "child_runs": [
      {
        "id": "ls-tool-1",
        "parent_run_id": "ls-run-1",
        "name": "lookup_booking",
        "run_type": "tool",
        "inputs": {"booking_id": "BK-1001"},
        "outputs": {"output": "{\"status\":\"ready\"}"}
      }
    ]
  }
]`
	imp, err := Get("langsmith")
	if err != nil {
		t.Fatal(err)
	}
	res, err := imp.Load(writeTempFile(t, "runs.json", nested))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || len(res.Traces) != 1 {
		t.Fatalf("traces=%d errors=%v", len(res.Traces), res.Errors)
	}
	tr := res.Traces[0]
	if tr.Source != "langsmith" || tr.ID != "ls-run-1" || tr.Model != "gpt-4o-mini" {
		t.Errorf("tr = %+v", tr)
	}
	if tr.LatencyMs == nil || *tr.LatencyMs != 1400 {
		t.Errorf("latency_ms = %v", tr.LatencyMs)
	}
	if tr.CostUSD == nil || *tr.CostUSD != 0.0012 || *tr.InputTokens != 110 || *tr.OutputTokens != 25 {
		t.Errorf("cost/tokens = %v %v %v", tr.CostUSD, tr.InputTokens, tr.OutputTokens)
	}
	if len(tr.ToolCalls) != 1 || tr.ToolCalls[0].Name != "lookup_booking" || !reflect.DeepEqual(tr.ToolCalls[0].Arguments, map[string]any{"booking_id": "BK-1001"}) {
		t.Errorf("tool_calls = %+v", tr.ToolCalls)
	}

	// Flat JSONL with parent_run_id linking + LangChain messages + bad line.
	flat := strings.Join([]string{
		`{"id":"r-root","trace_id":"t-flat","run_type":"chain","inputs":{"messages":[{"type":"human","content":"Refund BK-2002 for pat@example.org"}]},"outputs":{"generations":[[{"text":"Escalated to a manager."}]]}}`,
		`{"id":"r-llm","trace_id":"t-flat","parent_run_id":"r-root","run_type":"llm","prompt_tokens":80,"completion_tokens":20,"total_cost":0.0005,"extra":{"invocation_params":{"model":"claude-sonnet"}}}`,
		`{"id":"r-tool","trace_id":"t-flat","parent_run_id":"r-root","run_type":"tool","name":"escalate_to_human","inputs":{"input":"{\"booking_id\":\"BK-2002\"}"},"outputs":{"output":"ticket-99"},"error":""}`,
		`{bad json`,
	}, "\n")
	res2, err := imp.Load(writeTempFile(t, "flat.jsonl", flat))
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Traces) != 1 || len(res2.Errors) != 1 {
		t.Fatalf("traces=%d errors=%v", len(res2.Traces), res2.Errors)
	}
	tr2 := res2.Traces[0]
	if tr2.Input != "Refund BK-2002 for pat@example.org" || tr2.Output != "Escalated to a manager." {
		t.Errorf("input/output = %q / %q", tr2.Input, tr2.Output)
	}
	if tr2.Model != "claude-sonnet" || tr2.InputTokens == nil || *tr2.InputTokens != 80 {
		t.Errorf("model/tokens = %q %v", tr2.Model, tr2.InputTokens)
	}
	if len(tr2.ToolCalls) != 1 || !reflect.DeepEqual(tr2.ToolCalls[0].Arguments, map[string]any{"booking_id": "BK-2002"}) {
		t.Errorf("tool_calls = %+v", tr2.ToolCalls)
	}
}

func TestLangSmithHTTPPaginationAndAuth(t *testing.T) {
	var queries int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "ls-test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/v1/sessions" {
			if r.URL.Query().Get("name") != "pedal-support" {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			w.Write([]byte(`[{"id":"sess-123","name":"pedal-support"}]`))
			return
		}
		if r.URL.Path == "/api/v1/runs/query" {
			queries++
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["cursor"] == nil {
				w.Write([]byte(`{"runs":[{"id":"run-p1","inputs":{"input":"q1"},"outputs":{"output":"a1"}}],"cursors":{"next":"cur-2"}}`))
				return
			}
			w.Write([]byte(`{"runs":[{"id":"run-p2","inputs":{"input":"q2"},"outputs":{"output":"a2"}}],"cursors":{}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("LANGSMITH_ENDPOINT", srv.URL)
	t.Setenv("LANGSMITH_API_KEY", "ls-test-key")

	res, err := (LangSmith{}).Load("langsmith://pedal-support?limit=1")
	if err != nil {
		t.Fatal(err)
	}
	if queries != 2 || len(res.Traces) != 2 || len(res.Errors) != 0 {
		t.Fatalf("queries=%d traces=%d errors=%v", queries, len(res.Traces), res.Errors)
	}
	if res.Traces[0].ID != "run-p1" || res.Traces[1].ID != "run-p2" {
		t.Errorf("ids = %q, %q", res.Traces[0].ID, res.Traces[1].ID)
	}

	// Missing API key must fail cleanly.
	t.Setenv("LANGSMITH_API_KEY", "")
	if _, err := (LangSmith{}).Load("langsmith://pedal-support"); err == nil || !strings.Contains(err.Error(), "LANGSMITH_API_KEY") {
		t.Errorf("want missing key error, got %v", err)
	}
}

func TestLangSmithMalformedInput(t *testing.T) {
	imp, _ := Get("langsmith")
	// Truncated top-level JSON must be recorded, not panic or silently import nothing.
	res, err := imp.Load(writeTempFile(t, "bad.json", `{"runs": [ {"id": broken`))
	if err != nil {
		t.Fatalf("malformed input should not hard-fail Load: %v", err)
	}
	if len(res.Traces) != 0 || len(res.Errors) == 0 {
		t.Fatalf("want 0 traces and a recorded error, got traces=%d errors=%v", len(res.Traces), res.Errors)
	}
}

func TestLangSmithPaginationCapWarns(t *testing.T) {
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Always hand back another run and a next cursor, so only the page cap stops us.
		n++
		fmt.Fprintf(w, `{"runs":[{"id":"run-%d","inputs":{"input":"q"},"outputs":{"output":"a"}}],"cursors":{"next":"cur-%d"}}`, n, n)
	}))
	defer srv.Close()

	res, err := (LangSmith{}).Load(srv.URL + "/api/v1/runs/query?limit=1")
	if err != nil {
		t.Fatal(err)
	}
	if n != 100 || len(res.Traces) != 100 {
		t.Fatalf("want 100 pages and 100 traces at the cap, got pages=%d traces=%d", n, len(res.Traces))
	}
	if !strings.Contains(strings.Join(res.Errors, "\n"), "truncated") {
		t.Errorf("want a truncation warning in Errors, got %v", res.Errors)
	}
}
