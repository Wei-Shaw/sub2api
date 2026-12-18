package websearch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type deepseekRoundTripFunc func(*http.Request) (*http.Response, error)

func (f deepseekRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func deepseekTestClient(status int, body string, seen *http.Request, seenBody *[]byte) *http.Client {
	return &http.Client{Transport: deepseekRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		*seen = *r
		b, _ := io.ReadAll(r.Body)
		*seenBody = b
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	})}
}

func TestDeepseekProvider_Name(t *testing.T) {
	require.Equal(t, "deepseek", NewDeepseekProvider("key", nil).Name())
}

func TestManagerBuildsDeepseekProvider(t *testing.T) {
	p := (&Manager{}).buildProvider(ProviderConfig{Type: ProviderTypeDeepseek, APIKey: "k"}, nil)
	require.IsType(t, &DeepseekProvider{}, p)
}

func TestDeepseekProvider_Search(t *testing.T) {
	var seen http.Request
	var seenBody []byte
	resp := `{"results":[` +
		`{"title":"DeepSeek V4 released","url":"https://example.com/v4","snippet":"short ui blurb","summary":"long model-oriented summary","date":"2026-06-01T00:00:00+00:00"},` +
		`{"title":"No summary","url":"https://example.com/ns","snippet":"fallback snippet","summary":"","date":null}]}`
	p := NewDeepseekProvider("ds-key", deepseekTestClient(http.StatusOK, resp, &seen, &seenBody))

	out, err := p.Search(context.Background(), SearchRequest{Query: "deepseek v4", MaxResults: 3})

	require.NoError(t, err)
	require.Equal(t, http.MethodPost, seen.Method)
	require.Equal(t, "https://api.deepseek.com/v1/tools/search", seen.URL.String())
	require.Equal(t, "Bearer ds-key", seen.Header.Get("Authorization"))
	require.Equal(t, "application/json", seen.Header.Get("Content-Type"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(seenBody, &body))
	require.Equal(t, map[string]any{
		"query": "deepseek v4",
		"count": float64(3),
	}, body)

	require.Equal(t, "deepseek v4", out.Query)
	require.Equal(t, []SearchResult{
		{URL: "https://example.com/v4", Title: "DeepSeek V4 released", Snippet: "long model-oriented summary", PageAge: "2026-06-01T00:00:00+00:00"},
		{URL: "https://example.com/ns", Title: "No summary", Snippet: "fallback snippet"},
	}, out.Results)
}

func TestDeepseekProvider_SearchDefaultsCount(t *testing.T) {
	var seen http.Request
	var seenBody []byte
	p := NewDeepseekProvider("k", deepseekTestClient(http.StatusOK, `{"results":[]}`, &seen, &seenBody))

	_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(seenBody, &body))
	require.Equal(t, float64(defaultMaxResults), body["count"])
}

func TestDeepseekProvider_SearchClampsCount(t *testing.T) {
	var seen http.Request
	var seenBody []byte
	p := NewDeepseekProvider("k", deepseekTestClient(http.StatusOK, `{"results":[]}`, &seen, &seenBody))

	_, err := p.Search(context.Background(), SearchRequest{Query: "q", MaxResults: 100})

	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(seenBody, &body))
	require.Equal(t, float64(deepseekMaxCount), body["count"])
}

func TestDeepseekProvider_SearchTruncatesLongQuery(t *testing.T) {
	var seen http.Request
	var seenBody []byte
	// 200 CJK characters — truncation must count runes, not bytes.
	longQuery := strings.Repeat("深", 200)
	p := NewDeepseekProvider("k", deepseekTestClient(http.StatusOK, `{"results":[]}`, &seen, &seenBody))

	_, err := p.Search(context.Background(), SearchRequest{Query: "  " + longQuery + "  "})

	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(seenBody, &body))
	query, ok := body["query"].(string)
	require.True(t, ok)
	require.Equal(t, deepseekMaxQueryRunes, len([]rune(query)))
	require.Equal(t, strings.Repeat("深", deepseekMaxQueryRunes), query)
}

func TestDeepseekProvider_SearchHTTPError(t *testing.T) {
	var seen http.Request
	var seenBody []byte
	body := `{"error":{"message":"'count' must be between 1 and 50","type":"invalid_request_error","param":null,"code":"invalid_request_error"}}`
	p := NewDeepseekProvider("bad", deepseekTestClient(http.StatusBadRequest, body, &seen, &seenBody))

	_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.ErrorContains(t, err, "deepseek: status 400")
	require.ErrorContains(t, err, "'count' must be between 1 and 50")
}

func TestDeepseekProvider_SearchHTTPErrorNonJSON(t *testing.T) {
	var seen http.Request
	var seenBody []byte
	p := NewDeepseekProvider("bad", deepseekTestClient(http.StatusBadGateway, "<html>bad gateway</html>", &seen, &seenBody))

	_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.ErrorContains(t, err, "deepseek: status 502")
	require.ErrorContains(t, err, "<html>bad gateway</html>")
}
