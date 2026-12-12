package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type signatureSessionTestCache struct {
	GatewayCache
	values map[string]string
	ttl    time.Duration
	reads  int
}

func (c *signatureSessionTestCache) GetRejectedThinkingBlock(_ context.Context, key string) (string, error) {
	c.reads++
	return c.values[key], nil
}

func (c *signatureSessionTestCache) SetRejectedThinkingBlock(_ context.Context, key, value string, ttl time.Duration) error {
	c.values[key] = value
	c.ttl = ttl
	return nil
}

func TestForwardRemembersRejectedThinking(t *testing.T) {
	const model = "claude-sonnet-4-6"
	const bodyTemplate = `{"model":"claude-sonnet-4-6","max_tokens":2048,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":[{"type":"thinking","signature":"same-signature","thinking":"%s"},{"type":"text","text":"hello"}]},{"role":"user","content":"%s"}]}`
	const invalid = "{\"error\":{\"message\":\"messages.1.content.0: Invalid `signature` in `thinking` block\"}}"
	const success = `{"id":"msg_ok","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":2,"output_tokens":1}}`
	account := newAnthropicAPIKeyAccountForTest()
	account.Extra["anthropic_passthrough"] = false
	svc := newForwardPartialUsageServiceForTest(nil)
	cache := &signatureSessionTestCache{values: map[string]string{}}
	svc.cache = cache
	settings := &gatewayTTLSettingRepo{data: map[string]string{SettingKeyRectifierSettings: `{"enabled":true,"apikey_signature_enabled":true}`}}
	svc.settingService = &SettingService{settingRepo: settings}

	var sent []string
	rejectNext := true
	svc.httpUpstream = &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		sent = append(sent, gjson.GetBytes(b, "messages.1.content.0.type").Str)
		status, reply := http.StatusOK, success
		if rejectNext {
			rejectNext = false
			status, reply = http.StatusBadRequest, invalid
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}, nil
	}}
	forward := func(session, thought, question string, key int64, expected ...string) {
		t.Helper()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Request.Header.Set("X-Claude-Code-Session-Id", session)
		parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(fmt.Sprintf(bodyTemplate, thought, question))), PlatformAnthropic)
		require.NoError(t, err)
		parsed.SessionContext = &SessionContext{APIKeyID: key}
		sent = nil
		_, err = svc.Forward(context.Background(), c, account, parsed)
		require.NoError(t, err)
		require.Equal(t, expected, sent)
		require.Equal(t, sent[len(sent)-1], gjson.GetBytes(parsed.Body.Bytes(), "messages.1.content.0.type").Str)
	}
	require.False(t, DefaultRectifierSettings().ThinkingSessionEnabled)
	forward("session-a", "bad", "legacy config", 1, "thinking", "text")
	require.Zero(t, cache.reads)
	require.Empty(t, cache.values)
	settings.data[SettingKeyRectifierSettings] = `{"enabled":true,"thinking_session_enabled":true,"apikey_signature_enabled":true}`
	rejectNext = true
	forward("session-a", "bad", "first", 1, "thinking", "text")
	require.Len(t, cache.values, 1)
	require.Equal(t, time.Hour, cache.ttl)
	forward("session-a", "bad", "follow-up", 1, "text")
	forward("session-a", "restored", "follow-up", 1, "thinking")
	forward("session-b", "bad", "follow-up", 1, "thinking")
	forward("session-a", "bad", "follow-up", 2, "thinking")
	forward("", "bad", "follow-up", 1, "thinking")
	reads := cache.reads
	settings.data[SettingKeyRectifierSettings] = `{"enabled":true,"thinking_session_enabled":false,"apikey_signature_enabled":true}`
	forward("session-a", "bad", "disabled", 1, "thinking")
	require.Equal(t, reads, cache.reads)
	settings.data[SettingKeyRectifierSettings] = `{"enabled":true,"thinking_session_enabled":true,"thinking_signature_enabled":true,"apikey_signature_enabled":false}`
	forward("session-a", "bad", "follow-up", 1, "thinking")

	metadata := `{"device_id":"d","session_id":"session-a"}`
	key := claudeSignatureSessionKey(nil, metadata, &SessionContext{APIKeyID: 1}, account, model)
	require.Contains(t, cache.values, key)
	require.NotContains(t, cache.values, claudeSignatureSessionKey(nil, metadata, &SessionContext{APIKeyID: 1}, account, "claude-opus-4-6"))
}
