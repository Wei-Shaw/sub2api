//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestClaudeFiveHourFailoverResponse(t *testing.T) {
	h := &GatewayHandler{}
	for _, tc := range []struct {
		path       string
		writeError func(*gin.Context, *service.UpstreamFailoverError, bool)
	}{
		{"/v1/messages", func(c *gin.Context, err *service.UpstreamFailoverError, streamStarted bool) {
			h.handleFailoverExhausted(c, err, service.PlatformAnthropic, streamStarted)
		}},
		{"/v1/chat/completions", h.handleCCFailoverExhausted},
		{"/v1/responses", h.handleResponsesFailoverExhausted},
	} {
		t.Run(tc.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
			tc.writeError(c, &service.UpstreamFailoverError{
				StatusCode: http.StatusTooManyRequests,
				Reason:     service.GatewayFailureReasonClaudeFiveHourLimit,
			}, false)

			require.Equal(t, http.StatusTooManyRequests, recorder.Code)
			require.Equal(t, "false", recorder.Header().Get("x-should-retry"))
			body := recorder.Body.String()
			field := "error.type"
			if tc.path == "/v1/responses" {
				field = "error.code"
			}
			require.Equal(t, "rate_limit_error", gjson.Get(body, field).String())
			message := gjson.Get(body, "error.message").String()
			require.Contains(t, message, "five-hour usage limit")
			require.Contains(t, message, "another subscription")
			require.Contains(t, message, "wait for the limit to reset")
			require.Contains(t, message, "add another subscription account")
			require.Contains(t, message, "fallback to API-key accounts")
		})
	}
}

func TestClaudeFiveHourFailoverAfterHeartbeat(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1/chat/completions", "/v1/responses"} {
		t.Run(path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			n, err := c.Writer.WriteString(string(SSEPingFormatComment))
			require.NoError(t, err)
			c.Set(gatewayStreamHeartbeatBytesKey, n)

			h := &GatewayHandler{}
			failoverErr := &service.UpstreamFailoverError{
				StatusCode: http.StatusTooManyRequests,
				Reason:     service.GatewayFailureReasonClaudeFiveHourLimit,
			}
			switch path {
			case "/v1/chat/completions":
				h.handleCCFailoverExhausted(c, failoverErr, true)
			case "/v1/responses":
				h.handleResponsesFailoverExhausted(c, failoverErr, true)
				require.Contains(t, recorder.Body.String(), "event: response.failed")
			default:
				h.handleFailoverExhausted(c, failoverErr, service.PlatformAnthropic, true)
			}

			require.Equal(t, http.StatusOK, recorder.Code)
			require.Empty(t, recorder.Result().Header.Get("x-should-retry"))
			require.Contains(t, recorder.Body.String(), claudeFiveHourLimitMessage)
		})
	}
}

func TestClaudeFiveHourFailoverUnclassifiedRateLimit(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	(&GatewayHandler{}).handleFailoverExhausted(c, &service.UpstreamFailoverError{StatusCode: http.StatusTooManyRequests}, service.PlatformAnthropic, false)

	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.Empty(t, recorder.Header().Get("x-should-retry"))
	require.Equal(t, "rate_limit_error", gjson.Get(recorder.Body.String(), "error.type").String())
	require.Equal(t, "Upstream rate limit exceeded, please retry later", gjson.Get(recorder.Body.String(), "error.message").String())
}

// Composite pools delegate to the OpenAI chat stream, which counts its own
// keepalives. They are not output, so the guidance must still reach the client.
func TestClaudeFiveHourChatFailoverAfterOpenAIKeepalive(t *testing.T) {
	const keepalive = ":\n\n"
	for _, tc := range []struct {
		name         string
		output       string
		wantGuidance bool
	}{
		{name: "keepalive only", wantGuidance: true},
		{name: "after output", output: "data: {}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			n, err := c.Writer.WriteString(keepalive)
			require.NoError(t, err)
			c.Set("openai_stream_keepalive_bytes", n)
			_, err = c.Writer.WriteString(tc.output)
			require.NoError(t, err)

			(&GatewayHandler{}).handleCCFailoverExhausted(c, &service.UpstreamFailoverError{
				StatusCode: http.StatusTooManyRequests,
				Reason:     service.GatewayFailureReasonClaudeFiveHourLimit,
			}, true)

			require.Equal(t, http.StatusOK, recorder.Code)
			require.Empty(t, recorder.Result().Header.Get("x-should-retry"))
			body := recorder.Body.String()
			if !tc.wantGuidance {
				require.Equal(t, keepalive+tc.output, body)
				return
			}
			require.Contains(t, body, `data: {"type":"error","error":{"type":"rate_limit_error"`)
			require.Contains(t, body, claudeFiveHourLimitMessage)
		})
	}
}
