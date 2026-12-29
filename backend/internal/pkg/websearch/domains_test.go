package websearch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFilterResults(t *testing.T) {
	for _, tt := range []struct {
		name             string
		allowed, blocked []string
		url              string
		kept             bool
	}{
		{"no lists", nil, nil, "https://any.example/", true},
		{"allowed host", []string{"example.com"}, nil, "https://example.com", true},
		{"allowed subdomain", []string{"example.com"}, nil, "https://docs.EXAMPLE.com/a", true},
		{"allowed host with a port", []string{"example.com"}, nil, "https://example.com:8443/a", true},
		{"lookalike host", []string{"example.com"}, nil, "https://notexample.com/", false},
		{"allowed host as a prefix", []string{"example.com"}, nil, "https://example.com.evil.test/", false},
		{"parent of the allowed host", []string{"docs.example.com"}, nil, "https://example.com/", false},
		{"allowed host in the path", []string{"example.com"}, nil, "https://other.test/example.com", false},
		{"any of the allowed", []string{"a.com", "b.com"}, nil, "https://b.com/", true},
		{"allowed path", []string{"example.com/docs"}, nil, "https://example.com/docs/x", true},
		{"outside the allowed path", []string{"example.com/docs"}, nil, "https://example.com/blog/docs", false},
		{"allowed wildcard", []string{"example.com/*/docs"}, nil, "https://example.com/en/docs/x", true},
		{"outside the allowed wildcard", []string{"example.com/*/docs"}, nil, "https://example.com/en/blog", false},
		{"a dot is a dot", []string{"example.com/a.b"}, nil, "https://example.com/aXb", false},
		{"blocked subdomain", nil, []string{"example.com"}, "https://www.example.com/", false},
		{"not blocked", nil, []string{"example.com"}, "https://other.test/", true},
		{"blocked path", nil, []string{"example.com/ads"}, "https://example.com/ads/1", false},
		{"outside the blocked path", nil, []string{"example.com/ads"}, "https://example.com/", true},
		{"blocked inside the allowed", []string{"example.com"}, []string{"ads.example.com"}, "https://ads.example.com/", false},
		{"allowed host with a slash", []string{"example.com/"}, nil, "https://example.com", true},
		{"encoded path", nil, []string{"example.com/C%2B%2B"}, "https://example.com/C%2B%2B", false},
		{"encoded path of an unencoded entry", []string{"example.com/C++"}, nil, "https://example.com/C%2B%2B/x", true},
		{"encoded star is no wildcard", nil, []string{"example.com/a%2Ab"}, "https://example.com/axb", true},
		{"encoded star", nil, []string{"example.com/a%2Ab"}, "https://example.com/a*b", false},
		{"wildcard and encoding", nil, []string{"example.com/*/C%2B%2B"}, "https://example.com/en/C%2B%2B", false},
		{"encoded slash is no separator", []string{"example.com/a%2Fb"}, nil, "https://example.com/a/b", false},
		{"separator is no encoded slash", nil, []string{"example.com/a/b"}, "https://example.com/a%2Fb", true},
		{"encoded slash", nil, []string{"example.com/a%2Fb"}, "https://example.com/a%2fb/c", false},
		{"address inside the path", []string{"web.archive.org/web/*/https://example.com/"}, nil, "https://web.archive.org/web/2024/https://example.com/a", true},
		{"host with a dot", nil, []string{"example.com/docs"}, "https://example.com./docs/a", false},
		{"redirect with an allowed list", []string{"google.com"}, nil, "https://www.google.com/goto?url=x", false},
		{"redirect with a blocked list", nil, []string{"example.com"}, "https://www.google.com/goto?url=x", false},
		{"redirect without lists", nil, nil, "https://www.google.com/goto?url=x", true},
		{"unreadable URL", nil, []string{"example.com"}, "http://[::1", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := SearchRequest{AllowedDomains: tt.allowed, BlockedDomains: tt.blocked}
			require.Equal(t, tt.kept, len(req.filterResults([]SearchResult{{URL: tt.url}})) == 1)
		})
	}
}

func TestFilterResultsDefaultsMaxResults(t *testing.T) {
	results := slices.Repeat([]SearchResult{{URL: "https://a.com/"}}, 8)
	require.Len(t, SearchRequest{AllowedDomains: []string{"a.com"}}.filterResults(results), defaultMaxResults)
}

