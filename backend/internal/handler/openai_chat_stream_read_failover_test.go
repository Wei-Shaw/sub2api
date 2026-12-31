//go:build unit

package handler

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The first account sends payload and then loses its HTTP/2 stream after delay.
func serveStreamReadFailover(t *testing.T, path string, accountCount int, payload string, delay time.Duration) (*httptest.ResponseRecorder, *preContentFailoverUpstream) {
	t.Helper()
	return serveMessagesScenario(t, preContentFailoverScenario{
		path:     path,
		accounts: preContentAccounts(accountCount),
		requestBody: `{"model":"gpt-5.4","messages":[{"role":"user","content":"` +
			strings.Repeat("a", 70*1024) + `"}],"stream":true}`,
		respond: func(call int) (*http.Response, error) {
			if call > 1 {
				return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess))), nil
			}
			pr, pw := io.Pipe()
			go func() {
				_, _ = io.WriteString(pw, payload)
				time.Sleep(delay)
				_ = pw.CloseWithError(errors.New("stream error: stream ID 5; INTERNAL_ERROR; received from peer"))
			}()
			return preContentSSEResponse(pr), nil
		},
	})
}

func TestOpenAIChatStreamReadErrorBeforeOutputSwitchesAccount(t *testing.T) {
	for name, delay := range map[string]time.Duration{"nothing written": 0, "keepalive only": 2300 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec, upstream := serveStreamReadFailover(t, "/v1/chat/completions", 2, preContentHandlerCreated, delay)

			body := rec.Body.String()
			require.Equal(t, 2, upstream.calls(), "body: %q", body)
			require.Equal(t, delay > 0, strings.HasPrefix(body, ":\n\n"), "body: %q", body)
			require.Contains(t, body, "answer from second account")
			require.NotContains(t, body, `"error"`)
			require.Equal(t, 1, strings.Count(body, "data: [DONE]"), "body: %q", body)
		})
	}
}

func TestOpenAIMessagesStreamReadErrorBeforeContentSwitchesAccount(t *testing.T) {
	for name, delay := range map[string]time.Duration{"nothing written": 0, "ping only": 2300 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			rec, upstream := serveStreamReadFailover(t, "/v1/messages", 2, preContentHandlerCreated, delay)

			body := rec.Body.String()
			require.Equal(t, 2, upstream.calls(), "body: %q", body)
			require.Equal(t, delay > 0, strings.HasPrefix(body, "event: ping\n"), "body: %q", body)
			require.Equal(t, 1, strings.Count(body, "event: message_start"), "body: %q", body)
			require.Contains(t, body, "answer from second account")
			require.Contains(t, body, "event: message_stop")
			require.NotContains(t, body, "event: error")
		})
	}
}

func TestOpenAIChatStreamReadErrorExhaustedKeepsStableCode(t *testing.T) {
	for name, delay := range map[string]time.Duration{"nothing written": 0, "keepalive only": 2300 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec, upstream := serveStreamReadFailover(t, "/v1/chat/completions", 1, preContentHandlerCreated, delay)

			body := rec.Body.String()
			require.Equal(t, 1, upstream.calls(), "body: %q", body)
			payload := body
			if delay > 0 {
				_, after, found := strings.Cut(body, "event: error\ndata: ")
				require.True(t, found, "body: %q", body)
				payload = after
			} else {
				require.Equal(t, http.StatusBadGateway, rec.Code)
			}
			require.Equal(t, service.OpenAIUpstreamHTTP2StreamErrorCode, gjson.Get(payload, "error.code").String(), "body: %q", body)
			require.Equal(t, "Upstream HTTP/2 stream failed", gjson.Get(payload, "error.message").String())
			require.Equal(t, "upstream_error", gjson.Get(payload, "error.type").String())
		})
	}
}

func TestOpenAIChatStreamReadErrorAfterOutputDoesNotSwitchAccount(t *testing.T) {
	rec, upstream := serveStreamReadFailover(t, "/v1/chat/completions", 2,
		preContentHandlerCreated+`data: {"type":"response.output_text.delta","delta":"partial"}`+"\n\n", 0)

	body := rec.Body.String()
	require.Equal(t, 1, upstream.calls(), "body: %q", body)
	require.Contains(t, body, "partial")
	require.Contains(t, body, service.OpenAIUpstreamHTTP2StreamErrorCode)
	require.NotContains(t, body, "answer from second account")
}
