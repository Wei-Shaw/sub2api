package websearch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"unicode/utf8"
)

const (
	tinyFishSearchEndpoint = "https://api.search.tinyfish.ai/"
	tinyFishProviderName   = "tinyfish"
	// tinyFishClientName identifies sub2api traffic to TinyFish.
	tinyFishClientName = "sub2api"
	// tinyFishMaxQueryLen is the API's query limit, in characters.
	tinyFishMaxQueryLen = 2000
)

// tinyFishSearchURL is pre-parsed at init time; url.Parse cannot fail on a constant literal.
var tinyFishSearchURL, _ = url.Parse(tinyFishSearchEndpoint) //nolint:errcheck

// TinyFishProvider implements web search via the TinyFish Search API.
type TinyFishProvider struct {
	apiKey     string
	httpClient *http.Client
}

// NewTinyFishProvider creates a TinyFish provider.
// The caller is responsible for configuring the http.Client with proxy/timeouts.
func NewTinyFishProvider(apiKey string, httpClient *http.Client) *TinyFishProvider {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &TinyFishProvider{apiKey: apiKey, httpClient: httpClient}
}

func (t *TinyFishProvider) Name() string { return tinyFishProviderName }

func (t *TinyFishProvider) Search(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	maxResults := req.MaxResults
	if maxResults <= 0 {
		maxResults = defaultMaxResults
	}

	// The API has no result-count parameter, so the list is trimmed below.
	u := *tinyFishSearchURL // copy the pre-parsed URL
	q := u.Query()
	query := req.Query
	if utf8.RuneCountInString(query) > tinyFishMaxQueryLen {
		query = string([]rune(query)[:tinyFishMaxQueryLen])
	}
	q.Set("query", query)
	u.RawQuery = q.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("tinyfish: build request: %w", err)
	}
	httpReq.Header.Set("X-API-Key", t.apiKey)
	httpReq.Header.Set("X-TF-Client-Name", tinyFishClientName)
	httpReq.Header.Set("Accept", "application/json")

	resp, err := t.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("tinyfish: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return nil, fmt.Errorf("tinyfish: read body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tinyfish: status %d: %s", resp.StatusCode, truncateBody(body))
	}

	var raw tinyFishResponse
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("tinyfish: decode response: %w", err)
	}

	// A 200 without "results" is an error body, not an empty result set.
	if raw.Results == nil {
		return nil, fmt.Errorf("tinyfish: unexpected response: %s", truncateBody(body))
	}

	results := make([]SearchResult, 0, min(maxResults, len(*raw.Results)))
	for _, r := range *raw.Results {
		if len(results) == maxResults {
			break
		}
		if r.URL == "" { // a result without a link is unusable as a citation
			continue
		}
		results = append(results, SearchResult{
			URL:     r.URL,
			Title:   r.Title,
			Snippet: r.Snippet,
			PageAge: r.Date,
		})
	}

	return &SearchResponse{Results: results, Query: req.Query}, nil
}

// tinyFishResponse is the minimal structure of the TinyFish Search response.
type tinyFishResponse struct {
	Results *[]tinyFishResult `json:"results"`
}

type tinyFishResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
	Date    string `json:"date"`
}
