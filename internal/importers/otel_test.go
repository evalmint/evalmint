package importers

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeTempFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOTelGenAIMultiSpanAndTools(t *testing.T) {
	fixture := `{
  "resourceSpans": [
    {
      "resource": {
        "attributes": [
          {"key": "service.name", "value": {"stringValue": "pedal-support"}}
        ]
      },
      "scopeSpans": [
        {
          "spans": [
            {
              "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
              "spanId": "00f067aa0ba902b7",
              "name": "chat gpt-4o-mini",
              "startTimeUnixNano": "1736935200000000000",
              "endTimeUnixNano": "1736935201250000000",
              "attributes": [
                {"key": "gen_ai.system", "value": {"stringValue": "openai"}},
                {"key": "gen_ai.request.model", "value": {"stringValue": "gpt-4o-mini"}},
                {"key": "gen_ai.response.model", "value": {"stringValue": "gpt-4o-mini-2026"}},
                {"key": "gen_ai.usage.input_tokens", "value": {"intValue": "140"}},
                {"key": "gen_ai.usage.output_tokens", "value": {"intValue": "35"}},
                {"key": "gen_ai.input.messages", "value": {"stringValue": "[{\"role\":\"system\",\"content\":\"Support bot\"},{\"role\":\"user\",\"content\":\"Check booking BK-6305 for alex@example.com\"}]"}},
                {"key": "gen_ai.output.messages", "value": {"stringValue": "[{\"role\":\"assistant\",\"content\":\"Booking BK-6305 is confirmed.\"}]"}}
              ]
            },
            {
              "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
              "spanId": "11f067aa0ba902b8",
              "parentSpanId": "00f067aa0ba902b7",
              "name": "execute_tool lookup_booking",
              "startTimeUnixNano": "1736935200200000000",
              "endTimeUnixNano": "1736935200500000000",
              "attributes": [
                {"key": "gen_ai.operation.name", "value": {"stringValue": "execute_tool"}},
                {"key": "gen_ai.tool.name", "value": {"stringValue": "lookup_booking"}},
                {"key": "gen_ai.tool.call.arguments", "value": {"stringValue": "{\"booking_id\":\"BK-6305\"}"}},
                {"key": "gen_ai.tool.call.result", "value": {"stringValue": "{\"status\":\"confirmed\"}"}}
              ]
            },
            {
              "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
              "spanId": "22f067aa0ba902b9",
              "parentSpanId": "00f067aa0ba902b7",
              "name": "execute_tool create_refund",
              "startTimeUnixNano": "1736935200600000000",
              "endTimeUnixNano": "1736935200700000000",
              "status": {"code": 2, "message": "limit exceeded"},
              "attributes": [
                {"key": "gen_ai.operation.name", "value": {"stringValue": "execute_tool"}},
                {"key": "gen_ai.tool.name", "value": {"stringValue": "create_refund"}},
                {"key": "gen_ai.tool.call.arguments", "value": {"stringValue": "{\"amount\":150}"}}
              ]
            }
          ]
        }
      ]
    }
  ]
}`
	imp, err := Get("otel")
	if err != nil {
		t.Fatal(err)
	}
	res, err := imp.Load(writeTempFile(t, "spans.json", fixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || len(res.Traces) != 1 {
		t.Fatalf("traces=%d errors=%v", len(res.Traces), res.Errors)
	}
	tr := res.Traces[0]
	if tr.Source != "otel" || tr.ID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("id/source = %q/%q", tr.ID, tr.Source)
	}
	if tr.Input != "Check booking BK-6305 for alex@example.com" || tr.Output != "Booking BK-6305 is confirmed." {
		t.Errorf("input=%q output=%q", tr.Input, tr.Output)
	}
	if tr.Model != "gpt-4o-mini-2026" {
		t.Errorf("model = %q", tr.Model)
	}
	if tr.InputTokens == nil || *tr.InputTokens != 140 || tr.OutputTokens == nil || *tr.OutputTokens != 35 {
		t.Errorf("tokens = %v/%v", tr.InputTokens, tr.OutputTokens)
	}
	if tr.LatencyMs == nil || *tr.LatencyMs != 1250 {
		t.Errorf("latency_ms = %v", tr.LatencyMs)
	}
	if tr.Timestamp != "2025-01-15T10:00:00Z" {
		t.Errorf("timestamp = %q", tr.Timestamp)
	}
	if tr.Metadata["service.name"] != "pedal-support" || tr.Metadata["gen_ai.system"] != "openai" {
		t.Errorf("metadata = %v", tr.Metadata)
	}
	if len(tr.ToolCalls) != 2 {
		t.Fatalf("tool_calls = %+v", tr.ToolCalls)
	}
	if tr.ToolCalls[0].Name != "lookup_booking" || !reflect.DeepEqual(tr.ToolCalls[0].Arguments, map[string]any{"booking_id": "BK-6305"}) || tr.ToolCalls[0].Error {
		t.Errorf("tool[0] = %+v", tr.ToolCalls[0])
	}
	if tr.ToolCalls[1].Name != "create_refund" || !tr.ToolCalls[1].Error {
		t.Errorf("tool[1] = %+v", tr.ToolCalls[1])
	}
}

func TestOTelNDJSONLegacyAndErrors(t *testing.T) {
	lines := strings.Join([]string{
		`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"t1","spanId":"s1","startTimeUnixNano":1736935200000000000,"endTimeUnixNano":1736935200500000000,"attributes":[{"key":"gen_ai.prompt","value":{"stringValue":"Where is my bike?"}},{"key":"gen_ai.completion","value":{"stringValue":"Ready at dock 2."}},{"key":"gen_ai.request.model","value":{"stringValue":"local-7b"}},{"key":"gen_ai.usage.prompt_tokens","value":{"intValue":20}},{"key":"gen_ai.usage.completion_tokens","value":{"intValue":10}}],"events":[{"name":"gen_ai.tool.message","attributes":[{"key":"gen_ai.tool.name","value":{"stringValue":"check_dock"}},{"key":"gen_ai.tool.call.arguments","value":{"stringValue":"{\"dock\":2}"}},{"key":"gen_ai.tool.call.result","value":{"stringValue":"available"}}]}]}]}]}]}`,
		`{not valid json`,
		`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"t2","spanId":"s2","attributes":[{"key":"gen_ai.completion","value":{"stringValue":"missing prompt"}}]}]}]}]}`,
	}, "\n")

	res, err := (OTel{}).Load(writeTempFile(t, "spans.jsonl", lines))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Traces) != 1 {
		t.Fatalf("traces = %+v, errors = %v", res.Traces, res.Errors)
	}
	if len(res.Errors) != 2 {
		t.Fatalf("want 2 errors, got %v", res.Errors)
	}
	tr := res.Traces[0]
	if tr.ID != "t1" || tr.Input != "Where is my bike?" || tr.Output != "Ready at dock 2." {
		t.Errorf("trace = %+v", tr)
	}
	if tr.LatencyMs == nil || *tr.LatencyMs != 500 || len(tr.ToolCalls) != 1 || tr.ToolCalls[0].Name != "check_dock" {
		t.Errorf("latency/tools = %v %+v", tr.LatencyMs, tr.ToolCalls)
	}
}
