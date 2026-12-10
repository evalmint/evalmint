package importers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/evalmint/evalmint/internal/schema"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

func isHTTPURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// addTrace validates t, rejects duplicate IDs, sets Source, and records it in res.
func addTrace(res *Result, seen map[string]bool, t *schema.Trace, source, where string) {
	if err := t.Validate(where); err != nil {
		res.Errors = append(res.Errors, err.Error())
		return
	}
	if seen[t.ID] {
		res.Errors = append(res.Errors, fmt.Sprintf("%s: duplicate trace id '%s'", where, t.ID))
		return
	}
	seen[t.ID] = true
	t.Source = source
	res.Traces = append(res.Traces, t)
}

var timeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05",
}

func parseTimestamp(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range timeLayouts {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}

func latencyFromTimes(start, end string) *float64 {
	t0, ok0 := parseTimestamp(start)
	t1, ok1 := parseTimestamp(end)
	if !ok0 || !ok1 || t1.Before(t0) {
		return nil
	}
	ms := float64(t1.Sub(t0)) / float64(time.Millisecond)
	return &ms
}

// toArgsMap normalizes tool arguments into a JSON object map.
func toArgsMap(v any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	switch x := v.(type) {
	case map[string]any:
		return x
	case string:
		var m map[string]any
		if json.Unmarshal([]byte(x), &m) == nil && m != nil {
			return m
		}
		if strings.TrimSpace(x) == "" {
			return map[string]any{}
		}
		return map[string]any{"_raw": x}
	default:
		return map[string]any{"_raw": x}
	}
}

// toResultPtr converts any tool output value into a string pointer (nil if absent).
func toResultPtr(v any) *string {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		return &s
	}
	b, err := schema.Marshal(v)
	if err != nil {
		s := fmt.Sprint(v)
		return &s
	}
	s := string(b)
	return &s
}

// normalizeMessage converts a raw message map (OpenAI or LangChain format) to {role, content}.
func normalizeMessage(m map[string]any) (map[string]any, bool) {
	role := messageRole(m)
	content := messageContent(m)
	if role == "" && content == "" {
		return nil, false
	}
	out := map[string]any{"role": role, "content": content}
	return out, true
}

func messageRole(m map[string]any) string {
	if r, ok := m["role"].(string); ok && r != "" {
		return r
	}
	if t, ok := m["type"].(string); ok {
		switch strings.ToLower(t) {
		case "human", "user":
			return "user"
		case "ai", "assistant":
			return "assistant"
		case "system":
			return "system"
		case "tool", "function":
			return "tool"
		}
	}
	return ""
}

func messageContent(m map[string]any) string {
	if s, ok := m["content"].(string); ok {
		return s
	}
	if parts, ok := m["content"].([]any); ok {
		return joinContentParts(parts)
	}
	if parts, ok := m["parts"].([]any); ok {
		return joinContentParts(parts)
	}
	if data, ok := m["data"].(map[string]any); ok {
		return messageContent(data)
	}
	return ""
}

func joinContentParts(parts []any) string {
	var out []string
	for _, p := range parts {
		if s, ok := p.(string); ok && s != "" {
			out = append(out, s)
			continue
		}
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		if t, ok := pm["text"].(string); ok && t != "" {
			out = append(out, t)
		} else if c, ok := pm["content"].(string); ok && c != "" {
			out = append(out, c)
		}
	}
	return strings.Join(out, "\n")
}

// extractMessages pulls a slice of normalized {role, content} messages from a list or map.
func extractMessages(v any) []map[string]any {
	list := unwrapMessageList(v)
	var out []map[string]any
	for _, item := range list {
		if sub, ok := item.([]any); ok {
			out = append(out, extractMessages(sub)...)
			continue
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if nm, ok := normalizeMessage(m); ok {
			out = append(out, nm)
		}
	}
	return out
}

func unwrapMessageList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case map[string]any:
		if list, ok := x["messages"].([]any); ok {
			return list
		}
	case string:
		var list []any
		if json.Unmarshal([]byte(x), &list) == nil {
			return list
		}
	}
	return nil
}

func lastMessageWithRole(msgs []map[string]any, role string) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if r, _ := msgs[i]["role"].(string); r == role {
			if c, _ := msgs[i]["content"].(string); c != "" {
				return c
			}
		}
	}
	return ""
}

// extractText extracts a text string from v (string, message list, or map with preferred keys).
func extractText(v any, preferredRole string, keys ...string) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if msgs := extractMessages(v); len(msgs) > 0 {
		if s := lastMessageWithRole(msgs, preferredRole); s != "" {
			return s
		}
	}
	if m, ok := v.(map[string]any); ok {
		return extractFromMap(m, preferredRole, keys)
	}
	b, err := schema.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func extractFromMap(m map[string]any, preferredRole string, keys []string) string {
	for _, k := range keys {
		if val, ok := m[k]; ok && val != nil {
			if s, ok := val.(string); ok {
				return s
			}
			if sub := extractText(val, preferredRole); sub != "" {
				return sub
			}
		}
	}
	if gens, ok := m["generations"].([]any); ok {
		if s := extractGenerationText(gens); s != "" {
			return s
		}
	}
	if len(m) == 0 {
		return ""
	}
	b, err := schema.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

func extractGenerationText(gens []any) string {
	for _, g := range gens {
		if sub, ok := g.([]any); ok {
			if s := extractGenerationText(sub); s != "" {
				return s
			}
			continue
		}
		gm, ok := g.(map[string]any)
		if !ok {
			continue
		}
		if t, ok := gm["text"].(string); ok && t != "" {
			return t
		}
		if msg, ok := gm["message"].(map[string]any); ok {
			if c := messageContent(msg); c != "" {
				return c
			}
		}
	}
	return ""
}

// doHTTP executes req and returns the response body or a descriptive error.
func doHTTP(req *http.Request) ([]byte, error) {
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 200 {
			snippet = snippet[:200] + "..."
		}
		return nil, fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, req.URL.Redacted(), snippet)
	}
	return body, nil
}

// decodeObjects parses raw bytes as a JSON array, a JSON object with wrapperKey array,
// a single JSON object, or JSONL (one JSON object per line).
func decodeObjects(data []byte, wrapperKey, where string) ([]json.RawMessage, []string) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, []string{fmt.Sprintf("%s: invalid JSON array (%v)", where, err)}
		}
		return items, nil
	}
	if items, ok := trySingleOrWrapped(trimmed, wrapperKey); ok {
		return items, nil
	}
	return decodeJSONLObjects(data, where)
}

func trySingleOrWrapped(trimmed []byte, wrapperKey string) ([]json.RawMessage, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil {
		return nil, false
	}
	if wrapperKey != "" {
		if raw, ok := obj[wrapperKey]; ok {
			var items []json.RawMessage
			if json.Unmarshal(raw, &items) == nil {
				return items, true
			}
		}
	}
	return []json.RawMessage{trimmed}, true
}

func decodeJSONLObjects(data []byte, where string) ([]json.RawMessage, []string) {
	var items []json.RawMessage
	var errs []string
	for i, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(bytes.TrimSuffix(line, []byte("\r")))
		if len(line) == 0 {
			continue
		}
		if !json.Valid(line) {
			errs = append(errs, fmt.Sprintf("%s:%d: invalid JSON", where, i+1))
			continue
		}
		items = append(items, json.RawMessage(line))
	}
	return items, errs
}
