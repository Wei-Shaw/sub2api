package websearch

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func searchAPITestClient(status int, body string, seen *http.Request) *http.Client {
	return &http.Client{Transport: exaRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		*seen = *r
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	})}
}

func TestSearchAPIProvider_Name(t *testing.T) {
	require.Equal(t, "searchapi", NewSearchAPIProvider("key", nil).Name())
}

func TestManagerBuildsSearchAPIProvider(t *testing.T) {
	p := (&Manager{}).buildProvider(ProviderConfig{Type: ProviderTypeSearchAPI, APIKey: "k"}, nil)
	require.IsType(t, &SearchAPIProvider{}, p)
}

func TestSearchAPIProvider_Search(t *testing.T) {
	var seen http.Request
	resp := `{"search_metadata":{"status":"Success"},"organic_results":[` +
		`{"position":1,"title":"Go","link":"https://go.dev","domain":"go.dev","snippet":"Go is a language.","date":"Oct 1, 2026"},` +
		`{"position":2,"title":"Example","link":"https://www.google.com/goto?url=abc","domain":"example.com","snippet":"An example."},` +
		`{"position":3,"title":"Third","link":"https://third.example","snippet":"Trimmed."}]}`
	p := NewSearchAPIProvider("sa-key", searchAPITestClient(http.StatusOK, resp, &seen))

	out, err := p.Search(context.Background(), SearchRequest{Query: "golang generics", MaxResults: 2})

	require.NoError(t, err)
	require.Equal(t, http.MethodGet, seen.Method)
	require.Equal(t, "www.searchapi.io", seen.URL.Host)
	require.Equal(t, "/api/v1/search", seen.URL.Path)
	require.Equal(t, "google", seen.URL.Query().Get("engine"))
	require.Equal(t, "golang generics", seen.URL.Query().Get("q"))
	require.False(t, seen.URL.Query().Has("num"))
	require.Equal(t, "Bearer sa-key", seen.Header.Get("Authorization"))

	require.Equal(t, "golang generics", out.Query)
	require.Equal(t, []SearchResult{
		{URL: "https://go.dev", Title: "Go", Snippet: "Go is a language.", PageAge: "Oct 1, 2026"},
		{URL: "https://www.google.com/goto?url=abc", Title: "Example", Snippet: "An example."},
	}, out.Results)
}

func TestSearchAPIProvider_SearchDefaultsMaxResults(t *testing.T) {
	var seen http.Request
	result := `{"title":"t","link":"https://example.com","snippet":"s"}`
	body := `{"organic_results":[` + strings.TrimSuffix(strings.Repeat(result+",", 10), ",") + `]}`
	p := NewSearchAPIProvider("k", searchAPITestClient(http.StatusOK, body, &seen))

	out, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.NoError(t, err)
	require.Len(t, out.Results, defaultMaxResults)
}

func TestSearchAPIProvider_SearchNoResults(t *testing.T) {
	for name, body := range map[string]string{
		"no results error": `{"search_metadata":{"status":"Success"},"error":"Google didn't return any results."}`,
		"empty success":    `{"search_metadata":{"status":"Success"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var seen http.Request
			p := NewSearchAPIProvider("k", searchAPITestClient(http.StatusOK, body, &seen))

			out, err := p.Search(context.Background(), SearchRequest{Query: "q"})

			require.NoError(t, err)
			require.Empty(t, out.Results)
		})
	}
}

func TestSearchAPIProvider_SearchErrorOn200(t *testing.T) {
	var seen http.Request
	p := NewSearchAPIProvider("k", searchAPITestClient(http.StatusOK, `{"error":"Something went wrong."}`, &seen))

	_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.EqualError(t, err, "searchapi: Something went wrong.")
}

func TestSearchAPIProvider_SearchHTTPError(t *testing.T) {
	var seen http.Request
	p := NewSearchAPIProvider("bad", searchAPITestClient(http.StatusUnauthorized, `{"error":"Invalid API key."}`, &seen))

	_, err := p.Search(context.Background(), SearchRequest{Query: "q"})

	require.ErrorContains(t, err, "searchapi: status 401")
	require.ErrorContains(t, err, "Invalid API key.")
}
