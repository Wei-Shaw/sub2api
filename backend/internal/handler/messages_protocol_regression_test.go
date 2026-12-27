//go:build unit

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

func TestOpenAIMessagesProfitVetoAfterPing(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Header("Content-Type", "text/event-stream")
	_, err := io.WriteString(c.Writer, string(SSEPingFormatComment))
	require.NoError(t, err)
	c.Writer.Flush()
	(&OpenAIGatewayHandler{}).handleOpenAIProfitVetoExhausted(c, true, zap.NewNop(), maxProfitVetoAttempts)
	require.Equal(t, http.StatusOK, rec.Result().StatusCode)
	require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
	event, data, ok := strings.Cut(rec.Body.String(), "\ndata: ")
	require.True(t, ok)
	require.Equal(t, string(SSEPingFormatComment)+"event: error", event)
	require.True(t, gjson.Valid(data))
	require.Equal(t, "error", gjson.Get(data, "type").String())
	require.Equal(t, "api_error", gjson.Get(data, "error.type").String())
	require.Equal(t, profitVetoExhaustedMessage, gjson.Get(data, "error.message").String())
	se, ok := service.GetOpsStreamError(c)
	require.True(t, ok)
	require.Equal(t, http.StatusServiceUnavailable, se.IntendedStatus)
}

func TestOpenAIMessagesMissingDependencies(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{Platform: service.PlatformOpenAI, AllowMessagesDispatch: true}})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
	(&OpenAIGatewayHandler{}).Messages(c)
	require.Equal(t, http.StatusServiceUnavailable, rec.Result().StatusCode)
	require.Contains(t, rec.Result().Header.Get("Content-Type"), "application/json")
	require.JSONEq(t, `{"type":"error","error":{"type":"api_error","message":"Service temporarily unavailable"}}`, rec.Body.String())
}

func TestOpenAISlotTimeoutProtocol(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		for _, slot := range []string{"user", "account"} {
			t.Run(path+"/"+slot, func(t *testing.T) {
				rec := serveSlotDenial(t, path, true, slot == "account", false)
				require.Equal(t, http.StatusOK, rec.Result().StatusCode)
				require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
				event, data, ok := strings.Cut(rec.Body.String(), "\ndata: ")
				require.True(t, ok)
				require.True(t, gjson.Valid(data))
				if path == "/v1/responses" {
					require.Equal(t, string(SSEPingFormatComment)+"event: response.failed", event)
					require.Equal(t, "response.failed", gjson.Get(data, "type").String())
					require.Equal(t, gatewayConcurrencyLimitCode, gjson.Get(data, "response.error.code").String())
				} else {
					require.Equal(t, string(SSEPingFormatComment)+"event: error", event)
					require.False(t, gjson.Get(data, "type").Exists())
					require.Equal(t, "rate_limit_error", gjson.Get(data, "error.type").String())
					require.Equal(t, gatewayConcurrencyLimitCode, gjson.Get(data, "error.code").String())
				}
			})
		}
	}
}

func TestOpenAIMessagesSuccessfulStream(t *testing.T) {
	rec, upstream := serveMessagesScenario(t, preContentFailoverScenario{
		accounts: preContentAccounts(1),
		respond: func(int) (*http.Response, error) {
			return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess))), nil
		},
	})
	require.Equal(t, 1, upstream.calls())
	require.Equal(t, http.StatusOK, rec.Result().StatusCode)
	require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
	body := rec.Body.String()
	require.Equal(t, 1, strings.Count(body, "event: message_start\n"))
	require.Contains(t, body, "answer from second account")
	require.Equal(t, 1, strings.Count(body, "event: message_stop\n"))
	require.NotContains(t, body, "event: error")
	for frame := range strings.SplitSeq(strings.TrimSpace(body), "\n\n") {
		event, data, ok := strings.Cut(frame, "\ndata: ")
		require.True(t, ok)
		require.Equal(t, event, "event: "+gjson.Get(data, "type").String())
	}
}
