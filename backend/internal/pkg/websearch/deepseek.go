package websearch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	deepseekSearchEndpoint = "https://api.deepseek.com/v1/tools/search"
	deepseekProviderName   = "deepseek"
	deepseekMaxCount       = 50
	// deepseekMaxQueryRunes is the API's query limit, counted in Unicode characters.
	deepseekMaxQueryRunes = 128
)

// DeepseekProvider implements web search via the DeepSeek Search API
// (POST /v1/tools/search, bearer-token authenticated).
type DeepseekProvider struct {
	apiKey     string
	httpClient *http.Client
}

// NewDeepseekProvider creates a DeepSeek Search provider.
// The caller is responsible for configuring the http.Client with proxy/timeouts.
func NewDeepseekProvider(apiKey string, httpClient *http.Client) *DeepseekProvider {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &DeepseekProvider{apiKey: apiKey, httpClient: httpClient}
}

func (d *DeepseekProvider) Name() string { return deepseekProviderName }

func (d *DeepseekProvider) Search(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	count := req.MaxResults
	if count <= 0 {
		count = defaultMaxResults
	}
	if count > deepseekMaxCount {
		count = deepseekMaxCount
	}

	payload := deepseekRequest{
		Query: truncateRunes(strings.TrimSpace(req.Query), deepseekMaxQueryRunes),
		Count: count,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("deepseek: encode request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, deepseekSearchEndpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("deepseek: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+d.apiKey)

	resp, err := d.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("deepseek: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return nil, fmt.Errorf("deepseek: read body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("deepseek: status %d: %s", resp.StatusCode, deepseekErrorDetail(body))
	}

	var raw deepseekResponse
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("deepseek: decode response: %w", err)
	}

	results := make([]SearchResult, 0, len(raw.Results))
	for _, r := range raw.Results {
		// Prefer the model-oriented summary (600-800 chars); fall back to the
		// short UI snippet when the API omits the summary.
		snippet := r.Summary
		if snippet == "" {
			snippet = r.Snippet
		}
		results = append(results, SearchResult{
			URL:     r.URL,
			Title:   r.Title,
			Snippet: snippet,
			PageAge: r.Date,
		})
	}

	return &SearchResponse{Results: results, Query: req.Query}, nil
}

// deepseekErrorDetail extracts the message from the OpenAI-compatible error
// envelope the API returns, falling back to a truncated raw body.
func deepseekErrorDetail(body []byte) string {
	var errResp struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &errResp) == nil && strings.TrimSpace(errResp.Error.Message) != "" {
		return errResp.Error.Message
	}
	return truncateBody(body)
}

// truncateRunes truncates s to at most max runes (DeepSeek counts query length
// in Unicode characters, not bytes).
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

type deepseekRequest struct {
	Query string `json:"query"`
	Count int    `json:"count"`
}

type deepseekResponse struct {
	Results []deepseekResult `json:"results"`
}

type deepseekResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
	Summary string `json:"summary"`
	Date    string `json:"date"`
}
