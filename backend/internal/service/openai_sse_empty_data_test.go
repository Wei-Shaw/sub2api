package service

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIResponsesEmptyDataFrames(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const delta = `data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n"
	const done = `data: {"type":"response.completed","response":{"id":"resp_final","usage":{"input_tokens":7,"output_tokens":9}}}` + "\n\n"
	const upstream = "data:\n\ndata: \t\r\n\r\nevent: keepalive\ndata:\n\n" +
		delta + "event: ping\ndata:  \n\ndata\n\n" + done
	for _, tc := range []struct {
		name        string
		passthrough bool
		interval    int
	}{
		{name: "synchronous"},
		{name: "asynchronous", interval: 30},
		{name: "passthrough", passthrough: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(upstream))}
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize, StreamDataIntervalTimeout: tc.interval}}, toolCorrector: NewCodexToolCorrector()}
			account := &Account{ID: 1, Platform: PlatformOpenAI}
			var usage *OpenAIUsage
			if tc.passthrough {
				result, err := svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "model", "model")
				require.NoError(t, err)
				usage = result.usage
			} else {
				result, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "model", "model")
				require.NoError(t, err)
				usage = result.usage
			}
			require.Equal(t, 7, usage.InputTokens)
			require.Equal(t, 9, usage.OutputTokens)
			require.NotContains(t, rec.Body.String(), "event: ping")
			require.NotContains(t, rec.Body.String(), "event: keepalive")
			require.NotRegexp(t, "(?m)^data:?[ \\t]*$", rec.Body.String())
			assertOpenAISSEFrames(t, rec.Body.String(), []string{"response.output_text.delta", "response.completed"})
		})
	}
}

func TestOpenAISSEScannerPreservesNonemptyEvents(t *testing.T) {
	const valid = ": heartbeat\n\nevent: response.output_text.delta\nid: 12\ndata:\ndata: {\"type\":\"response.output_text.delta\",\ndata: \ndata: \"delta\":\" \"}\n\ndata: [DONE]\n\n"
	for _, tc := range []struct{ name, input, want string }{
		{"multiline JSON with blank data", valid, valid},
		{"standalone empty frame", "event: keepalive\ndata:\ndata: \t\n\n" + valid, valid},
		{"empty heartbeat with comment", "event: ping\n: upstream\ndata:\n\n" + valid, valid},
		{"empty heartbeat with metadata", "id: 13\nretry: 5000\nevent: message\ndata:\n\n" + valid, valid},
		{"empty frame at EOF", valid + "event: keepalive\ndata: ", valid},
		{"empty data before JSON", "data:\ndata: {}\n\n", "data:\ndata: {}\n\n"},
		{"explicit failure is not a heartbeat", "event: response.failed\ndata:\n\n", "event: response.failed\ndata:\n\n"},
		{"empty heartbeat before terminal", "data: \n\ndata: [DONE]\n\n", "data: [DONE]\n\n"},
		{"preserve oversized prefix", strings.Repeat("data:\n", 100) + "data: {}\n\n", strings.Repeat("data:\n", 100) + "data: {}\n\n"},
		{"malformed nonempty stays visible", "event: error\ndata: not-json\n\n", "event: error\ndata: not-json\n\n"},
		{"event without data is unchanged", "event: notice\n\n", "event: notice\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scanner := newOpenAISSEJSONDocumentScanner(bufio.NewScanner(strings.NewReader(tc.input)))
			var lines strings.Builder
			for scanner.Scan() {
				_, err := lines.WriteString(scanner.Text())
				require.NoError(t, err)
				require.NoError(t, lines.WriteByte('\n'))
			}
			require.NoError(t, scanner.Err())
			require.Equal(t, tc.want, lines.String())
		})
	}
}
