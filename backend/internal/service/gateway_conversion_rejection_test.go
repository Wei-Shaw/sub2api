//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayConversionRejectionBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, body                         string
		messages, anthropicTarget, started bool
	}{
		{"chat parse", `{"model":"gpt-5","messages":"private-value"}`, false, false, false},
		{"chat content", `{"model":"gpt-5","messages":[{"role":"user","content":{"bad":"private-value"}}]}`, false, false, false},
		{"chat after heartbeat", `{"model":"gpt-5","messages":[{"role":"user","content":{"bad":"private-value"}}],"stream":true}`, false, false, true},
		{"anthropic target", `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":{"bad":"private-value"}}]}`, false, true, false},
		{"messages parse", `{"model":"gpt-5","messages":"private-value"}`, true, false, false},
		{"unsupported effort", `{"model":"gpt-6.2-astra","reasoning_effort":"none","messages":[{"role":"user","content":"private-value"}]}`, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			path := "/v1/chat/completions"
			if tc.messages {
				path = "/v1/messages"
			}
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
			if tc.started {
				c.Header("Content-Type", "text/event-stream")
				_, _ = c.Writer.WriteString(": heartbeat\n\n")
				c.Writer.Flush()
			}
			account := structuredInputRetryTestAccount()
			// No upstream transport is installed. Input rejection must precede I/O.
			svc := &OpenAIGatewayService{cfg: structuredInputRetryTestConfig()}
			var err error
			switch {
			case tc.messages:
				_, err = svc.ForwardAsAnthropic(t.Context(), c, account, []byte(tc.body), "", "")
			case tc.anthropicTarget:
				account.Platform = PlatformAnthropic
				_, err = (&GatewayService{cfg: structuredInputRetryTestConfig()}).ForwardAsChatCompletions(t.Context(), c, account, []byte(tc.body), nil)
			default:
				_, err = svc.ForwardAsChatCompletions(t.Context(), c, account, []byte(tc.body), "", "")
			}
			require.Error(t, err)
			var failover *UpstreamFailoverError
			require.NotErrorAs(t, err, &failover)
			require.True(t, IsOpsRequestScopedError(c))
			if tc.started {
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, 1, strings.Count(rec.Body.String(), "data: "))
			} else {
				require.Equal(t, http.StatusBadRequest, rec.Code)
			}
			require.Contains(t, rec.Body.String(), "invalid_request_error")
			require.NotContains(t, rec.Body.String(), "private-value")
		})
	}
}
