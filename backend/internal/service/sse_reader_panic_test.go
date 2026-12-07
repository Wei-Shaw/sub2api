package service

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newPanickingSSEContextAndResponse(target string) (*gin.Context, *httptest.ResponseRecorder, *http.Response) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, target, nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(panickingReader{}),
	}
	return c, rec, resp
}

func TestSSEReaderGoroutinesRecoverPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	baseCfg := &config.Config{Gateway: config.GatewayConfig{
		MaxLineSize:               defaultMaxLineSize,
		StreamDataIntervalTimeout: 1,
	}}
	start := time.Now()

	t.Run("GatewayService.handleStreamingResponse", func(t *testing.T) {
		svc := &GatewayService{cfg: baseCfg}
		c, rec, resp := newPanickingSSEContextAndResponse("/v1/messages")
		acct := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
		_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, acct, start, "claude", "claude", false)
		require.ErrorIs(t, err, errGatewaySSEPanic)
		require.Equal(t, errGatewaySSEPanic, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover)
		require.Empty(t, rec.Body.String())
	})

	t.Run("GatewayService.handleStreamingResponseAnthropicAPIKeyPassthrough", func(t *testing.T) {
		svc := &GatewayService{cfg: baseCfg}
		c, rec, resp := newPanickingSSEContextAndResponse("/v1/messages")
		acct := &Account{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
		_, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(c.Request.Context(), resp, c, acct, start, "claude")
		require.ErrorIs(t, err, errGatewaySSEPanic)
		require.Equal(t, errGatewaySSEPanic, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover)
		require.Empty(t, rec.Body.String())
	})

	t.Run("OpenAIGatewayService.handleChatStreamingResponse", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: baseCfg}
		c, _, resp := newPanickingSSEContextAndResponse("/v1/chat/completions")
		acct := &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		_, err := svc.handleChatStreamingResponse(resp, c, acct, "gpt", "gpt", "gpt", start, 0)
		require.ErrorIs(t, err, errOpenAISSEPanic)
		require.Equal(t, errOpenAISSEPanic, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover)
	})

	t.Run("OpenAIGatewayService.readOpenAICompatBufferedTerminal", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: baseCfg}
		c, _, resp := newPanickingSSEContextAndResponse("/v1/messages")
		acct := &Account{ID: 4, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		_, _, _, _, _, _, err := svc.readOpenAICompatBufferedTerminal(resp, c, acct, "test", "req-1")
		require.ErrorIs(t, err, errOpenAISSEPanic)
		require.Equal(t, errOpenAISSEPanic, err)
		var bufferedErr *openAICompatBufferedReadError
		require.NotErrorAs(t, err, &bufferedErr)
	})

	t.Run("OpenAIGatewayService.handleAnthropicStreamingResponse", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: baseCfg}
		c, _, resp := newPanickingSSEContextAndResponse("/v1/messages")
		acct := &Account{ID: 5, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		_, err := svc.handleAnthropicStreamingResponse(resp, c, acct, "gpt", "gpt", "gpt", start)
		require.ErrorIs(t, err, errOpenAISSEPanic)
		require.Equal(t, errOpenAISSEPanic, err)
	})

	t.Run("OpenAIGatewayService.handleNativeAnthropicStreamingResponse", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: baseCfg}
		c, _, resp := newPanickingSSEContextAndResponse("/v1/messages")
		acct := &Account{ID: 6, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		_, err := svc.handleNativeAnthropicStreamingResponse(c.Request.Context(), resp, c, acct, "model", "model", "model", nil, start)
		require.ErrorIs(t, err, errOpenAISSEPanic)
		require.Equal(t, errOpenAISSEPanic, err)
	})

	t.Run("newAnthropicNativeLinePump", func(t *testing.T) {
		pump := newAnthropicNativeLinePump(bufio.NewScanner(panickingReader{}), time.Second, baseCfg)
		defer pump.stop()
		_, err := pump.next()
		require.ErrorIs(t, err, errOpenAISSEPanic)
	})

	agSvc := &AntigravityGatewayService{settingService: &SettingService{cfg: baseCfg}}

	t.Run("AntigravityGatewayService.handleGeminiStreamingResponse", func(t *testing.T) {
		c, rec, resp := newPanickingSSEContextAndResponse("/v1beta/models/gemini:streamGenerateContent")
		_, err := agSvc.handleGeminiStreamingResponse(c, resp, start)
		require.ErrorIs(t, err, errAntigravitySSEPanic)
		require.Equal(t, errAntigravitySSEPanic, err)
		require.Empty(t, rec.Body.String())
	})

	t.Run("AntigravityGatewayService.handleGeminiStreamToNonStreaming", func(t *testing.T) {
		c, _, resp := newPanickingSSEContextAndResponse("/v1beta/models/gemini:generateContent")
		_, err := agSvc.handleGeminiStreamToNonStreaming(c, resp, start)
		require.ErrorIs(t, err, errAntigravitySSEPanic)
	})

	t.Run("AntigravityGatewayService.collectClaudeStreamResponse", func(t *testing.T) {
		c, _, resp := newPanickingSSEContextAndResponse("/v1/messages")
		_, _, err := agSvc.collectClaudeStreamResponse(c, resp, start, "claude")
		require.ErrorIs(t, err, errAntigravitySSEPanic)
	})

	t.Run("streamGeminiSSEAsClaude", func(t *testing.T) {
		c, rec, resp := newPanickingSSEContextAndResponse("/v1/messages")
		_, err := streamGeminiSSEAsClaude(c, resp, start, "claude", baseCfg, nil, antigravity.ResponseTransformOptions{})
		require.ErrorIs(t, err, errAntigravitySSEPanic)
		require.Equal(t, errAntigravitySSEPanic, err)
		require.Empty(t, rec.Body.String())
	})

	t.Run("AntigravityGatewayService.startAntigravityCompatScanner", func(t *testing.T) {
		events, stop, _, _ := agSvc.startAntigravityCompatScanner(panickingReader{})
		defer stop()
		ev, ok := <-events
		require.True(t, ok)
		require.ErrorIs(t, ev.err, errAntigravitySSEPanic)
	})

	t.Run("AntigravityGatewayService.streamUpstreamResponse", func(t *testing.T) {
		c, _, resp := newPanickingSSEContextAndResponse("/v1/messages")
		res := agSvc.streamUpstreamResponse(c, resp, start)
		require.NotNil(t, res)
	})
}
