//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func maxOutputCapAccount(caps map[string]any) *Account {
	creds := map[string]any{
		"api_key":       "k",
		"base_url":      "https://upstream.example",
		"model_mapping": map[string]any{"gemini-4-carbon": "gemini-4-carbon-c-native"},
	}
	if caps != nil {
		creds[GeminiMaxOutputTokensCapCredentialKey] = caps
	}
	return &Account{ID: 1164, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: creds}
}

func sentBody(t *testing.T, stub *geminiCompatHTTPUpstreamStub) []byte {
	t.Helper()
	require.NotNil(t, stub.lastReq)
	b, err := io.ReadAll(stub.lastReq.Body)
	require.NoError(t, err)
	return b
}

func TestCapGeminiMaxOutputTokens(t *testing.T) {
	out, changed := capGeminiMaxOutputTokens([]byte(`{"generationConfig":{"maxOutputTokens":128000,"temperature":1}}`), 32768)
	require.True(t, changed)
	require.Equal(t, int64(32768), gjson.GetBytes(out, "generationConfig.maxOutputTokens").Int())
	require.Equal(t, 1.0, gjson.GetBytes(out, "generationConfig.temperature").Float())

	out, changed = capGeminiMaxOutputTokens([]byte(`{"generation_config":{"max_output_tokens":65536}}`), 32768)
	require.True(t, changed)
	require.Equal(t, int64(32768), gjson.GetBytes(out, "generation_config.max_output_tokens").Int())

	for _, body := range []string{
		`{"generationConfig":{"maxOutputTokens":32768}}`,
		`{"generationConfig":{"maxOutputTokens":1024}}`,
		`{"generationConfig":{"temperature":1}}`,
		`{"contents":[]}`,
	} {
		out, changed = capGeminiMaxOutputTokens([]byte(body), 32768)
		require.False(t, changed, body)
		require.Equal(t, body, string(out))
	}
}

func TestGeminiMaxOutputTokensCapLookup(t *testing.T) {
	acc := maxOutputCapAccount(map[string]any{
		"gemini-4-carbon-c-native": 32768.0,
		"gemini-3.*":               65536.0,
		"gemini-3.1-*":             8192.0,
		"bad-zero":                 0.0,
		"bad-fraction":             1.5,
		"bad-string":               "32768",
	})
	got, ok := acc.geminiMaxOutputTokensCap("gemini-4-carbon-c-native")
	require.True(t, ok)
	require.Equal(t, int64(32768), got)

	got, ok = acc.geminiMaxOutputTokensCap("gemini-3.1-pro")
	require.True(t, ok)
	require.Equal(t, int64(8192), got, "最长的通配优先")

	got, ok = acc.geminiMaxOutputTokensCap("gemini-3.8-flash")
	require.True(t, ok)
	require.Equal(t, int64(65536), got)

	for _, model := range []string{"gemini-4-carbon", "bad-zero", "bad-fraction", "bad-string", ""} {
		_, ok = acc.geminiMaxOutputTokensCap(model)
		require.False(t, ok, model)
	}

	oauth := maxOutputCapAccount(map[string]any{"gemini-4-carbon-c-native": 32768.0})
	oauth.Type = AccountTypeOAuth
	_, ok = oauth.geminiMaxOutputTokensCap("gemini-4-carbon-c-native")
	require.False(t, ok, "只对 apikey 号生效")
}

func TestGeminiForwardNative_MaxOutputTokensCapApplied(t *testing.T) {
	svc, stub := newGeminiSkippedWriteService(http.StatusOK, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	c, _ := newGeminiNativeTestContext(t)

	_, err := svc.ForwardNative(context.Background(), c, maxOutputCapAccount(map[string]any{"gemini-4-carbon-c-native": 32768.0}),
		"gemini-4-carbon", "generateContent", false,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":128000}}`))
	require.NoError(t, err)
	require.Contains(t, stub.lastReq.URL.Path, "/models/gemini-4-carbon-c-native:generateContent")
	require.Equal(t, "k", stub.lastReq.Header.Get("x-goog-api-key"), "改写后请求头照旧")
	require.Equal(t, int64(32768), gjson.GetBytes(sentBody(t, stub), "generationConfig.maxOutputTokens").Int())
}

func TestGeminiForwardNative_NoCapLeavesBodyUntouched(t *testing.T) {
	svc, stub := newGeminiSkippedWriteService(http.StatusOK, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	c, _ := newGeminiNativeTestContext(t)

	// 配了上限但不是这个上游模型：不动
	_, err := svc.ForwardNative(context.Background(), c, maxOutputCapAccount(map[string]any{"gemini-3.8-flash": 32768.0}),
		"gemini-4-carbon", "generateContent", false,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":128000}}`))
	require.NoError(t, err)
	require.Equal(t, int64(128000), gjson.GetBytes(sentBody(t, stub), "generationConfig.maxOutputTokens").Int())
}

func TestGeminiForwardMessages_MaxOutputTokensCapApplied(t *testing.T) {
	svc, stub := newGeminiSkippedWriteService(http.StatusOK, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`)
	c, _ := newGeminiEmptyTestContext("/v1/messages")

	_, err := svc.Forward(context.Background(), c, maxOutputCapAccount(map[string]any{"gemini-4-carbon-c-native": 32768.0}),
		[]byte(`{"model":"gemini-4-carbon","max_tokens":128000,"messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	require.Equal(t, int64(32768), gjson.GetBytes(sentBody(t, stub), "generationConfig.maxOutputTokens").Int())
}

func TestGeminiForwardNative_MaxOutputTokensCapBeforeOpenAIChatConversion(t *testing.T) {
	svc, stub := newOpenAIChatUpstreamService(http.StatusOK, "application/json",
		`{"id":"r1","model":"google-vertex/gemini-4-neon","choices":[{"finish_reason":"stop","message":{"content":"pong"}}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
	c, _ := newGeminiNativeTestContext(t)
	acc := openAIChatUpstreamAccount()
	acc.Credentials[GeminiMaxOutputTokensCapCredentialKey] = map[string]any{"gemini-4-*": 16384.0}

	_, err := svc.ForwardNative(context.Background(), c, acc, "gemini-4-neon", "generateContent", false,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"ping"}]}],"generationConfig":{"maxOutputTokens":128000}}`))
	require.NoError(t, err)
	got := requireOpenAIChatUpstreamRequest(t, stub, "google-vertex/gemini-4-neon", false)
	require.EqualValues(t, 16384, got["max_tokens"])
}
