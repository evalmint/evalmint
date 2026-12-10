package importers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/evalmint/evalmint/internal/schema"
)

// OTel imports OpenTelemetry GenAI traces from OTLP/JSON span exports (single JSON
// document, JSON array, or NDJSON as written by the OTel Collector file exporter).
type OTel struct{}

// Name is the format name.
func (OTel) Name() string { return "otel" }

type otlpInt64 int64

func (n *otlpInt64) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			return nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*n = otlpInt64(v)
		return nil
	}
	var v int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*n = otlpInt64(v)
	return nil
}

type otlpExport struct {
	ResourceSpans []otlpResourceSpan `json:"resourceSpans"`
}

type otlpResourceSpan struct {
	Resource   *otlpResource   `json:"resource,omitempty"`
	ScopeSpans []otlpScopeSpan `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes"`
}

type otlpScopeSpan struct {
	Spans []otlpSpan `json:"spans"`
}

type otlpSpan struct {
	TraceID           string         `json:"traceId"`
	SpanID            string         `json:"spanId"`
	ParentSpanID      string         `json:"parentSpanId"`
	Name              string         `json:"name"`
	StartTimeUnixNano otlpInt64      `json:"startTimeUnixNano"`
	EndTimeUnixNano   otlpInt64      `json:"endTimeUnixNano"`
	Attributes        []otlpKeyValue `json:"attributes"`
	Events            []otlpEvent    `json:"events"`
	Status            *otlpStatus    `json:"status,omitempty"`
}

type otlpEvent struct {
	TimeUnixNano otlpInt64      `json:"timeUnixNano"`
	Name         string         `json:"name"`
	Attributes   []otlpKeyValue `json:"attributes"`
}

type otlpStatus struct {
	Message string `json:"message"`
	Code    any    `json:"code"` // int (0/1/2) or string ("STATUS_CODE_ERROR")
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue *string     `json:"stringValue,omitempty"`
	IntValue    *otlpInt64  `json:"intValue,omitempty"`
	DoubleValue *float64    `json:"doubleValue,omitempty"`
	BoolValue   *bool       `json:"boolValue,omitempty"`
	ArrayValue  *otlpArray  `json:"arrayValue,omitempty"`
	KvlistValue *otlpKvlist `json:"kvlistValue,omitempty"`
}

type otlpArray struct {
	Values []otlpAnyValue `json:"values"`
}

type otlpKvlist struct {
	Values []otlpKeyValue `json:"values"`
}

func (v otlpAnyValue) toAny() any {
	switch {
	case v.StringValue != nil:
		return *v.StringValue
	case v.IntValue != nil:
		return int64(*v.IntValue)
	case v.DoubleValue != nil:
		return *v.DoubleValue
	case v.BoolValue != nil:
		return *v.BoolValue
	case v.ArrayValue != nil:
		out := make([]any, len(v.ArrayValue.Values))
		for i, item := range v.ArrayValue.Values {
			out[i] = item.toAny()
		}
		return out
	case v.KvlistValue != nil:
		return otlpAttrsMap(v.KvlistValue.Values)
	}
	return nil
}

func otlpAttrsMap(kvs []otlpKeyValue) map[string]any {
	out := make(map[string]any, len(kvs))
	for _, kv := range kvs {
		if val := kv.Value.toAny(); val != nil {
			out[kv.Key] = val
		}
	}
	return out
}

