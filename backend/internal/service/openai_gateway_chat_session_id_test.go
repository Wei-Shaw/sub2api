//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func openAIChatSessionTestContext(path string, apiKeyID int64, header http.Header, body []byte) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	for key, values := range header {
		c.Request.Header[key] = values
	}
	c.Set("api_key", &APIKey{ID: apiKeyID})
	return c
}

func openAIChatSessionTestUpstream() *httpUpstreamRecorder {
	return &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"id":"chatcmpl_session","object":"chat.completion","model":"deepseek-v4.1-flash","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
		)),
	}}
}

// sendOpenAIChatSessionTestRequest sends a Chat Completions request through the
// shared CC outbound path and returns the headers the upstream received.
func sendOpenAIChatSessionTestRequest(t *testing.T, apiKeyID int64, account *Account, header http.Header, body string) http.Header {
	t.Helper()
	c := openAIChatSessionTestContext("/v1/chat/completions", apiKeyID, header, []byte(body))
	upstream := openAIChatSessionTestUpstream()
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	resp, err := svc.sendCCUpstreamRequest(context.Background(), c, account, "http://vllm.internal:8000/v1/chat/completions", []byte(body), false, "sk-test", "", "")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return upstream.lastReq.Header
}

func openAIChatSessionClientHeader(pairs ...string) http.Header {
	header := http.Header{}
	for i := 0; i+1 < len(pairs); i += 2 {
		header.Set(pairs[i], pairs[i+1])
	}
	return header
}

func TestOpenAIChatSessionIDHeaderDisabledKeepsHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	oauth := selfHostedRawChatCompletionsTestAccount(map[string]any{OpenAIChatSessionIDExtraKey: true})
	oauth.Type = AccountTypeOAuth
	disabled := map[string]*Account{
		"not opted in":     selfHostedRawChatCompletionsTestAccount(nil),
		"explicitly false": selfHostedRawChatCompletionsTestAccount(map[string]any{OpenAIChatSessionIDExtraKey: false}),
		"string value":     selfHostedRawChatCompletionsTestAccount(map[string]any{OpenAIChatSessionIDExtraKey: "true"}),
		"OAuth account":    oauth,
	}
	client := openAIChatSessionClientHeader(
		"session_id", "conv-1",
		"X-Session-ID", "client-session",
		"User-Agent", "opencode/1.19.6",
		"Accept-Language", "zh-CN",
	)
	want := http.Header{
		"Content-Type":    []string{"application/json"},
		"Authorization":   []string{"Bearer sk-test"},
		"Accept":          []string{"application/json"},
		"User-Agent":      []string{"opencode/1.19.6"},
		"Accept-Language": []string{"zh-CN"},
	}
	for name, account := range disabled {
		t.Run(name, func(t *testing.T) {
			got := sendOpenAIChatSessionTestRequest(t, 7, account, client, `{"model":"deepseek-v4.1-flash","prompt_cache_key":"pck-1"}`)
			require.Equal(t, want, got)
		})
	}
}

func TestOpenAIChatSessionIDHeaderStablePerSession(t *testing.T) {
	gin.SetMode(gin.TestMode)

	account := selfHostedRawChatCompletionsTestAccount(map[string]any{OpenAIChatSessionIDExtraKey: true})
	client := openAIChatSessionClientHeader("session_id", "conv-1", "X-Session-ID", "client-session")
	body := `{"model":"deepseek-v4.1-flash"}`

	first := sendOpenAIChatSessionTestRequest(t, 7, account, client, body).Values(openAIChatSessionIDHeader)
	require.Equal(t, []string{isolateOpenAIUpstreamSessionID(7, account, "conv-1")}, first, "the client session header wins and the raw X-Session-ID is never forwarded")
	require.Regexp(t, `^[0-9a-f]{16}$`, first[0])
	require.Equal(t, first, sendOpenAIChatSessionTestRequest(t, 7, account, client, body).Values(openAIChatSessionIDHeader))

	fromPromptCacheKey := sendOpenAIChatSessionTestRequest(t, 7, account, nil, `{"model":"deepseek-v4.1-flash","prompt_cache_key":"pck-1"}`)
	require.Equal(t, []string{isolateOpenAIUpstreamSessionID(7, account, "pck-1")}, fromPromptCacheKey.Values(openAIChatSessionIDHeader))

	require.Empty(t, sendOpenAIChatSessionTestRequest(t, 7, account, nil, body).Values(openAIChatSessionIDHeader))
}

func TestOpenAIChatSessionIDHeaderIsolatesAPIKeys(t *testing.T) {
	gin.SetMode(gin.TestMode)

	account := selfHostedRawChatCompletionsTestAccount(map[string]any{OpenAIChatSessionIDExtraKey: true})
	client := openAIChatSessionClientHeader("session_id", "conv-1")
	body := `{"model":"deepseek-v4.1-flash"}`

	first := sendOpenAIChatSessionTestRequest(t, 7, account, client, body).Get(openAIChatSessionIDHeader)
	second := sendOpenAIChatSessionTestRequest(t, 8, account, client, body).Get(openAIChatSessionIDHeader)
	require.NotEmpty(t, first)
	require.NotEmpty(t, second)
	require.NotEqual(t, first, second)
}

func TestForwardResponses_ChatFallbackSessionIDFromPromptCacheKey(t *testing.T) {
	gin.SetMode(gin.TestMode)

	account := forceChatResponsesFallbackAccount()
	account.Extra[OpenAIChatSessionIDExtraKey] = true
	body := []byte(`{"model":"deepseek-v4.1-flash","input":"hello","prompt_cache_key":"codex-thread-1","stream":false}`)

	tests := []struct {
		name   string
		header http.Header
		want   string
	}{
		{name: "without session header", want: "codex-thread-1"},
		{name: "session header first", header: openAIChatSessionClientHeader("session_id", "conv-9"), want: "conv-9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := openAIChatSessionTestContext("/v1/responses", 7, tt.header, body)
			upstream := openAIChatSessionTestUpstream()
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

			_, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Equal(t, "http://upstream.example/v1/chat/completions", upstream.lastReq.URL.String())
			require.Equal(t, []string{isolateOpenAIUpstreamSessionID(7, account, tt.want)}, upstream.lastReq.Header.Values(openAIChatSessionIDHeader))
		})
	}
}
