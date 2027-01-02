package websearch

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestTinyFishProvider_Name(t *testing.T) {
	require.Equal(t, "tinyfish", NewTinyFishProvider("key", nil).Name())
}

func TestManagerBuildsTinyFishProvider(t *testing.T) {
	p := (&Manager{}).buildProvider(ProviderConfig{Type: ProviderTypeTinyFish, APIKey: "k"}, nil)
	require.IsType(t, &TinyFishProvider{}, p)
}

func TestTinyFishProvider_Search(t *testing.T) {
	var seen http.Request
	resp := `{"query":"golang generics & more","results":[` +
		`{"position":1,"site_name":"go.dev","title":"Go","url":"https://go.dev","snippet":"Go is a language.","date":"2026-10-01"},` +
		`{"position":2,"site_name":"example.com","title":"No URL","snippet":"Skipped."},` +
		`{"position":3,"site_name":"example.com","title":"Example","url":"https://example.com","snippet":"An example."},` +
		`{"position":4,"title":"Third","url":"https://third.example","snippet":"Trimmed."}],"total_results":4,"page":0}`
	p := NewTinyFishProvider("tf-key", searchAPITestClient(http.StatusOK, resp, &seen))

	out, err := p.Search(context.Background(), SearchRequest{Query: "golang generics & more", MaxResults: 2})

	require.NoError(t, err)
	require.Equal(t, http.MethodGet, seen.Method)
	require.Equal(t, "api.search.tinyfish.ai", seen.URL.Host)
	require.Equal(t, "/", seen.URL.Path)
	require.Equal(t, url.Values{"query": {"golang generics & more"}}, seen.URL.Query())
	require.Equal(t, "tf-key", seen.Header.Get("X-API-Key"))
	require.Equal(t, "sub2api", seen.Header.Get("X-TF-Client-Name"))
	require.Empty(t, seen.Header.Get("Authorization"))

	require.Equal(t, "golang generics & more", out.Query)
	require.Equal(t, []SearchResult{
		{URL: "https://go.dev", Title: "Go", Snippet: "Go is a language.", PageAge: "2026-10-01"},
		{URL: "https://example.com", Title: "Example", Snippet: "An example."},
	}, out.Results)
}

func TestTinyFishProvider_SearchDefaultsMaxResults(t *testing.T) {
	var seen http.Request
	result := `{"title":"t","url":"https://example.com","snippet":"s"}`
	body := `{"results":[` + strings.TrimSuffix(strings.Repeat(result+",", 10), ",") + `]}`
	p := NewTinyFishProvider("k", searchAPITestClient(http.StatusOK, body, &seen))

	out, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.NoError(t, err)
	require.Len(t, out.Results, defaultMaxResults)
}

func TestTinyFishProvider_SearchNoResults(t *testing.T) {
	for name, body := range map[string]string{
		"empty list": `{"query":"q","results":[],"total_results":0,"page":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			var seen http.Request
			p := NewTinyFishProvider("k", searchAPITestClient(http.StatusOK, body, &seen))

			out, err := p.Search(context.Background(), SearchRequest{Query: "q"})

			require.NoError(t, err)
			require.Empty(t, out.Results)
		})
	}
}

func TestTinyFishProvider_SearchHTTPError(t *testing.T) {
	var seen http.Request
	p := NewTinyFishProvider("bad", searchAPITestClient(http.StatusUnauthorized, `{"error":"Invalid API key"}`, &seen))

	_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.ErrorContains(t, err, "tinyfish: status 401")
	require.ErrorContains(t, err, "Invalid API key")
}

func TestTinyFishProvider_SearchBadJSON(t *testing.T) {
	var seen http.Request
	p := NewTinyFishProvider("k", searchAPITestClient(http.StatusOK, `not json`, &seen))

	_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.ErrorContains(t, err, "tinyfish: decode response")
}

func TestTinyFishProvider_SearchServerErrorAndRedirect(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusBadGateway} {
		var seen http.Request
		p := NewTinyFishProvider("k", searchAPITestClient(status, `upstream`, &seen))

		_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

		require.ErrorContains(t, err, "tinyfish: status ")
	}
}

func TestTinyFishProvider_SearchMissingResultsIsAnError(t *testing.T) {
	for _, body := range []string{`{"error":"Something went wrong."}`, `{"results":null}`} {
		var seen http.Request
		p := NewTinyFishProvider("k", searchAPITestClient(http.StatusOK, body, &seen))

		_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

		require.ErrorContains(t, err, "tinyfish: unexpected response")
	}
}

func TestTinyFishProvider_SearchHugeMaxResults(t *testing.T) {
	var seen http.Request
	body := `{"results":[{"title":"t","url":"https://example.com","snippet":"s"}]}`
	p := NewTinyFishProvider("k", searchAPITestClient(http.StatusOK, body, &seen))

	out, err := p.Search(context.Background(), SearchRequest{Query: "q", MaxResults: math.MaxInt})

	require.NoError(t, err)
	require.Len(t, out.Results, 1)
}

func TestTinyFishProvider_SearchTruncatesLongQuery(t *testing.T) {
	var seen http.Request
	p := NewTinyFishProvider("k", searchAPITestClient(http.StatusOK, `{"results":[]}`, &seen))

	_, err := p.Search(context.Background(), SearchRequest{Query: strings.Repeat("搜", tinyFishMaxQueryLen+5)})

	require.NoError(t, err)
	sent := seen.URL.Query().Get("query")
	require.True(t, utf8.ValidString(sent))
	require.Equal(t, tinyFishMaxQueryLen, utf8.RuneCountInString(sent))
}