func attrStr(attrs map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := attrs[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func attrInt(attrs map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		switch v := attrs[k].(type) {
		case int64:
			return int(v), true
		case float64:
			return int(v), true
		case string:
			if n, err := strconv.Atoi(v); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

type otlpSpanEntry struct {
	span     otlpSpan
	attrs    map[string]any
	resAttrs map[string]any
}

// Load reads an OTLP/JSON span export file and groups spans by traceId into Traces.
func (o OTel) Load(path string) (*Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raws, errs := decodeObjects(data, "", path)
	res := &Result{Errors: errs}
	groups, order := groupOTLPSpans(raws, path, res)
	seen := map[string]bool{}
	for _, id := range order {
		where := fmt.Sprintf("%s:trace:%s", path, id)
		tr := buildOTLPTrace(id, groups[id])
		addTrace(res, seen, tr, o.Name(), where)
	}
	return res, nil
}

func groupOTLPSpans(raws []json.RawMessage, path string, res *Result) (map[string][]otlpSpanEntry, []string) {
	groups := map[string][]otlpSpanEntry{}
	var order []string
	for idx, raw := range raws {
		var exp otlpExport
		if err := json.Unmarshal(raw, &exp); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s[%d]: invalid OTLP JSON (%v)", path, idx, err))
			continue
		}
		if len(exp.ResourceSpans) == 0 {
			res.Errors = append(res.Errors, fmt.Sprintf("%s[%d]: no resourceSpans found", path, idx))
			continue
		}
		collectExportSpans(&exp, groups, &order)
	}
	return groups, order
}

func collectExportSpans(exp *otlpExport, groups map[string][]otlpSpanEntry, order *[]string) {
	for _, rs := range exp.ResourceSpans {
		var resAttrs map[string]any
		if rs.Resource != nil {
			resAttrs = otlpAttrsMap(rs.Resource.Attributes)
		}
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				id := sp.TraceID
				if id == "" {
					id = sp.SpanID
				}
				if _, exists := groups[id]; !exists {
					*order = append(*order, id)
				}
				groups[id] = append(groups[id], otlpSpanEntry{
					span:     sp,
					attrs:    otlpAttrsMap(sp.Attributes),
					resAttrs: resAttrs,
				})
			}
		}
	}
}

func buildOTLPTrace(id string, entries []otlpSpanEntry) *schema.Trace {
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].span.StartTimeUnixNano < entries[j].span.StartTimeUnixNano
	})
	tr := &schema.Trace{ID: id, Metadata: map[string]any{}}
	var inTok, outTok int
	var hasInTok, hasOutTok bool
	var minStart, maxEnd int64

	for _, e := range entries {
		updateOTLPTiming(e.span, &minStart, &maxEnd)
		updateOTLPMetadata(tr, e)
		applyOTLPTokens(e.attrs, &inTok, &outTok, &hasInTok, &hasOutTok)
		applyOTLPContent(tr, e)
		if tc, ok := otlpToolFromSpan(e); ok {
			tr.ToolCalls = append(tr.ToolCalls, tc)
		}
		tr.ToolCalls = append(tr.ToolCalls, otlpToolsFromEvents(e.span.Events)...)
	}
	if minStart > 0 {
		tr.Timestamp = time.Unix(0, minStart).UTC().Format(time.RFC3339)
		if maxEnd >= minStart {
			ms := float64(maxEnd-minStart) / 1e6
			tr.LatencyMs = &ms
		}
	}
	if hasInTok {
		tr.InputTokens = &inTok
	}
	if hasOutTok {
		tr.OutputTokens = &outTok
	}
	return tr
}

func updateOTLPTiming(sp otlpSpan, minStart, maxEnd *int64) {
	s, e := int64(sp.StartTimeUnixNano), int64(sp.EndTimeUnixNano)
	if s > 0 && (*minStart == 0 || s < *minStart) {
		*minStart = s
	}
	if e > *maxEnd {
		*maxEnd = e
	}
}

func updateOTLPMetadata(tr *schema.Trace, e otlpSpanEntry) {
	if m := attrStr(e.attrs, "gen_ai.response.model", "gen_ai.request.model"); m != "" {
		if tr.Model == "" || e.attrs["gen_ai.response.model"] != nil {
			tr.Model = m
		}
	}
	if svc := attrStr(e.resAttrs, "service.name"); svc != "" {
		tr.Metadata["service.name"] = svc
	}
	if sys := attrStr(e.attrs, "gen_ai.provider.name", "gen_ai.system"); sys != "" {
		tr.Metadata["gen_ai.system"] = sys
	}
}

func applyOTLPTokens(attrs map[string]any, inTok, outTok *int, hasIn, hasOut *bool) {
	if n, ok := attrInt(attrs, "gen_ai.usage.input_tokens", "gen_ai.usage.prompt_tokens"); ok {
		*inTok += n
		*hasIn = true
	}
	if n, ok := attrInt(attrs, "gen_ai.usage.output_tokens", "gen_ai.usage.completion_tokens"); ok {
		*outTok += n
		*hasOut = true
	}
}

func applyOTLPContent(tr *schema.Trace, e otlpSpanEntry) {
	if tr.Input == "" {
		tr.Input = otlpInputFromSpan(e, &tr.Messages)
	}
	if out := otlpOutputFromSpan(e, tr); out != "" {
		tr.Output = out
	}
}

func otlpInputFromSpan(e otlpSpanEntry, msgs *[]map[string]any) string {
	if raw, ok := e.attrs["gen_ai.input.messages"]; ok {
		if parsed := extractMessages(raw); len(parsed) > 0 {
			*msgs = parsed
			if u := lastMessageWithRole(parsed, "user"); u != "" {
				return u
			}
		}
		return extractText(raw, "user")
	}
	if p := attrStr(e.attrs, "gen_ai.prompt"); p != "" {
		return p
	}
	if p := indexedGenAIAttr(e.attrs, "gen_ai.prompt", "user"); p != "" {
		return p
	}
	return otlpEventText(e.span.Events, "gen_ai.user.message", "gen_ai.content.prompt")
}

func otlpOutputFromSpan(e otlpSpanEntry, tr *schema.Trace) string {
	if raw, ok := e.attrs["gen_ai.output.messages"]; ok {
		if len(tr.ToolCalls) == 0 {
			tr.ToolCalls = append(tr.ToolCalls, otlpToolsFromMessages(raw)...)
		}
		if parsed := extractMessages(raw); len(parsed) > 0 {
			if a := lastMessageWithRole(parsed, "assistant"); a != "" {
				return a
			}
		}
		return extractText(raw, "assistant")
	}
	if c := attrStr(e.attrs, "gen_ai.completion"); c != "" {
		return c
	}
	if c := indexedGenAIAttr(e.attrs, "gen_ai.completion", "assistant"); c != "" {
		return c
	}
	return otlpEventText(e.span.Events, "gen_ai.choice", "gen_ai.assistant.message", "gen_ai.content.completion")
}

