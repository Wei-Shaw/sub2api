//go:build unit

package service

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	streamReadFailoverCreated = `data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}` + "\n\n"
	streamReadFailoverDelta   = `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
)

var errStreamReadFailoverHTTP2 = errors.New("stream error: stream ID 5; INTERNAL_ERROR; received from peer")

func newStreamReadFailoverContext(ctx context.Context, path string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx)
	return c, rec
}

func newStreamReadFailoverResponse(body io.ReadCloser) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"upstream-rid"}},
		Body:       body,
	}
}

func streamReadFailoverEvents(c *gin.Context) []*OpsUpstreamErrorEvent {
	value, _ := c.Get(OpsUpstreamErrorsKey)
	events, _ := value.([]*OpsUpstreamErrorEvent)
	return events
}

// requestBodyLen >= 64 KiB keeps the role chunk buffered, as in production.
func runChatStreamReadFailover(c *gin.Context, body io.ReadCloser, keepaliveSeconds, requestBodyLen int) (*OpenAIForwardResult, error) {
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		MaxLineSize: defaultMaxLineSize, StreamKeepaliveInterval: keepaliveSeconds,
	}}}
	return svc.handleChatStreamingResponse(
		newStreamReadFailoverResponse(body), c, &Account{ID: 7, Name: "acc", Platform: PlatformOpenAI},
		"gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now(), requestBodyLen,
	)
}

func TestChatStreamReadErrorPreservesUsageBeforeOutput(t *testing.T) {
	const progress = "data: {\"type\":\"response.in_progress\",\"response\":{\"usage\":{\"input_tokens\":42,\"output_tokens\":7}}}\n\n"
	for _, keepalive := range []int{0, 30} {
		c, rec := newStreamReadFailoverContext(context.Background(), "/v1/chat/completions")
		body := &errTailReader{data: []byte(progress), err: io.ErrUnexpectedEOF}
		result, err := runChatStreamReadFailover(c, body, keepalive, 70*1024)
		require.NotNil(t, result)
		require.Empty(t, rec.Body.String())
		require.Equal(t, 42, result.Usage.InputTokens)
		require.Equal(t, 7, result.Usage.OutputTokens)
		_, stopErr := classifyOpenAIHTTPPartialFailure(c, deliveryTestOAuthAccount(), result, err)
		_, stopped := AsOpenAIUpstreamFailedWithUsage(stopErr)
		require.True(t, stopped, "already billed attempts must not replay")
	}
}

func TestChatStreamReadErrorBeforeOutputFailsOver(t *testing.T) {
	for _, tc := range []struct {
		name      string
		payload   string
		err       error
		keepalive int
		code      string
	}{
		{"http2 reset, no event", "", errStreamReadFailoverHTTP2, 0, OpenAIUpstreamHTTP2StreamErrorCode},
		{"http2 reset, buffered role chunk", streamReadFailoverCreated, errStreamReadFailoverHTTP2, 0, OpenAIUpstreamHTTP2StreamErrorCode},
		{"http2 reset, keepalive loop", streamReadFailoverCreated, errStreamReadFailoverHTTP2, 30, OpenAIUpstreamHTTP2StreamErrorCode},
		{"unexpected EOF", streamReadFailoverCreated, io.ErrUnexpectedEOF, 0, OpenAIUpstreamStreamReadErrorCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newStreamReadFailoverContext(context.Background(), "/v1/chat/completions")

			result, err := runChatStreamReadFailover(c, &errTailReader{data: []byte(tc.payload), err: tc.err}, tc.keepalive, 70*1024)

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Nil(t, result)
			require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
			require.Equal(t, tc.code, failoverErr.StreamReadErrorCode)
			require.Equal(t, tc.code, gjson.GetBytes(failoverErr.ResponseBody, "error.code").String())
			require.Empty(t, rec.Body.String())
			events := streamReadFailoverEvents(c)
			require.Len(t, events, 1)
			require.Equal(t, "failover", events[0].Kind)
			require.Equal(t, int64(7), events[0].AccountID)
			require.Equal(t, "upstream-rid", events[0].UpstreamRequestID)
		})
	}
}

func TestCompatReadErrorFailoverKeepsTempUnschedRuleScope(t *testing.T) {
	type handleFunc func(*OpenAIGatewayService, *http.Response, *gin.Context, *Account, string, string, string, time.Time) (*OpenAIForwardResult, error)
	for name, handle := range map[string]handleFunc{
		"messages stream":   (*OpenAIGatewayService).handleAnthropicStreamingResponse,
		"messages buffered": (*OpenAIGatewayService).handleAnthropicBufferedStreamingResponse,
		"chat buffered":     (*OpenAIGatewayService).handleChatBufferedStreamingResponse,
		"chat stream": func(s *OpenAIGatewayService, resp *http.Response, c *gin.Context, account *Account, originalModel, billingModel, upstreamModel string, startTime time.Time) (*OpenAIForwardResult, error) {
			return s.handleChatStreamingResponse(resp, c, account, originalModel, billingModel, upstreamModel, startTime, 70*1024)
		},
	} {
		for _, scope := range []string{"", TempUnschedScopeModel, TempUnschedScopeAccount} {
			t.Run(name+"/scope="+scope, func(t *testing.T) {
				svc, repo := newStreamFailedTempUnschedService()
				svc.cfg = &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
				account := streamFailedTempUnschedAccount(PlatformOpenAI, streamFailedTempUnschedRule(http.StatusBadGateway, OpenAIUpstreamHTTP2StreamErrorCode, scope))
				c, _ := newStreamReadFailoverContext(context.Background(), "/v1/messages")
				resp := newStreamReadFailoverResponse(&errTailReader{data: []byte(streamReadFailoverCreated), err: errStreamReadFailoverHTTP2})

				_, err := handle(svc, resp, c, account, "client-model", "billing-model", "gpt-5.4", time.Now())

				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				if scope == TempUnschedScopeAccount {
					require.Equal(t, 1, repo.tempCalls)
					require.Empty(t, repo.modelScopes)
				} else {
					require.Zero(t, repo.tempCalls)
					require.Equal(t, []string{"gpt-5.4"}, repo.modelScopes)
				}
			})
		}
	}
}

func TestChatStreamReadErrorAfterKeepaliveOnlyFailsOver(t *testing.T) {
	c, rec := newStreamReadFailoverContext(context.Background(), "/v1/chat/completions")
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, streamReadFailoverCreated)
		time.Sleep(2300 * time.Millisecond)
		_ = pw.CloseWithError(errStreamReadFailoverHTTP2)
	}()

	_, err := runChatStreamReadFailover(c, pr, 1, 70*1024)

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Regexp(t, `^(:\n\n)+$`, rec.Body.String())
}

func TestChatStreamReadErrorAfterOutputIsOnlyRecorded(t *testing.T) {
	for _, keepalive := range []int{0, 30} {
		c, rec := newStreamReadFailoverContext(context.Background(), "/v1/chat/completions")

		result, err := runChatStreamReadFailover(c, &errTailReader{data: []byte(streamReadFailoverDelta), err: errStreamReadFailoverHTTP2}, keepalive, 0)

		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr))
		require.NotNil(t, result)
		code, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
		require.True(t, ok)
		require.Equal(t, OpenAIUpstreamHTTP2StreamErrorCode, code)
		require.Contains(t, rec.Body.String(), "partial")
		require.NotContains(t, rec.Body.String(), `"error"`)
		events := streamReadFailoverEvents(c)
		require.Len(t, events, 1)
		require.Equal(t, openAIStreamFailedAfterOutputKind, events[0].Kind)
	}
}

func TestChatStreamReadErrorDoesNotFailOverOnClientCancelOrLineLimit(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{"canceled read", context.Background(), context.Canceled},
		{"transport error after client cancel", canceled, errStreamReadFailoverHTTP2},
		{"local line limit", context.Background(), bufio.ErrTooLong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newStreamReadFailoverContext(tc.ctx, "/v1/chat/completions")

			_, err := runChatStreamReadFailover(c, &errTailReader{err: tc.err}, 0, 0)

			require.ErrorIs(t, err, tc.err)
			var failoverErr *UpstreamFailoverError
			require.False(t, errors.As(err, &failoverErr))
			require.Empty(t, streamReadFailoverEvents(c))
			require.Empty(t, rec.Body.String())
		})
	}
}

func TestResponsesStreamReadErrorAfterOutputIsRecorded(t *testing.T) {
	for _, tc := range []struct {
		name        string
		passthrough bool
		wantBody    string
	}{
		{"native", false, streamReadFailoverDelta + "event: error\n" +
			`data: {"type":"error","sequence_number":0,"code":"upstream_http2_stream_error","message":"Upstream HTTP/2 stream failed","param":null}` + "\n\n"},
		{"passthrough", true, streamReadFailoverDelta},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(ctx context.Context) (*gin.Context, *httptest.ResponseRecorder, error) {
				c, rec := newStreamReadFailoverContext(ctx, "/v1/responses")
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
				resp := newStreamReadFailoverResponse(&errTailReader{data: []byte(streamReadFailoverDelta), err: errStreamReadFailoverHTTP2})
				account := &Account{ID: 7, Name: "acc", Platform: PlatformOpenAI}
				var err error
				if tc.passthrough {
					_, err = svc.handleStreamingResponsePassthrough(ctx, resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleStreamingResponse(ctx, resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
				}
				return c, rec, err
			}

			c, rec, err := run(context.Background())
			require.ErrorIs(t, err, errStreamReadFailoverHTTP2)
			require.Equal(t, tc.wantBody, rec.Body.String(), "client bytes must not change")
			events := streamReadFailoverEvents(c)
			require.Len(t, events, 1)
			require.Equal(t, openAIStreamFailedAfterOutputKind, events[0].Kind)
			require.Equal(t, tc.passthrough, events[0].Passthrough)
			require.Equal(t, "upstream-rid", events[0].UpstreamRequestID)
			require.Contains(t, events[0].Message, "INTERNAL_ERROR")

			canceled, cancel := context.WithCancel(context.Background())
			cancel()
			c, _, err = run(canceled)
			require.Error(t, err)
			require.Empty(t, streamReadFailoverEvents(c), "client cancellation is not an upstream failure")
		})
	}
}
