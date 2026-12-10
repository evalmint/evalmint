package importers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/evalmint/evalmint/internal/schema"
)

const defaultLangfuseBaseURL = "https://cloud.langfuse.com"

// Langfuse imports traces from local Langfuse JSON/JSONL exports or from the Langfuse
// public HTTP API (when path is langfuse://... or an http(s):// URL).
type Langfuse struct{}

// Name is the format name.
func (Langfuse) Name() string { return "langfuse" }

type lfTrace struct {
	ID           string            `json:"id"`
	Timestamp    string            `json:"timestamp"`
	Name         string            `json:"name"`
	Input        any               `json:"input"`
	Output       any               `json:"output"`
	Latency      *float64          `json:"latency"`
	LatencyMs    *float64          `json:"latencyMs"`
	TotalCost    *float64          `json:"totalCost"`
	Metadata     map[string]any    `json:"metadata"`
	Tags         []string          `json:"tags"`
	Observations []json.RawMessage `json:"observations"`
}

type lfObservation struct {
	ID                  string         `json:"id"`
	ParentObservationID string         `json:"parentObservationId"`
	Type                string         `json:"type"`
	Name                string         `json:"name"`
	Model               string         `json:"model"`
	Input               any            `json:"input"`
	Output              any            `json:"output"`
	Level               string         `json:"level"`
	StatusMessage       string         `json:"statusMessage"`
	CalculatedTotalCost *float64       `json:"calculatedTotalCost"`
	Usage               *lfUsage       `json:"usage"`
	UsageDetails        map[string]int `json:"usageDetails"`
	Metadata            map[string]any `json:"metadata"`
}

type lfUsage struct {
	Input            *int `json:"input"`
	Output           *int `json:"output"`
	PromptTokens     *int `json:"promptTokens"`
	CompletionTokens *int `json:"completionTokens"`
}

// Load reads Langfuse traces from a local JSON/JSONL file or fetches them over HTTP.
func (l Langfuse) Load(path string) (*Result, error) {
	var raws []json.RawMessage
	var errs []string
	var apiBase, pubKey, secKey string
	var err error

	switch {
	case strings.HasPrefix(path, "langfuse://"):
		apiBase, pubKey, secKey, raws, errs, err = fetchLangfuseURI(path)
	case isHTTPURL(path):
		apiBase, pubKey, secKey, raws, errs, err = fetchLangfuseURL(path)
	default:
		var data []byte
		data, err = os.ReadFile(path)
		if err == nil {
			raws, errs = decodeObjects(data, "data", path)
		}
	}
	if err != nil {
		return nil, err
	}

	res := &Result{Errors: errs}
	seen := map[string]bool{}
	for i, raw := range raws {
		where := fmt.Sprintf("%s[%d]", path, i)
		var lt lfTrace
		if err := json.Unmarshal(raw, &lt); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: invalid Langfuse trace (%v)", where, err))
			continue
		}
		if apiBase != "" && needsObservationFetch(lt.Observations) {
			if err := hydrateLangfuseTrace(apiBase, pubKey, secKey, &lt); err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", where, err))
			}
		}
		tr := buildLFTrace(lt)
		addTrace(res, seen, tr, l.Name(), where)
	}
	return res, nil
}

func langfuseEnvBaseURL() string {
	for _, k := range []string{"LANGFUSE_BASE_URL", "LANGFUSE_HOST"} {
		if v := strings.TrimRight(os.Getenv(k), "/"); v != "" {
			return v
		}
	}
	return defaultLangfuseBaseURL
}

func fetchLangfuseURI(uri string) (string, string, string, []json.RawMessage, []string, error) {
	pub := os.Getenv("LANGFUSE_PUBLIC_KEY")
	sec := os.Getenv("LANGFUSE_SECRET_KEY")
	if pub == "" || sec == "" {
		return "", "", "", nil, nil, fmt.Errorf("langfuse: LANGFUSE_PUBLIC_KEY and LANGFUSE_SECRET_KEY must be set")
	}
	u, err := url.Parse(uri)
	if err != nil {
		return "", "", "", nil, nil, fmt.Errorf("langfuse: invalid URI %q: %w", uri, err)
	}
	base := langfuseEnvBaseURL()
	reqURL := base + "/api/public/traces"
	if u.RawQuery != "" {
		reqURL += "?" + u.RawQuery
	}
	raws, warns, err := fetchLangfusePages(reqURL, pub, sec)
	return base, pub, sec, raws, warns, err
}

