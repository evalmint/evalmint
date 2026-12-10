package importers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/evalmint/evalmint/internal/schema"
)

const defaultLangSmithEndpoint = "https://api.smith.langchain.com"

// LangSmith imports traces from local LangSmith JSON/JSONL run exports or from the
// LangSmith HTTP API (when path is langsmith://<project> or an http(s):// URL).
type LangSmith struct{}

// Name is the format name.
func (LangSmith) Name() string { return "langsmith" }

type lsRun struct {
	ID               string         `json:"id"`
	TraceID          string         `json:"trace_id"`
	ParentRunID      string         `json:"parent_run_id"`
	Name             string         `json:"name"`
	RunType          string         `json:"run_type"`
	Inputs           any            `json:"inputs"`
	Outputs          any            `json:"outputs"`
	StartTime        string         `json:"start_time"`
	EndTime          string         `json:"end_time"`
	TotalCost        *float64       `json:"total_cost"`
	PromptTokens     *int           `json:"prompt_tokens"`
	CompletionTokens *int           `json:"completion_tokens"`
	Error            string         `json:"error"`
	Extra            map[string]any `json:"extra"`
	Tags             []string       `json:"tags"`
	ChildRuns        []lsRun        `json:"child_runs"`
}

// Load reads LangSmith runs from a local JSON/JSONL file or fetches them over HTTP.
func (l LangSmith) Load(path string) (*Result, error) {
	var raws []json.RawMessage
	var errs []string
	var err error
	switch {
	case strings.HasPrefix(path, "langsmith://"):
		raws, errs, err = fetchLangSmithURI(path)
	case isHTTPURL(path):
		raws, errs, err = fetchLangSmithURL(path)
	default:
		var data []byte
		data, err = os.ReadFile(path)
		if err == nil {
			raws, errs = decodeObjects(data, "runs", path)
		}
	}
	if err != nil {
		return nil, err
	}
	res := &Result{Errors: errs}
	runs := decodeLSRuns(raws, path, res)
	convertLSRuns(runs, l.Name(), path, res)
	return res, nil
}

func fetchLangSmithURI(uri string) ([]json.RawMessage, []string, error) {
	apiKey := os.Getenv("LANGSMITH_API_KEY")
	if apiKey == "" {
		return nil, nil, fmt.Errorf("langsmith: LANGSMITH_API_KEY is not set")
	}
	u, err := url.Parse(uri)
	if err != nil {
		return nil, nil, fmt.Errorf("langsmith: invalid URI %q: %w", uri, err)
	}
	endpoint := strings.TrimRight(os.Getenv("LANGSMITH_ENDPOINT"), "/")
	if endpoint == "" {
		endpoint = defaultLangSmithEndpoint
	}
	project := strings.Trim(u.Host+u.Path, "/")
	limit := parsePositiveInt(u.Query().Get("limit"), 100)
	var sessionIDs []string
	if project != "" {
		sid, err := resolveLangSmithSession(endpoint, apiKey, project)
		if err != nil {
			return nil, nil, err
		}
		sessionIDs = []string{sid}
	}
	return queryLangSmithRuns(endpoint+"/api/v1/runs/query", apiKey, sessionIDs, limit)
}

func fetchLangSmithURL(rawURL string) ([]json.RawMessage, []string, error) {
	apiKey := os.Getenv("LANGSMITH_API_KEY")
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, fmt.Errorf("langsmith: invalid URL %q: %w", rawURL, err)
	}
	if strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/runs/query") {
		limit := parsePositiveInt(u.Query().Get("limit"), 100)
		raws, warns, err := queryLangSmithRuns(rawURL, apiKey, nil, limit)
		return raws, warns, err
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	if apiKey != "" {
		req.Header.Set("x-api-key", apiKey)
	}
	body, err := doHTTP(req)
	if err != nil {
		return nil, nil, err
	}
	raws, errs := decodeObjects(body, "runs", rawURL)
	return raws, errs, nil
}

