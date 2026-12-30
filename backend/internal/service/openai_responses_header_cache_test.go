package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesHeaderPromptCacheKey(t *testing.T) {
	forward := func(apiKeyID int64, credential, header, session, extra string, passthrough bool) (string, string) {
		t.Helper()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set(header, session)
		c.Set("api_key", &APIKey{ID: apiKeyID})
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
		body := []byte(`{"model":"gpt-6.1-terra","instructions":"test","stream":true,"input":[{"role":"user","content":"hi"}]` + extra + `}`)
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
		}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		account := newTestOAuthAccount(1, map[string]any{"openai_oauth_passthrough": passthrough})
		account.Credentials = map[string]any{"access_token": "test", "chatgpt_account_id": credential}
		_, err := svc.Forward(context.Background(), c, account, body)
		require.NoError(t, err)
		require.NotNil(t, upstream.lastReq)
		return gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String(), upstream.lastReq.Header.Get("session_id")
	}
	key, session := forward(7, "acct", "X-Session-Id", "session-a", "", false)
	require.NotEmpty(t, key)
	require.NotEmpty(t, session)
	require.NotContains(t, key, "session-a")
	require.NotContains(t, session, "session-a")
	next, nextSession := forward(7, "acct", "X-Session-Id", "session-a", `,"metadata":{"turn":"2"}`, false)
	require.Equal(t, key, next)
	require.Equal(t, session, nextSession)
	otherKey, _ := forward(8, "acct", "X-Session-Id", "session-a", "", false)
	otherAccount, _ := forward(7, "other", "X-Session-Id", "session-a", "", false)
	otherSession, _ := forward(7, "acct", "X-Session-Id", "session-b", "", false)
	require.NotEqual(t, key, otherKey)
	require.NotEqual(t, key, otherAccount)
	require.NotEqual(t, key, otherSession)
	for _, header := range []string{"X-Session-Affinity", "X-OpenCode-Session", "X-Conversation-ID", "Session-Id", "session_id", "conversation_id"} {
		alias, _ := forward(7, "acct", header, "session-a", "", false)
		require.Equal(t, key, alias, header)
	}
	const explicit = `,"prompt_cache_key":"chosen"`
	chosen, _ := forward(7, "acct", "X-Session-Id", "session-a", explicit, false)
	withoutHeader, _ := forward(7, "acct", "X-Request-Id", "turn-b", explicit, false)
	require.NotEmpty(t, chosen)
	require.Equal(t, withoutHeader, chosen)
	require.NotEqual(t, key, chosen)
	empty, _ := forward(7, "acct", "X-Session-Id", "session-a", ` ,"prompt_cache_key":""`, false)
	require.Empty(t, empty)
	noSession, _ := forward(7, "acct", "X-Request-Id", "turn-a", "", false)
	require.Empty(t, noSession)
	pass, _ := forward(7, "acct", "X-Session-Id", "session-a", "", true)
	require.Empty(t, pass)
}

func TestResponsesHeaderPromptCacheKeyScope(t *testing.T) {
	for _, tc := range []struct {
		path      string
		transport OpenAIClientTransport
		keyID     int64
	}{
		{"/v1/responses/compact", OpenAIClientTransportHTTP, 1},
		{"/v1/chat/completions", OpenAIClientTransportHTTP, 1},
		{"/v1/responses", OpenAIClientTransportWS, 1},
		{"/v1/responses", OpenAIClientTransportHTTP, 0},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
		c.Request.Header.Set("X-Session-Id", "s1")
		SetOpenAIClientTransport(c, tc.transport)
		require.Empty(t, responsesHeaderPromptCacheKey(c, tc.keyID))
	}
}
