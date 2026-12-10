package importers

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestLangfuseLocalExport(t *testing.T) {
	fixture := `{
  "data": [
    {
      "id": "lf-001",
      "timestamp": "2026-01-15T10:00:00Z",
      "name": "support-agent",
      "input": {"query": "Check booking BK-6305 for sam@example.com"},
      "output": {"response": "Booking BK-6305 is confirmed."},
      "latency": 1.25,
      "totalCost": 0.0015,
      "metadata": {"channel": "chat"},
      "tags": ["prod"],
      "observations": [
        {
          "id": "obs-gen-1",
          "type": "GENERATION",
          "name": "chat",
          "model": "gpt-4o-mini",
          "input": [{"role": "user", "content": "Check booking BK-6305 for sam@example.com"}],
          "output": {"role": "assistant", "content": "Booking BK-6305 is confirmed."},
          "usage": {"input": 100, "output": 40}
        },
        {
          "id": "obs-tool-1",
          "type": "TOOL",
          "name": "lookup_booking",
          "input": {"booking_id": "BK-6305"},
          "output": "{\"status\":\"confirmed\"}",
          "level": "DEFAULT"
        },
        {
          "id": "obs-span-err",
          "parentObservationId": "obs-gen-1",
          "type": "SPAN",
          "name": "send_receipt",
          "input": {"email": "sam@example.com"},
          "output": "timeout",
          "level": "ERROR"
        }
      ]
    }
  ]
}`
	imp, err := Get("langfuse")
	if err != nil {
		t.Fatal(err)
	}
	res, err := imp.Load(writeTempFile(t, "langfuse.json", fixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || len(res.Traces) != 1 {
		t.Fatalf("traces=%d errors=%v", len(res.Traces), res.Errors)
	}
	tr := res.Traces[0]
	if tr.Source != "langfuse" || tr.ID != "lf-001" || tr.Model != "gpt-4o-mini" {
		t.Errorf("tr = %+v", tr)
	}
	if tr.LatencyMs == nil || *tr.LatencyMs != 1250 {
		t.Errorf("latency_ms = %v", tr.LatencyMs)
	}
	if tr.CostUSD == nil || *tr.CostUSD != 0.0015 || *tr.InputTokens != 100 || *tr.OutputTokens != 40 {
		t.Errorf("cost/tokens = %v %v %v", tr.CostUSD, tr.InputTokens, tr.OutputTokens)
	}
	if len(tr.ToolCalls) != 2 {
		t.Fatalf("tool_calls = %+v", tr.ToolCalls)
	}
	if tr.ToolCalls[0].Name != "lookup_booking" || !reflect.DeepEqual(tr.ToolCalls[0].Arguments, map[string]any{"booking_id": "BK-6305"}) || tr.ToolCalls[0].Error {
		t.Errorf("tool[0] = %+v", tr.ToolCalls[0])
	}
	if tr.ToolCalls[1].Name != "send_receipt" || !tr.ToolCalls[1].Error {
		t.Errorf("tool[1] = %+v", tr.ToolCalls[1])
	}
}

func TestLangfuseHTTPPaginationAndHydration(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pub, sec, ok := r.BasicAuth()
		if !ok || pub != "pk-test" || sec != "sk-test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/public/traces":
			if r.URL.Query().Get("page") == "2" {
				w.Write([]byte(`{"data":[{"id":"lf-p2","input":"q2","output":"a2","observations":[]}],"meta":{"page":2,"totalPages":2}}`))
				return
			}
			w.Write([]byte(`{"data":[{"id":"lf-p1","input":"q1","output":"a1","observations":["obs-1"]}],"meta":{"page":1,"totalPages":2}}`))
		case "/api/public/traces/lf-p1":
			w.Write([]byte(`{"id":"lf-p1","input":"q1","output":"a1","observations":[{"id":"obs-1","type":"GENERATION","model":"gpt-4o","usageDetails":{"input":50,"output":15},"calculatedTotalCost":0.0004}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("LANGFUSE_BASE_URL", srv.URL)
	t.Setenv("LANGFUSE_PUBLIC_KEY", "pk-test")
	t.Setenv("LANGFUSE_SECRET_KEY", "sk-test")

	res, err := (Langfuse{}).Load("langfuse://traces?limit=1")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Traces) != 2 || len(res.Errors) != 0 {
		t.Fatalf("traces=%d errors=%v", len(res.Traces), res.Errors)
	}
	if res.Traces[0].Model != "gpt-4o" || res.Traces[0].InputTokens == nil || *res.Traces[0].InputTokens != 50 {
		t.Errorf("hydrated trace = %+v", res.Traces[0])
	}
	if res.Traces[1].ID != "lf-p2" {
		t.Errorf("second trace = %+v", res.Traces[1])
	}

	// Missing credentials must fail cleanly.
	t.Setenv("LANGFUSE_SECRET_KEY", "")
	if _, err := (Langfuse{}).Load("langfuse://traces"); err == nil || !strings.Contains(err.Error(), "LANGFUSE_SECRET_KEY") {
		t.Errorf("want missing key error, got %v", err)
	}
}

func TestLangfuseMalformedInput(t *testing.T) {
	imp, _ := Get("langfuse")
	// Truncated top-level JSON must be recorded, not panic or silently import nothing.
	res, err := imp.Load(writeTempFile(t, "bad.json", `{"data": [ {"id": "ok"`))
	if err != nil {
		t.Fatalf("malformed input should not hard-fail Load: %v", err)
	}
	if len(res.Traces) != 0 || len(res.Errors) == 0 {
		t.Fatalf("want 0 traces and a recorded error, got traces=%d errors=%v", len(res.Traces), res.Errors)
	}
}

func TestLangfuseHydrationErrorRecorded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/public/traces" {
			w.Write([]byte(`{"data":[{"id":"lf-x","input":"q","output":"a","observations":["obs-1"]}],"meta":{"page":1,"totalPages":1}}`))
			return
		}
		// The per-trace observation fetch fails; it must not be swallowed.
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	t.Setenv("LANGFUSE_BASE_URL", srv.URL)
	t.Setenv("LANGFUSE_PUBLIC_KEY", "pk-test")
	t.Setenv("LANGFUSE_SECRET_KEY", "sk-test")

	res, err := (Langfuse{}).Load("langfuse://traces?limit=1")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Traces) != 1 {
		t.Fatalf("summary trace should still import, got traces=%d", len(res.Traces))
	}
	if !strings.Contains(strings.Join(res.Errors, "\n"), "observations for trace lf-x") {
		t.Errorf("want the hydration failure recorded, got %v", res.Errors)
	}
}