func fetchLangfuseURL(rawURL string) (string, string, string, []json.RawMessage, []string, error) {
	pub := os.Getenv("LANGFUSE_PUBLIC_KEY")
	sec := os.Getenv("LANGFUSE_SECRET_KEY")
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", "", nil, nil, fmt.Errorf("langfuse: invalid URL %q: %w", rawURL, err)
	}
	base := u.Scheme + "://" + u.Host
	if strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/api/public/traces") {
		raws, warns, err := fetchLangfusePages(rawURL, pub, sec)
		return base, pub, sec, raws, warns, err
	}
	body, err := doLangfuseGET(rawURL, pub, sec)
	if err != nil {
		return "", "", "", nil, nil, err
	}
	raws, errs := decodeObjects(body, "data", rawURL)
	return base, pub, sec, raws, errs, nil
}

func doLangfuseGET(rawURL, pub, sec string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if pub != "" || sec != "" {
		req.SetBasicAuth(pub, sec)
	}
	return doHTTP(req)
}

func fetchLangfusePages(baseURL, pub, sec string) ([]json.RawMessage, []string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, nil, err
	}
	var all []json.RawMessage
	startPage := parsePositiveInt(u.Query().Get("page"), 1)
	const maxPages = 100
	for page := startPage; page < startPage+maxPages; page++ {
		q := u.Query()
		if page > startPage || q.Get("page") != "" {
			q.Set("page", strconv.Itoa(page))
		}
		u.RawQuery = q.Encode()
		body, err := doLangfuseGET(u.String(), pub, sec)
		if err != nil {
			return nil, nil, err
		}
		var resp struct {
			Data []json.RawMessage `json:"data"`
			Meta struct {
				Page       int `json:"page"`
				TotalPages int `json:"totalPages"`
			} `json:"meta"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, nil, fmt.Errorf("langfuse: invalid traces response: %w", err)
		}
		all = append(all, resp.Data...)
		if resp.Meta.TotalPages == 0 || page >= resp.Meta.TotalPages || len(resp.Data) == 0 {
			return all, nil, nil
		}
	}
	// There were more pages than the cap allowed: don't silently drop the rest.
	warn := fmt.Sprintf("langfuse: stopped after %d pages; results may be truncated — narrow the query (e.g. by date) or raise the page size", maxPages)
	return all, []string{warn}, nil
}

// needsObservationFetch reports whether observations are ID strings rather than objects.
func needsObservationFetch(obs []json.RawMessage) bool {
	if len(obs) == 0 {
		return false
	}
	trimmed := strings.TrimSpace(string(obs[0]))
	return len(trimmed) > 0 && trimmed[0] == '"'
}

func hydrateLangfuseTrace(apiBase, pub, sec string, lt *lfTrace) error {
	if lt.ID == "" {
		return nil
	}
	detailURL := apiBase + "/api/public/traces/" + url.PathEscape(lt.ID)
	body, err := doLangfuseGET(detailURL, pub, sec)
	if err != nil {
		return fmt.Errorf("fetch observations for trace %s: %w", lt.ID, err)
	}
	var full lfTrace
	if err := json.Unmarshal(body, &full); err != nil {
		return fmt.Errorf("decode observations for trace %s: %w", lt.ID, err)
	}
	if len(full.Observations) > 0 {
		lt.Observations = full.Observations
	}
	return nil
}

func buildLFTrace(lt lfTrace) *schema.Trace {
	tr := &schema.Trace{
		ID:        lt.ID,
		Input:     extractText(lt.Input, "user", "input", "query", "question", "prompt", "user_input"),
		Output:    extractText(lt.Output, "assistant", "output", "response", "answer", "content", "text"),
		Messages:  extractMessages(lt.Input),
		Timestamp: lt.Timestamp,
		CostUSD:   lt.TotalCost,
		Metadata:  lfMetadata(lt),
	}
	if lt.LatencyMs != nil {
		tr.LatencyMs = lt.LatencyMs
	} else if lt.Latency != nil {
		ms := *lt.Latency * 1000
		tr.LatencyMs = &ms
	}
	applyLFObservations(tr, lt.Name, decodeLFObservations(lt.Observations))
	return tr
}

func decodeLFObservations(raws []json.RawMessage) []lfObservation {
	var out []lfObservation
	for _, raw := range raws {
		var obs lfObservation
		if json.Unmarshal(raw, &obs) == nil && obs.Type != "" {
			out = append(out, obs)
		}
	}
	return out
}

func applyLFObservations(tr *schema.Trace, traceName string, obsList []lfObservation) {
	var sumCost float64
	var hasCost bool
	var sumIn, sumOut int
	var hasIn, hasOut bool

	for _, obs := range obsList {
		if obs.CalculatedTotalCost != nil {
			sumCost += *obs.CalculatedTotalCost
			hasCost = true
		}
		if strings.EqualFold(obs.Type, "GENERATION") {
			applyLFGeneration(tr, obs, &sumIn, &sumOut, &hasIn, &hasOut)
		} else if isLFToolObs(obs, traceName) {
			tr.ToolCalls = append(tr.ToolCalls, lfToolCall(obs))
		}
	}
	if tr.CostUSD == nil && hasCost {
		tr.CostUSD = &sumCost
	}
	if hasIn {
		tr.InputTokens = &sumIn
	}
	if hasOut {
		tr.OutputTokens = &sumOut
	}
}

func applyLFGeneration(tr *schema.Trace, obs lfObservation, sumIn, sumOut *int, hasIn, hasOut *bool) {
	if tr.Model == "" && obs.Model != "" {
		tr.Model = obs.Model
	}
	if tr.Input == "" {
		tr.Input = extractText(obs.Input, "user", "input", "query", "prompt")
	}
	if len(tr.Messages) == 0 {
		tr.Messages = extractMessages(obs.Input)
	}
	if tr.Output == "" {
		tr.Output = extractText(obs.Output, "assistant", "output", "response", "content")
	}
	if in, ok := lfObsInputTokens(obs); ok {
		*sumIn += in
		*hasIn = true
	}
	if out, ok := lfObsOutputTokens(obs); ok {
		*sumOut += out
		*hasOut = true
	}
}

func lfObsInputTokens(obs lfObservation) (int, bool) {
	if obs.Usage != nil {
		if obs.Usage.Input != nil {
			return *obs.Usage.Input, true
		}
		if obs.Usage.PromptTokens != nil {
			return *obs.Usage.PromptTokens, true
		}
	}
	if v, ok := obs.UsageDetails["input"]; ok {
		return v, true
	}
	return 0, false
}

func lfObsOutputTokens(obs lfObservation) (int, bool) {
	if obs.Usage != nil {
		if obs.Usage.Output != nil {
			return *obs.Usage.Output, true
		}
		if obs.Usage.CompletionTokens != nil {
			return *obs.Usage.CompletionTokens, true
		}
	}
	if v, ok := obs.UsageDetails["output"]; ok {
		return v, true
	}
	return 0, false
}

func isLFToolObs(obs lfObservation, traceName string) bool {
	if strings.TrimSpace(obs.Name) == "" {
		return false
	}
	if strings.EqualFold(obs.Type, "TOOL") {
		return true
	}
	if !strings.EqualFold(obs.Type, "SPAN") {
		return false
	}
	if obs.ParentObservationID != "" || obs.Name != traceName {
		return true
	}
	if t, _ := obs.Metadata["type"].(string); strings.EqualFold(t, "tool") {
		return true
	}
	return false
}

func lfToolCall(obs lfObservation) schema.ToolCall {
	return schema.ToolCall{
		Name:      obs.Name,
		Arguments: toArgsMap(obs.Input),
		Result:    toResultPtr(obs.Output),
		Error:     strings.EqualFold(obs.Level, "ERROR"),
	}
}

func lfMetadata(lt lfTrace) map[string]any {
	out := map[string]any{}
	for k, v := range lt.Metadata {
		out[k] = v
	}
	if len(lt.Tags) > 0 {
		out["tags"] = lt.Tags
	}
	return out
}
