//go:build unit

package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAntigravityStreamCumulativeUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stream := strings.Join([]string{
		`data: {"response":{"candidates":[{"content":{"parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":20}}}`,
		`data: {"response":{"candidates":[{"content":{"parts":[{"text":"!"}]},"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":45}}}`,
		"",
	}, "\n\n")

	t.Run("streamGeminiSSEAsClaude syncs returned usage and message_delta", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(stream)),
		}
		res, err := streamGeminiSSEAsClaude(c, resp, time.Now(), "gemini-2.5-flash", &config.Config{}, func(string) {}, antigravity.ResponseTransformOptions{})
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, 80, res.usage.InputTokens)
		require.Equal(t, 20, res.usage.CacheReadInputTokens)
		require.Equal(t, 45, res.usage.OutputTokens)

		var sawDelta bool
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			if data, ok := extractAnthropicSSEDataLine(line); ok {
				parsed := gjson.Parse(data)
				if parsed.Get("type").String() == "message_delta" {
					sawDelta = true
					require.Equal(t, int64(80), parsed.Get("usage.input_tokens").Int())
					require.Equal(t, int64(20), parsed.Get("usage.cache_read_input_tokens").Int())
					require.Equal(t, int64(45), parsed.Get("usage.output_tokens").Int())
				}
			}
		}
		require.True(t, sawDelta, rec.Body.String())
	})

	t.Run("collectClaudeStreamResponse preserves cumulative usage across partial frames", func(t *testing.T) {
		svc := &AntigravityGatewayService{settingService: &SettingService{cfg: &config.Config{}}}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(stream)),
		}
		_, res, err := svc.collectClaudeStreamResponse(c, resp, time.Now(), "gemini-2.5-flash")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, 80, res.usage.InputTokens)
		require.Equal(t, 20, res.usage.CacheReadInputTokens)
		require.Equal(t, 45, res.usage.OutputTokens)
	})
}