func resolveLangSmithSession(endpoint, apiKey, project string) (string, error) {
	reqURL := endpoint + "/api/v1/sessions?name=" + url.QueryEscape(project)
	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("x-api-key", apiKey)
	body, err := doHTTP(req)
	if err != nil {
		return "", fmt.Errorf("langsmith: resolve project %q: %w", project, err)
	}
	var sessions []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &sessions); err != nil {
		return "", fmt.Errorf("langsmith: invalid sessions response: %w", err)
	}
	if len(sessions) == 0 || sessions[0].ID == "" {
		return "", fmt.Errorf("langsmith: project %q not found", project)
	}
	return sessions[0].ID, nil
}

func queryLangSmithRuns(queryURL, apiKey string, sessionIDs []string, limit int) ([]json.RawMessage, []string, error) {
	var all []json.RawMessage
	cursor := ""
	const maxPages = 100
	for page := 0; page < maxPages; page++ {
		payload := map[string]any{"is_root": true, "limit": limit}
		if len(sessionIDs) > 0 {
			payload["session"] = sessionIDs
		}
		if cursor != "" {
			payload["cursor"] = cursor
		}
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		req, err := http.NewRequest(http.MethodPost, queryURL, bytes.NewReader(b))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		body, err := doHTTP(req)
		if err != nil {
			return nil, nil, err
		}
		var resp struct {
			Runs    []json.RawMessage `json:"runs"`
			Cursors map[string]string `json:"cursors"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, nil, fmt.Errorf("langsmith: invalid runs response: %w", err)
		}
		all = append(all, resp.Runs...)
		next := resp.Cursors["next"]
		if next == "" || len(resp.Runs) == 0 {
			return all, nil, nil
		}
		cursor = next
	}
	// The cursor still pointed to more runs after maxPages: don't silently drop them.
	warn := fmt.Sprintf("langsmith: stopped after %d pages; results may be truncated — narrow the query or raise the page limit", maxPages)
	return all, []string{warn}, nil
}

func parsePositiveInt(s string, fallback int) int {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return fallback
}

func decodeLSRuns(raws []json.RawMessage, where string, res *Result) []lsRun {
	var runs []lsRun
	for i, raw := range raws {
		var r lsRun
		if err := json.Unmarshal(raw, &r); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s[%d]: invalid LangSmith run (%v)", where, i, err))
			continue
		}
		runs = append(runs, r)
	}
	return runs
}

func convertLSRuns(runs []lsRun, source, where string, res *Result) {
	var roots []lsRun
	childrenByTrace := map[string][]lsRun{}
	rootByTrace := map[string]bool{}

	for _, r := range runs {
		if r.ParentRunID == "" {
			roots = append(roots, r)
			if r.TraceID != "" {
				rootByTrace[r.TraceID] = true
			}
		} else if r.TraceID != "" {
			childrenByTrace[r.TraceID] = append(childrenByTrace[r.TraceID], r)
		} else {
			roots = append(roots, r)
		}
	}
	// If a trace_id has only child runs (no root), promote the first run.
	for _, r := range runs {
		if r.TraceID != "" && !rootByTrace[r.TraceID] {
			rootByTrace[r.TraceID] = true
			roots = append(roots, r)
		}
	}

	seen := map[string]bool{}
	for i, root := range roots {
		var flatChildren []lsRun
		if root.TraceID != "" {
			for _, ch := range childrenByTrace[root.TraceID] {
				if ch.ID != root.ID {
					flatChildren = append(flatChildren, ch)
				}
			}
		}
		tr := buildLSTrace(root, flatChildren)
		loc := fmt.Sprintf("%s[%d]", where, i)
		addTrace(res, seen, tr, source, loc)
	}
}

func buildLSTrace(root lsRun, flatChildren []lsRun) *schema.Trace {
	id := root.ID
	if id == "" {
		id = root.TraceID
	}
	tr := &schema.Trace{
		ID:           id,
		Input:        extractText(root.Inputs, "user", "input", "question", "query", "prompt", "user_input"),
		Output:       extractText(root.Outputs, "assistant", "output", "answer", "response", "content", "text"),
		Messages:     extractMessages(root.Inputs),
		Model:        lsModel(root.Extra),
		Timestamp:    root.StartTime,
		LatencyMs:    latencyFromTimes(root.StartTime, root.EndTime),
		CostUSD:      root.TotalCost,
		InputTokens:  root.PromptTokens,
		OutputTokens: root.CompletionTokens,
		Metadata:     lsMetadata(root),
	}
	allChildren := collectLSDescendants(root.ChildRuns, flatChildren)
	applyLSChildren(tr, allChildren)
	return tr
}

func collectLSDescendants(nested, flat []lsRun) []lsRun {
	var out []lsRun
	var walk func(list []lsRun)
	walk = func(list []lsRun) {
		for _, r := range list {
			out = append(out, r)
			if len(r.ChildRuns) > 0 {
				walk(r.ChildRuns)
			}
		}
	}
	walk(nested)
	walk(flat)
	return out
}

func applyLSChildren(tr *schema.Trace, children []lsRun) {
	var sumCost float64
	var hasCost bool
	var sumIn, sumOut int
	var hasIn, hasOut bool

	for _, ch := range children {
		if strings.EqualFold(ch.RunType, "tool") {
			tr.ToolCalls = append(tr.ToolCalls, lsToolCall(ch))
		}
		if tr.Model == "" {
			tr.Model = lsModel(ch.Extra)
		}
		if ch.TotalCost != nil {
			sumCost += *ch.TotalCost
			hasCost = true
		}
		if ch.PromptTokens != nil {
			sumIn += *ch.PromptTokens
			hasIn = true
		}
		if ch.CompletionTokens != nil {
			sumOut += *ch.CompletionTokens
			hasOut = true
		}
	}
	if tr.CostUSD == nil && hasCost {
		tr.CostUSD = &sumCost
	}
	if tr.InputTokens == nil && hasIn {
		tr.InputTokens = &sumIn
	}
	if tr.OutputTokens == nil && hasOut {
		tr.OutputTokens = &sumOut
	}
}

func lsToolCall(r lsRun) schema.ToolCall {
	args := toArgsMap(r.Inputs)
	if len(args) == 1 {
		if raw, ok := args["input"].(string); ok {
			var parsed map[string]any
			if json.Unmarshal([]byte(raw), &parsed) == nil && parsed != nil {
				args = parsed
			}
		}
	}
	var res *string
	if m, ok := r.Outputs.(map[string]any); ok {
		if v, exists := m["output"]; exists {
			res = toResultPtr(v)
		} else {
			res = toResultPtr(m)
		}
	} else {
		res = toResultPtr(r.Outputs)
	}
	return schema.ToolCall{
		Name:      r.Name,
		Arguments: args,
		Result:    res,
		Error:     strings.TrimSpace(r.Error) != "",
	}
}

func lsModel(extra map[string]any) string {
	if extra == nil {
		return ""
	}
	if meta, ok := extra["metadata"].(map[string]any); ok {
		if s := attrStr(meta, "ls_model_name", "model_name", "model"); s != "" {
			return s
		}
	}
	if inv, ok := extra["invocation_params"].(map[string]any); ok {
		if s := attrStr(inv, "model_name", "model"); s != "" {
			return s
		}
	}
	return ""
}

func lsMetadata(r lsRun) map[string]any {
	out := map[string]any{}
	if meta, ok := r.Extra["metadata"].(map[string]any); ok {
		for k, v := range meta {
			out[k] = v
		}
	}
	if len(r.Tags) > 0 {
		out["tags"] = r.Tags
	}
	return out
}
