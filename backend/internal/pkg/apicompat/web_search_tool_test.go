package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func webSearchToolsJSON(t *testing.T, tools any) string {
	t.Helper()
	encoded, err := json.Marshal(tools)
	require.NoError(t, err)
	return string(encoded)
}

func TestAnthropicWebSearchToolToResponses(t *testing.T) {
	for _, tt := range []struct{ name, fields, want string }{
		{"no options", ``, `[{"type":"web_search"}]`},
		{"empty options", `,"allowed_domains":[],"blocked_domains":[],"user_location":{"type":"approximate"}`, `[{"type":"web_search"}]`},
		{"null options", `,"allowed_domains":null,"blocked_domains":null,"user_location":null`, `[{"type":"web_search"}]`},
		{"allowed", `,"allowed_domains":["example.com","docs.python.org"]`, `[{"type":"web_search","filters":{"allowed_domains":["example.com","docs.python.org"]}}]`},
		{"blocked", `,"max_uses":3,"blocked_domains":["example.com"]`, `[{"type":"web_search","filters":{"blocked_domains":["example.com"]}}]`},
		{"both", `,"allowed_domains":["example.com"],"blocked_domains":["ads.example.com"]`, `[{"type":"web_search","filters":{"allowed_domains":["example.com"],"blocked_domains":["ads.example.com"]}}]`},
		{"location", `,"user_location":{"type":"approximate","city":"London","country":"GB","region":null}`, `[{"type":"web_search","user_location":{"city":"London","country":"GB","type":"approximate"}}]`},
	} {
		for _, stream := range []string{"true", "false"} {
			t.Run(tt.name+" stream="+stream, func(t *testing.T) {
				var req AnthropicRequest
				require.NoError(t, json.Unmarshal([]byte(`{"model":"gpt-5.4","max_tokens":64,"stream":`+stream+`,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search"`+tt.fields+`}]}`), &req))
				converted, err := AnthropicToResponses(&req)
				require.NoError(t, err)
				require.Equal(t, tt.want, webSearchToolsJSON(t, converted.Tools))
			})
		}
	}
}

func TestWebSearchFiltersBareDomains(t *testing.T) {
	var none *WebSearchFilters
	require.Nil(t, none.BareDomains())
	require.Nil(t, (&WebSearchFilters{AllowedDomains: []string{" "}, BlockedDomains: []string{"https://"}}).BareDomains())
	require.Equal(t, &WebSearchFilters{
		AllowedDomains: []string{"example.com", "docs.example.com", "example.org", "web.archive.org"},
		BlockedDomains: []string{"example.net"},
	}, (&WebSearchFilters{
		AllowedDomains: []string{"HTTPS://Example.com/", "example.com/blog/*", "docs.example.com./a", "*.example.org", "web.archive.org/web/2024/https://example.org/a"},
		BlockedDomains: []string{"http://example.net/%2F"},
	}).BareDomains())
}

