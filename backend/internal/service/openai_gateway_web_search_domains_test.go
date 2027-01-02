//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func webSearchMessagesBody(options string, stream bool) string {
	return fmt.Sprintf(`{"model":"gpt-6-astra","max_tokens":64,"stream":%t,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":3%s}]}`, stream, options)
}

func TestForwardAsAnthropicSendsWebSearchOptions(t *testing.T) {
	for _, tt := range []struct{ name, options, want string }{
		{"none", ``, `{"type":"web_search"}`},
		{"empty", `,"allowed_domains":[],"blocked_domains":null`, `{"type":"web_search"}`},
		{"allowed", `,"allowed_domains":["example.com"]`, `{"type":"web_search","filters":{"allowed_domains":["example.com"]}}`},
		{"blocked", `,"blocked_domains":["example.com"]`, `{"type":"web_search","filters":{"blocked_domains":["example.com"]}}`},
		{"path", `,"allowed_domains":["https://example.com/docs"]`, `{"type":"web_search","filters":{"allowed_domains":["example.com"]}}`},
		{"location", `,"user_location":{"type":"approximate","country":"US"}`, `{"type":"web_search","user_location":{"country":"US","type":"approximate"}}`},
	} {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s stream=%t", tt.name, stream), func(t *testing.T) {
				upstream, _ := forwardMessagesToolSearch(t, codexOAuthToolSearchAccount(), webSearchMessagesBody(tt.options, stream), toolSearchNoopSSE, "gpt-6-astra")
				require.JSONEq(t, tt.want, gjson.GetBytes(upstream.lastBody, "tools.0").Raw)
			})
		}
	}
}

func TestAlphaSearchResponsesFallbackSendsFilters(t *testing.T) {
	for _, tt := range []struct{ name, settings, want string }{
		{"no filters", `{}`, `{"type":"web_search"}`},
		{"empty filters", `{"filters":{"allowed_domains":[]}}`, `{"type":"web_search"}`},
		{"path", `{"filters":{"blocked_domains":["a.com/docs"]}}`, `{"type":"web_search","filters":{"blocked_domains":["a.com"]}}`},
		{"filters", `{"filters":{"allowed_domains":["a.com"],"blocked_domains":["x.a.com"]}}`, `{"type":"web_search","filters":{"allowed_domains":["a.com"],"blocked_domains":["x.a.com"]}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, err := buildOpenAIAlphaSearchResponsesWebSearchBody([]byte(`{"settings":`+tt.settings+`}`), "gpt-6-astra")
			require.NoError(t, err)
			require.JSONEq(t, tt.want, gjson.GetBytes(body, "tools.0").Raw)
		})
	}
}

func TestForwardAsAnthropicSendsGrokOnlyTheSearchType(t *testing.T) {
	account := &Account{ID: 2, Name: "grok", Platform: PlatformGrok, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"api_key": "k"}}
	body := webSearchMessagesBody(`,"allowed_domains":["example.com"],"user_location":{"type":"approximate","country":"US"}`, false)
	upstream, _ := forwardMessagesToolSearch(t, account, body, toolSearchNoopSSE, "grok-4.6")
	require.JSONEq(t, `{"type":"web_search"}`, gjson.GetBytes(upstream.lastBody, "tools.0").Raw)
}

func TestCountTokensSendsBareWebSearchDomains(t *testing.T) {
	prepared, err := prepareOpenAIInputTokensCountRequest([]byte(webSearchMessagesBody(`,"allowed_domains":["example.com/docs"]`, false)), codexOAuthToolSearchAccount(), "")
	require.NoError(t, err)
	require.Equal(t, []string{"example.com"}, prepared.Request.Tools[0].Filters.AllowedDomains)
}

func TestGrokCountTokensCountsOnlyTheSearchType(t *testing.T) {
	plain := []byte(webSearchMessagesBody(``, false))
	limited := []byte(webSearchMessagesBody(`,"allowed_domains":["example.com/docs","example.org"],"user_location":{"type":"approximate","country":"US"}`, false))
	want, err := EstimateGrokCountTokens(plain)
	require.NoError(t, err)
	got, err := EstimateGrokCountTokens(limited)
	require.NoError(t, err)
	require.Equal(t, want, got)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	require.NoError(t, (&OpenAIGatewayService{}).ForwardCountTokensAsAnthropic(context.Background(), c, grokAuditAPIKeyAccount(3), limited, ""))
	require.Equal(t, int64(want), gjson.Get(rec.Body.String(), "input_tokens").Int())
}

func TestForwardAsChatCompletionsSendsBareWebSearchDomains(t *testing.T) {
	body := []byte(`{"model":"gpt-6-astra","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search","allowed_domains":["example.com/docs"]}]}`)
	upstream := &httpUpstreamRecorder{resp: grokAuditHTTPResponse("text/event-stream", toolSearchNoopSSE)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: rawChatCompletionsTestConfig()}
	_, err := svc.ForwardAsChatCompletions(context.Background(), adaptiveProtocolTestContext("/v1/chat/completions", body), codexOAuthToolSearchAccount(), body, "", "gpt-6-astra")
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"web_search","filters":{"allowed_domains":["example.com"]}}`, gjson.GetBytes(upstream.lastBody, "tools.0").Raw)
}

func TestForwardLegacyResponsesFitsWebSearchTools(t *testing.T) {
	const search = `{"type":"web_search","filters":{"blocked_domains":["example.com/docs"]},"user_location":{"type":"approximate","country":"US"}}`
	const function = `{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{}}}}`
	for _, tt := range []struct {
		name, history, tools, want string
		account                    *Account
	}{
		{"to ChatGPT", `"messages":[{"role":"user","content":"hi"}]`, function + "," + search, `{"type":"web_search","filters":{"blocked_domains":["example.com"]},"user_location":{"type":"approximate","country":"US"}}`, codexOAuthToolSearchAccount()},
		{"to Grok", `"messages":[{"role":"user","content":"hi"}]`, function + "," + search, `{"type":"web_search"}`, grokAuditAPIKeyAccount(3)},
		{"native tools to Grok", `"messages":[{"role":"user","content":"hi"}]`, search, search, grokAuditAPIKeyAccount(3)},
		{"native request to Grok", `"input":"hi"`, search, search, grokAuditAPIKeyAccount(3)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"model":"grok-4.7","stream":false,` + tt.history + `,"tools":[` + tt.tools + `]}`)
			upstream := &httpUpstreamRecorder{resp: grokAuditHTTPResponse("application/json", grokAuditResponsesJSON("grok-4.7"))}
			if tt.account.Platform == PlatformOpenAI {
				upstream.resp = grokAuditHTTPResponse("text/event-stream", toolSearchNoopSSE)
			}
			svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: rawChatCompletionsTestConfig()}
			_, err := svc.Forward(context.Background(), adaptiveProtocolTestContext("/v1/responses", body), tt.account, body)
			require.NoError(t, err)
			require.JSONEq(t, tt.want, gjson.GetBytes(upstream.lastBody, `tools.#(type=="web_search")`).Raw)
		})
	}
}
