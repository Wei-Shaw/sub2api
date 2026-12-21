//go:build unit

package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type chatFirstOutputUpstream struct {
	headerDelay, outputDelay, tailDelay time.Duration
	request                             *http.Request
	rejectFirst                         bool
	requests                            int
}

func (u *chatFirstOutputUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.request = req
	u.requests++
	wait := func(d time.Duration) bool {
		select {
		case <-req.Context().Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	if !wait(u.headerDelay) {
		return nil, req.Context().Err()
	}
	if u.rejectFirst && u.requests == 1 {
		return newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: max_output_tokens","param":"max_output_tokens","type":"invalid_request_error"}}`), nil
	}
	reader, writer := io.Pipe()
	go func() {
		defer func() { _ = writer.Close() }()
		_, _ = fmt.Fprint(writer, ": ping\n\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_chat\"}}\n\n")
		if !wait(u.outputDelay) {
			return
		}
		_, _ = fmt.Fprint(writer, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n")
		if wait(u.tailDelay) {
			_, _ = fmt.Fprint(writer, `data: {"type":"response.completed","response":{"id":"resp_chat","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":12,"output_tokens":2}}}`+"\n\n")
		}
	}()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-chat"}}, Body: reader}, nil
}

func (u *chatFirstOutputUpstream) DoWithTLS(req *http.Request, proxy string, id int64, limit int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, limit)
}

func TestOpenAIChatFirstOutputDeadlineAcrossRejectedFieldRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := structuredInputRetryTestConfig()
				cfg.Gateway.OpenAIChatFirstOutputTimeoutEnabled = true
				cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 30
				upstream := &chatFirstOutputUpstream{headerDelay: 20 * time.Second, rejectFirst: true}
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
				body := []byte(fmt.Sprintf(`{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"stream":%t}`, stream))
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
				start := time.Now()
				_, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, newCodexMaxOutputTokensTestOAuthAccount(), body, "", "")
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusGatewayTimeout, failover.StatusCode)
				require.Equal(t, 2, upstream.requests)
				require.Equal(t, 30*time.Second, time.Since(start))
				require.Error(t, upstream.request.Context().Err())
			})
		})
	}
}

func TestOpenAIChatFirstOutputDeadline(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{true, false} {
		for _, tc := range []struct {
			name                      string
			headers, first, tail      int
			disabled, high, keepalive bool
			timeoutAt                 int
		}{
			{name: "headers", headers: 35, timeoutAt: 30},
			{name: "shared deadline after metadata", headers: 20, first: 15, timeoutAt: 30},
			{name: "heartbeat does not count", first: 35, keepalive: true, timeoutAt: 30},
			{name: "long tail", first: 10, tail: 70},
			{name: "high effort override", first: 40, high: true},
			{name: "high effort timeout", first: 65, high: true, timeoutAt: 60},
			{name: "opted out", first: 35, disabled: true},
		} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, tc.name), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					upstream := &chatFirstOutputUpstream{
						headerDelay: time.Duration(tc.headers) * time.Second,
						outputDelay: time.Duration(tc.first) * time.Second,
						tailDelay:   time.Duration(tc.tail) * time.Second,
					}
					cfg := structuredInputRetryTestConfig()
					cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 30
					cfg.Gateway.OpenAIHighEffortFirstOutputTimeoutSeconds = 60
					cfg.Gateway.OpenAIChatFirstOutputTimeoutEnabled = !tc.disabled
					if tc.keepalive {
						cfg.Gateway.StreamKeepaliveInterval = 5
					}
					svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
					effort := "low"
					if tc.high {
						effort = "high"
					}
					body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%t,"reasoning_effort":"%s","messages":[{"role":"user","content":"hi"}]}`, stream, effort))
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
					start := time.Now()
					result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, structuredInputRetryTestAccount(), body, "", "")
					require.NotNil(t, upstream.request)
					require.Equal(t, "/v1/responses", upstream.request.URL.Path)
					if tc.timeoutAt > 0 {
						var failover *UpstreamFailoverError
						require.ErrorAs(t, err, &failover)
						require.Equal(t, http.StatusGatewayTimeout, failover.StatusCode)
						require.True(t, failover.SafeToFailoverAfterWrite)
						require.Equal(t, time.Duration(tc.timeoutAt)*time.Second, time.Since(start))
						require.Nil(t, result)
						require.Error(t, upstream.request.Context().Err())
						require.Empty(t, strings.ReplaceAll(rec.Body.String(), ":\n\n", ""))
						require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
						if tc.keepalive && stream {
							require.NotEmpty(t, rec.Body.String())
						}
						return
					}
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, 12, result.Usage.InputTokens)
					require.Equal(t, 2, result.Usage.OutputTokens)
					require.Contains(t, rec.Body.String(), "hello")
				})
			})
		}
	}
}
