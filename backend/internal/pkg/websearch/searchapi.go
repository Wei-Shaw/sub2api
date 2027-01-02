package websearch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

const (
	searchAPISearchEndpoint = "https://www.searchapi.io/api/v1/search"
	searchAPIProviderName   = "searchapi"
	searchAPIEngine         = "google"
	// searchAPINoResultsError is returned with HTTP 200 when Google has nothing for the query.
	searchAPINoResultsError = "Google didn't return any results."
)

// searchAPISearchURL is pre-parsed at init time; url.Parse cannot fail on a constant literal.
var searchAPISearchURL, _ = url.Parse(searchAPISearchEndpoint) //nolint:errcheck

// SearchAPIProvider implements web search via the SearchApi Google Search API.
type SearchAPIProvider struct {
	apiKey     string
	httpClient *http.Client
}

// NewSearchAPIProvider creates a SearchApi provider.
// The caller is responsible for configuring the http.Client with proxy/timeouts.
func NewSearchAPIProvider(apiKey string, httpClient *http.Client) *SearchAPIProvider {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &SearchAPIProvider{apiKey: apiKey, httpClient: httpClient}
}

func (s *SearchAPIProvider) Name() string { return searchAPIProviderName }

func (s *SearchAPIProvider) Search(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	maxResults := req.MaxResults
	if maxResults <= 0 {
		maxResults = defaultMaxResults
	}

	// Google returns at most one page of up to 10 results and no longer honors a
	// result count, so none is sent and the list is trimmed below.
	u := *searchAPISearchURL // copy the pre-parsed URL
	q := u.Query()
	q.Set("engine", searchAPIEngine)
	q.Set("q", req.siteQuery("*", "-"))
	u.RawQuery = q.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("searchapi: build request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+s.apiKey)
	httpReq.Header.Set("Accept", "application/json")

	resp, err := s.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("searchapi: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return nil, fmt.Errorf("searchapi: read body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("searchapi: status %d: %s", resp.StatusCode, truncateBody(body))
	}

	var raw searchAPIResponse
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("searchapi: decode response: %w", err)
	}
	// An empty result set comes back as 200 with a "no results" error; any other error is a failure.
	if raw.Error != "" && raw.Error != searchAPINoResultsError {
		return nil, fmt.Errorf("searchapi: %s", raw.Error)
	}

	organic := raw.OrganicResults
	if len(organic) > maxResults && !req.limitsDomains() {
		organic = organic[:maxResults]
	}
	results := make([]SearchResult, 0, len(organic))
	for _, r := range organic {
		results = append(results, SearchResult{
			URL:     r.Link,
			Title:   r.Title,
			Snippet: r.Snippet,
			PageAge: r.Date,
		})
	}

	return &SearchResponse{Results: results, Query: req.Query}, nil
}

// searchAPIResponse is the minimal structure of the SearchApi Google Search response.
type searchAPIResponse struct {
	OrganicResults []searchAPIResult `json:"organic_results"`
	Error          string            `json:"error"`
}

type searchAPIResult struct {
	Title   string `json:"title"`
	Link    string `json:"link"`
	Snippet string `json:"snippet"`
	Date    string `json:"date"`
}