func TestResponsesWebSearchToolToAnthropic(t *testing.T) {
	for _, tt := range []struct{ name, fields, want string }{
		{"no options", ``, ``},
		{"empty options", `,"filters":{"allowed_domains":[]},"user_location":{"type":"approximate"}`, ``},
		{"null options", `,"filters":null,"user_location":null`, ``},
		{"allowed", `,"filters":{"allowed_domains":["example.com"]}`, `,"allowed_domains":["example.com"]`},
		{"blocked", `,"filters":{"blocked_domains":["example.com"]}`, `,"blocked_domains":["example.com"]`},
		{"blocked outside allowed", `,"filters":{"allowed_domains":["example.com"],"blocked_domains":["reddit.com","notexample.com"]}`, `,"allowed_domains":["example.com"]`},
		{"blocked path inside allowed", `,"filters":{"allowed_domains":["https://example.com"],"blocked_domains":["example.com/ads"]}`, `,"allowed_domains":["https://example.com"],"blocked_domains":["example.com/ads"]`},
		{"blocked around allowed", `,"filters":{"allowed_domains":["docs.example.com"],"blocked_domains":["example.com"]}`, `,"allowed_domains":["docs.example.com"],"blocked_domains":["example.com"]`},
		{"blocked around allowed with a dot", `,"filters":{"allowed_domains":["docs.example.com"],"blocked_domains":["example.com."]}`, `,"allowed_domains":["docs.example.com"],"blocked_domains":["example.com."]`},
		{"blocked inside allowed", `,"filters":{"allowed_domains":["example.com"],"blocked_domains":["ads.Example.com","reddit.com"]}`, `,"allowed_domains":["example.com"],"blocked_domains":["ads.Example.com"]`},
		{"location", `,"user_location":{"type":"approximate","country":"US","city":null}`, `,"user_location":{"country":"US","type":"approximate"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var req ResponsesRequest
			require.NoError(t, json.Unmarshal([]byte(`{"model":"claude-opus-5-6","input":"hi","tools":[{"type":"web_search"`+tt.fields+`}]}`), &req))
			converted, err := ResponsesToAnthropicRequest(&req)
			require.NoError(t, err)
			require.Equal(t, `[{"type":"web_search_20250305","name":"web_search"`+tt.want+`}]`, webSearchToolsJSON(t, converted.Tools))
		})
	}
}

func TestChatWebSearchToResponses(t *testing.T) {
	for _, tt := range []struct{ name, fields, want string }{
		{"options without a place", `"web_search_options":{}`, `[{"type":"web_search"}]`},
		{"options with a place", `"web_search_options":{"user_location":{"type":"approximate","approximate":{"country":"US"}}}`, `[{"type":"web_search","user_location":{"country":"US","type":"approximate"}}]`},
		{"options and a tool", `"tools":[{"type":"web_search"}],"web_search_options":{"user_location":{"type":"approximate","approximate":{"country":"US"}}}`, `[{"type":"web_search","user_location":{"country":"US","type":"approximate"}}]`},
		{"options without a place and a tool", `"tools":[{"type":"web_search_preview"}],"web_search_options":{}`, `[{"type":"web_search"}]`},
		{"plain tool", `"tools":[{"type":"web_search"}]`, `[{"type":"web_search"}]`},
		{"tool with filters", `"tools":[{"type":"web_search","filters":{"blocked_domains":["example.com"]}}]`, `[{"type":"web_search","filters":{"blocked_domains":["example.com"]}}]`},
		{"tool with both shapes", `"tools":[{"type":"web_search","allowed_domains":["a.com"],"blocked_domains":["b.com"],"filters":{"allowed_domains":[],"blocked_domains":["c.com"]}}]`, `[{"type":"web_search","filters":{"allowed_domains":["a.com"],"blocked_domains":["c.com"]}}]`},
		{"tool with empty filters", `"tools":[{"type":"web_search","allowed_domains":["a.com"],"filters":{}}]`, `[{"type":"web_search","filters":{"allowed_domains":["a.com"]}}]`},
		{"Anthropic tool", `"tools":[{"type":"web_search_20250305","allowed_domains":["example.com"]}]`, `[{"type":"web_search","filters":{"allowed_domains":["example.com"]}}]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var req ChatCompletionsRequest
			require.NoError(t, json.Unmarshal([]byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],`+tt.fields+`}`), &req))
			converted, err := ChatCompletionsToResponses(&req)
			require.NoError(t, err)
			require.Equal(t, tt.want, webSearchToolsJSON(t, converted.Tools))
		})
	}
}

func TestChatWebSearchToAnthropicKeepsPaths(t *testing.T) {
	for _, tt := range []struct{ name, fields, want string }{
		{"allowed", `,"allowed_domains":["example.com/blog/*"]`, `,"allowed_domains":["example.com/blog/*"]`},
		{"blocked", `,"filters":{"blocked_domains":["example.com/ads"]}`, `,"blocked_domains":["example.com/ads"]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var req ChatCompletionsRequest
			require.NoError(t, json.Unmarshal([]byte(`{"model":"claude-opus-5-6","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305"`+tt.fields+`}]}`), &req))
			responses, err := ChatCompletionsToResponses(&req)
			require.NoError(t, err)
			converted, err := ResponsesToAnthropicRequest(responses)
			require.NoError(t, err)
			require.Equal(t, `[{"type":"web_search_20250305","name":"web_search"`+tt.want+`}]`, webSearchToolsJSON(t, converted.Tools))
		})
	}
}
