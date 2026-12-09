package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func newOpenCodeWSAccount(mode string) *Account {
	return &Account{
		Platform:    PlatformOpenCodeGo,
		Type:        AccountTypeAPIKey,
		Concurrency: 4,
		Credentials: map[string]any{
			"account_mode": mode,
			"base_url":     "https://opencode.ai/inference/go/openai/v1",
			"api_protocol": APIProtocolAdaptive,
		},
	}
}

func TestNormalizeOpenCodeWSResponsesPath(t *testing.T) {
	cases := map[string]string{
		"/zen/go/v1/responses":              "/inference/go/openai/v1/responses",
		"/zen/go/v1":                        "/inference/go/openai/v1",
		"/zen/v1/responses":                 "/inference/openai/v1/responses",
		"/zen/v1":                           "/inference/openai/v1",
		"/inference/go/openai/v1/responses": "/inference/go/openai/v1/responses",
		"/inference/openai/v1/responses":    "/inference/openai/v1/responses",
		"/v1/responses":                     "/v1/responses",
		"":                                  "",
	}
	for in, want := range cases {
		require.Equal(t, want, normalizeOpenCodeWSResponsesPath(in), "input=%q", in)
	}
}

func TestBuildOpenAIResponsesWSURL_OpenCodeBaseMapping(t *testing.T) {
	svc := openCodeSessionTestService()
	cases := []struct {
		base string
		want string
	}{
		{"https://opencode.ai/zen/go/v1", "wss://opencode.ai/inference/go/openai/v1/responses"},
		{"https://opencode.ai/inference/go/openai/v1", "wss://opencode.ai/inference/go/openai/v1/responses"},
		{"https://opencode.ai/zen/v1", "wss://opencode.ai/inference/openai/v1/responses"},
	}
	for _, tc := range cases {
		account := newOpenCodeWSAccount(AccountModeGo)
		// adaptive 协议账号的 WS 出站由 api_base_urls[responses] 决定。
		account.Credentials["api_base_urls"] = map[string]any{
			"responses":        tc.base,
			"chat_completions": tc.base,
		}
		got, err := svc.buildOpenAIResponsesWSURL(account)
		require.NoError(t, err)
		require.Equal(t, tc.want, got, "base=%s", tc.base)
	}
}

func TestApplyOpenCodeWSHandshakeHeaders_SessionFromRequestHeader(t *testing.T) {
	c := newOpenCodeSessionTestContext(t, "ws-session-1")
	headers := http.Header{}
	account := newOpenCodeWSAccount(AccountModeGo)

	applyOpenCodeWSHandshakeHeaders(c, account, "wss://opencode.ai/inference/go/openai/v1/responses", headers, nil)

	requireSingleOpenCodeSessionHeader(t, headers, "ws-session-1")
	require.Equal(t, openCodeUpstreamUserAgent, headers.Get("user-agent"))
}

func TestApplyOpenCodeWSHandshakeHeaders_SessionFromPromptCacheKey(t *testing.T) {
	c := newOpenCodeSessionTestContext(t, "")
	headers := http.Header{}
	account := newOpenCodeWSAccount(AccountModeGo)
	body := []byte(`{"type":"response.create","prompt_cache_key":"ws-cache-key"}`)

	applyOpenCodeWSHandshakeHeaders(c, account, "wss://opencode.ai/inference/go/openai/v1/responses", headers, body)

	requireSingleOpenCodeSessionHeader(t, headers, "ws-cache-key")
}

func TestApplyOpenCodeWSHandshakeHeaders_PreservesOpenCodeUA(t *testing.T) {
	c := newOpenCodeSessionTestContext(t, "")
	headers := http.Header{}
	headers.Set("User-Agent", "opencode/2.0.9")
	account := newOpenCodeWSAccount(AccountModeGo)

	applyOpenCodeWSHandshakeHeaders(c, account, "wss://opencode.ai/inference/go/openai/v1/responses", headers, nil)

	require.Equal(t, "opencode/2.0.9", headers.Get("user-agent"))
}

func TestApplyOpenCodeWSHandshakeHeaders_ZenSkipped(t *testing.T) {
	c := newOpenCodeSessionTestContext(t, "")
	headers := http.Header{}
	account := newOpenCodeWSAccount(AccountModeZen)

	applyOpenCodeWSHandshakeHeaders(c, account, "wss://opencode.ai/inference/openai/v1/responses", headers, nil)

	require.Empty(t, headers.Get(openCodeSessionHeader))
	require.Empty(t, headers.Get("user-agent"))
}