func TestSiteQuery(t *testing.T) {
	require.Equal(t, "q site:a.com OR site:b.com/docs -site:x.com",
		SearchRequest{Query: "q", AllowedDomains: []string{"a.com", "b.com/docs/*"}, BlockedDomains: []string{"x.com", "y.com/ads"}}.siteQuery("*", "-"))
	require.Equal(t, "q", SearchRequest{Query: "q"}.siteQuery("/", "-"))

	many, words := numberedDomains(20), "q site:0.com"
	for i := 1; i < 16; i++ {
		words += fmt.Sprintf(" OR site:%d.com", i)
	}
	require.Equal(t, words, SearchRequest{Query: "q", AllowedDomains: many, BlockedDomains: many}.siteQuery("/", "-"), "32 words")
	long := strings.Repeat("x", 385)
	var tooLong []string
	for i := range 500 {
		tooLong = append(tooLong, fmt.Sprintf("d%03d.example.com", i))
	}
	require.Equal(t, long+" site:a.com", SearchRequest{Query: long, AllowedDomains: append(tooLong, "a.com")}.siteQuery("/", "-"), "400 characters")
}

func numberedDomains(count int) []string {
	domains := make([]string, count)
	for i := range domains {
		domains[i] = fmt.Sprintf("%d.com", i)
	}
	return domains
}

func TestProvidersSendDomains(t *testing.T) {
	req := SearchRequest{
		Query: "q", MaxResults: 3,
		AllowedDomains: []string{"a.com", "b.com/docs", "b.com/docs/*/x"},
		BlockedDomains: []string{"x.a.com", "a.com/ads"},
	}
	var seen http.Request
	var body []byte
	sent := func() map[string]any {
		var fields map[string]any
		require.NoError(t, json.Unmarshal(body, &fields))
		return fields
	}

	_, err := NewExaProvider("k", exaTestClient(http.StatusOK, `{}`, &seen, &body)).Search(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"query": "q", "numResults": float64(3), "contents": map[string]any{"highlights": true},
		"includeDomains": []any{"a.com", "b.com/docs"}, "excludeDomains": []any{"x.a.com"},
	}, sent())

	_, err = NewTavilyProvider("k", exaTestClient(http.StatusOK, `{}`, &seen, &body)).Search(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"query": "q", "max_results": float64(20), "search_depth": "basic",
		"include_domains": []any{"a.com", "b.com"}, "exclude_domains": []any{"x.a.com"},
	}, sent())

	_, err = NewSearchAPIProvider("k", searchAPITestClient(http.StatusOK, `{}`, &seen)).Search(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "engine=google&q=q+site%3Aa.com+OR+site%3Ab.com%2Fdocs+-site%3Ax.a.com", seen.URL.RawQuery)

	_, err = NewBraveProvider("k", searchAPITestClient(http.StatusOK, `{}`, &seen)).Search(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "count=20&q=q+site%3Aa.com+OR+site%3Ab.com+NOT+site%3Ax.a.com", seen.URL.RawQuery)
}

func TestProvidersSendAsManyDomainsAsDocumented(t *testing.T) {
	req := SearchRequest{Query: "q", AllowedDomains: numberedDomains(1300), BlockedDomains: numberedDomains(1300)}
	var seen http.Request
	var body []byte
	var sent map[string]any
	_, err := NewExaProvider("k", exaTestClient(http.StatusOK, `{}`, &seen, &body)).Search(context.Background(), req)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(body, &sent))
	require.Len(t, sent["includeDomains"], 1200)
	require.Len(t, sent["excludeDomains"], 1200)

	_, err = NewTavilyProvider("k", exaTestClient(http.StatusOK, `{}`, &seen, &body)).Search(context.Background(), req)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(body, &sent))
	require.Len(t, sent["include_domains"], 300)
	require.Len(t, sent["exclude_domains"], 150)
}

func TestManagerFiltersWhatTheProviderReturns(t *testing.T) {
	const organic = `{"organic_results":[{"link":"https://other.test/1"},{"link":"https://a.com/1"},{"link":"https://www.google.com/goto?url=x","domain":"a.com"},{"link":"https://b.a.com/2"},{"link":"https://a.com/3"}]}`
	for _, tt := range []struct {
		name    string
		allowed []string
		want    []string
	}{
		{"some left", []string{"a.com"}, []string{"https://a.com/1", "https://b.a.com/2"}},
		{"none left", []string{"c.com"}, nil},
		{"no lists", nil, []string{"https://other.test/1", "https://a.com/1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var seen http.Request
			var searches int
			client := searchAPITestClient(http.StatusOK, organic, &seen)
			transport := client.Transport
			client.Transport = exaRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				searches++
				return transport.RoundTrip(r)
			})
			m := NewManager([]ProviderConfig{{Type: ProviderTypeSearchAPI, APIKey: "k"}, {Type: ProviderTypeExa, APIKey: "k"}}, nil)
			m.clientCache[""] = client

			resp, provider, err := m.SearchWithBestProvider(context.Background(), SearchRequest{Query: "q", MaxResults: 2, AllowedDomains: tt.allowed})
			require.NoError(t, err)
			require.Equal(t, ProviderTypeSearchAPI, provider)
			require.Equal(t, 1, searches, "an empty result does not try the next provider")
			var urls []string
			for _, result := range resp.Results {
				urls = append(urls, result.URL)
			}
			require.Equal(t, tt.want, urls)
		})
	}
}