// indexedGenAIAttr reads OpenLLMetry-style indexed attributes like gen_ai.prompt.0.content.
func indexedGenAIAttr(attrs map[string]any, prefix, wantRole string) string {
	var fallback string
	for i := 0; i < 64; i++ {
		content := attrStr(attrs, fmt.Sprintf("%s.%d.content", prefix, i))
		if content == "" {
			if i > 0 {
				break
			}
			continue
		}
		role := attrStr(attrs, fmt.Sprintf("%s.%d.role", prefix, i))
		if role == wantRole {
			fallback = content
		} else if fallback == "" {
			fallback = content
		}
	}
	return fallback
}

func otlpEventText(events []otlpEvent, names ...string) string {
	var found string
	for _, ev := range events {
		if !matchesAny(ev.Name, names) {
			continue
		}
		ea := otlpAttrsMap(ev.Attributes)
		if s := attrStr(ea, "content", "gen_ai.prompt", "gen_ai.completion", "message"); s != "" {
			found = s
			continue
		}
		if msg, ok := ea["message"]; ok {
			if s := extractText(msg, "assistant", "content"); s != "" {
				found = s
			}
		}
	}
	return found
}

func matchesAny(s string, candidates []string) bool {
	for _, c := range candidates {
		if s == c {
			return true
		}
	}
	return false
}

func otlpIsError(sp otlpSpan, attrs map[string]any) bool {
	if attrs["error.type"] != nil {
		return true
	}
	if sp.Status == nil {
		return false
	}
	switch c := sp.Status.Code.(type) {
	case float64:
		return int(c) == 2
	case string:
		return strings.Contains(strings.ToUpper(c), "ERROR")
	}
	return false
}

func otlpToolFromSpan(e otlpSpanEntry) (schema.ToolCall, bool) {
	op := attrStr(e.attrs, "gen_ai.operation.name")
	toolName := attrStr(e.attrs, "gen_ai.tool.name")
	if op != "execute_tool" && toolName == "" {
		return schema.ToolCall{}, false
	}
	if toolName == "" {
		toolName = strings.TrimSpace(strings.TrimPrefix(e.span.Name, "execute_tool"))
	}
	if toolName == "" {
		return schema.ToolCall{}, false
	}
	return schema.ToolCall{
		Name:      toolName,
		Arguments: toArgsMap(e.attrs["gen_ai.tool.call.arguments"]),
		Result:    toResultPtr(e.attrs["gen_ai.tool.call.result"]),
		Error:     otlpIsError(e.span, e.attrs),
	}, true
}

func otlpToolsFromEvents(events []otlpEvent) []schema.ToolCall {
	var calls []schema.ToolCall
	for _, ev := range events {
		ea := otlpAttrsMap(ev.Attributes)
		name := attrStr(ea, "gen_ai.tool.name", "tool.name")
		if name == "" {
			continue
		}
		calls = append(calls, schema.ToolCall{
			Name:      name,
			Arguments: toArgsMap(ea["gen_ai.tool.call.arguments"]),
			Result:    toResultPtr(ea["gen_ai.tool.call.result"]),
			Error:     ea["error.type"] != nil,
		})
	}
	return calls
}

func otlpToolsFromMessages(raw any) []schema.ToolCall {
	list := unwrapMessageList(raw)
	var calls []schema.ToolCall
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if tcs, ok := m["tool_calls"].([]any); ok {
			calls = append(calls, parseMessageToolCalls(tcs)...)
		}
		if parts, ok := m["parts"].([]any); ok {
			calls = append(calls, parsePartToolCalls(parts)...)
		}
	}
	return calls
}

func parseMessageToolCalls(tcs []any) []schema.ToolCall {
	var out []schema.ToolCall
	for _, item := range tcs {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		args := m["arguments"]
		if fn, ok := m["function"].(map[string]any); ok {
			if name == "" {
				name, _ = fn["name"].(string)
			}
			if args == nil {
				args = fn["arguments"]
			}
		}
		if name != "" {
			out = append(out, schema.ToolCall{Name: name, Arguments: toArgsMap(args)})
		}
	}
	return out
}

func parsePartToolCalls(parts []any) []schema.ToolCall {
	var out []schema.ToolCall
	for _, p := range parts {
		m, ok := p.(map[string]any)
		if !ok || m["type"] != "tool_call" {
			continue
		}
		if name, _ := m["name"].(string); name != "" {
			out = append(out, schema.ToolCall{Name: name, Arguments: toArgsMap(m["arguments"])})
		}
	}
	return out
}
