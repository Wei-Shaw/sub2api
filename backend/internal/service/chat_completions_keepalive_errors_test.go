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

// newKeepaliveOnlyChatContext returns a chat request whose previous account
// attempt wrote nothing but one keepalive comment.
func newKeepaliveOnlyChatContext(t *testing.T, body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Header("Content-Type", "text/event-stream")
	n, err := io.WriteString(c.Writer, ":\n\n")
	require.NoError(t, err)
	recordOpenAIStreamKeepaliveBytes(c, n)
	return c, rec
}

func TestChatCompletionsErrorsAfterKeepaliveAreSSE(t *testing.T) {
	account := &Account{ID: 1, Platform: PlatformAntigravity, Type: AccountTypeOAuth}
	for name, write := range map[string]func(*gin.Context) error{
		"openai": func(c *gin.Context) error {
			writeChatCompletionsError(c, http.StatusBadRequest, "upstream_error", "boom")
			return nil
		},
		"gemini": func(c *gin.Context) error {
			return (&GeminiMessagesCompatService{}).writeChatCompletionsError(c, http.StatusBadRequest, "upstream_error", "boom")
		},
		"antigravity": func(c *gin.Context) error {
			return (&AntigravityGatewayService{}).writeAntigravityCompatError(c, http.StatusBadRequest, "upstream_error", "boom")
		},
		"antigravity mapped": func(c *gin.Context) error {
			return (&AntigravityGatewayService{}).writeMappedAntigravityCompatError(c, account, http.StatusBadRequest, "rid", []byte(`{"error":{"message":"boom"}}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := newKeepaliveOnlyChatContext(t, nil)
			_ = write(c)
			require.True(t, strings.HasPrefix(rec.Body.String(), ":\n\ndata: {\"error\":{"), rec.Body.String())
			require.True(t, strings.HasSuffix(rec.Body.String(), "}\n\n"), rec.Body.String())
			require.Contains(t, rec.Body.String(), `"type":"upstream_error"`)
			require.True(t, IsResponseCommitted(c), "handler must not append a second error")

			plain := httptest.NewRecorder()
			pc, _ := gin.CreateTestContext(plain)
			pc.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			_ = write(pc)
			require.Equal(t, http.StatusBadRequest, plain.Code)
			require.True(t, strings.HasPrefix(plain.Body.String(), "{"), plain.Body.String())
		})
	}
}

// A keepalive from the previous account must not disable the raw Chat fallback.
func TestStructuredInputFallbackStillRunsAfterKeepalive(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":true}`)
	c, rec := newKeepaliveOnlyChatContext(t, body)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"invalid_type","param":"input","message":"Invalid type for 'input': expected a string, but got an array instead."}}`)),
		},
		{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(`data: {"id":"c1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"fallback ok"},"finish_reason":"stop"}]}` +
				"\n\ndata: [DONE]\n\n")),
		},
	}}
	svc := &OpenAIGatewayService{cfg: structuredInputRetryTestConfig(), httpUpstream: upstream}

	_, err := svc.ForwardAsChatCompletions(context.Background(), c, structuredInputRetryTestAccount(), body, "", "")
	require.NoError(t, err)
	require.Len(t, upstream.requests, 2)
	require.Equal(t, "/v1/chat/completions", upstream.requests[1].URL.Path)
	require.Contains(t, rec.Body.String(), "fallback ok")
}
