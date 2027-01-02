//go:build unit

package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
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

const (
	preContentCreatedFrame   = `data: {"type":"response.created","response":{"id":"resp_pre","object":"response","model":"gpt-5.4","status":"in_progress","output":[]}}` + "\n\n"
	preContentFailoverFailed = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"An error occurred while processing your request."}}}` + "\n\n"
)

func newPreContentContext() (*httptest.ResponseRecorder, *gin.Context, []byte) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":true}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return rec, c, body
}

func forwardPreContent(t *testing.T, cfg *config.Config, header http.Header, upstreamBody io.ReadCloser) (*httptest.ResponseRecorder, *gin.Context, error) {
	t.Helper()
	rec, c, body := newPreContentContext()
	if header == nil {
		header = http.Header{}
	}
	header.Set("Content-Type", "text/event-stream")
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: header, Body: upstreamBody}}
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, responseHeaderFilter: compileResponseHeaderFilter(cfg)}
	_, err := svc.ForwardAsAnthropic(context.Background(), c, rawChatCompletionsTestAccount(), body, "", "")
	return rec, c, err
}

func TestForwardAsAnthropic_PreContentFailedFailsOver(t *testing.T) {
	stream := preContentCreatedFrame +
		`data: {"type":"response.in_progress","response":{"id":"resp_pre","object":"response","model":"gpt-5.4","status":"in_progress","output":[]}}` + "\n\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}` + "\n\n" +
		preContentFailoverFailed
	rec, c, err := forwardPreContent(t, rawChatCompletionsTestConfig(), nil, io.NopCloser(strings.NewReader(stream)))

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "failure before content must fail over: %T: %v", err, err)
	require.Empty(t, rec.Body.String())
	require.False(t, c.Writer.Written())
}

func TestForwardAsAnthropic_PreContentMissingTerminalFailsOver(t *testing.T) {
	rec, c, err := forwardPreContent(t, rawChatCompletionsTestConfig(), nil, io.NopCloser(strings.NewReader(preContentCreatedFrame)))

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "EOF without a terminal event before content must fail over: %T: %v", err, err)
	require.Empty(t, rec.Body.String())
	require.False(t, c.Writer.Written())
}

func TestForwardAsAnthropic_PreContentReadErrorFailsOver(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		keepalive int
		code      string
	}{
		{"http2 reset", errStreamReadFailoverHTTP2, 0, OpenAIUpstreamHTTP2StreamErrorCode},
		{"http2 reset, keepalive loop", errStreamReadFailoverHTTP2, 30, OpenAIUpstreamHTTP2StreamErrorCode},
		{"unexpected EOF", io.ErrUnexpectedEOF, 0, OpenAIUpstreamStreamReadErrorCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := rawChatCompletionsTestConfig()
			cfg.Gateway.StreamKeepaliveInterval = tc.keepalive
			rec, c, err := forwardPreContent(t, cfg, nil, &errTailReader{data: []byte(preContentCreatedFrame), err: tc.err})

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, tc.code, failoverErr.StreamReadErrorCode)
			require.Empty(t, rec.Body.String())
			require.False(t, c.Writer.Written())
		})
	}
}

func TestForwardAsAnthropic_PreContentReadErrorAfterPingFailsOver(t *testing.T) {
	cfg := rawChatCompletionsTestConfig()
	cfg.Gateway.StreamKeepaliveInterval = 1
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, preContentCreatedFrame)
		time.Sleep(1300 * time.Millisecond)
		_ = pw.CloseWithError(errStreamReadFailoverHTTP2)
	}()
	rec, _, err := forwardPreContent(t, cfg, nil, pr)

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Regexp(t, `^(event: ping\ndata: \{"type":"ping"\}\n\n)+$`, rec.Body.String())
}

func TestForwardAsAnthropic_PreContentReadErrorAfterFailedPingDoesNotFailOver(t *testing.T) {
	cfg := rawChatCompletionsTestConfig()
	cfg.Gateway.StreamKeepaliveInterval = 1
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, preContentCreatedFrame)
		time.Sleep(1300 * time.Millisecond)
		_ = pw.CloseWithError(errStreamReadFailoverHTTP2)
	}()
	_, c, body := newPreContentContext()
	c.Writer = &failingGinWriter{ResponseWriter: c.Writer}
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: &httpUpstreamRecorder{resp: newStreamReadFailoverResponse(pr)}}
	result, err := svc.ForwardAsAnthropic(context.Background(), c, rawChatCompletionsTestAccount(), body, "", "")

	require.ErrorIs(t, err, errStreamReadFailoverHTTP2)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.NotNil(t, result)
	require.True(t, result.ClientDisconnect)
	require.Empty(t, streamReadFailoverEvents(c))
}

func TestForwardAsAnthropic_PreContentReadErrorDoesNotFailOverOnClientCancelOrLineLimit(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{"client cancel", canceled, errStreamReadFailoverHTTP2},
		{"local line limit", context.Background(), bufio.ErrTooLong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, c, body := newPreContentContext()
			c.Request = c.Request.WithContext(tc.ctx)
			upstream := &httpUpstreamRecorder{resp: newStreamReadFailoverResponse(&errTailReader{data: []byte(preContentCreatedFrame), err: tc.err})}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			_, err := svc.ForwardAsAnthropic(context.Background(), c, rawChatCompletionsTestAccount(), body, "", "")

			require.ErrorIs(t, err, tc.err)
			var failoverErr *UpstreamFailoverError
			require.False(t, errors.As(err, &failoverErr))
			require.Empty(t, streamReadFailoverEvents(c))
			require.Contains(t, rec.Body.String(), "message_start")
		})
	}
}

func TestForwardAsAnthropic_PreContentPingKeepsFailover(t *testing.T) {
	cfg := rawChatCompletionsTestConfig()
	cfg.Gateway.StreamKeepaliveInterval = 1
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, preContentCreatedFrame)
		time.Sleep(1300 * time.Millisecond)
		_, _ = io.WriteString(pw, preContentFailoverFailed)
		_ = pw.Close()
	}()
	rec, c, err := forwardPreContent(t, cfg, http.Header{"X-Request-Id": []string{"attempt-1"}}, pr)

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "ping-only output must keep failover: %T: %v", err, err)
	body := rec.Body.String()
	require.GreaterOrEqual(t, strings.Count(body, "event: ping"), 1)
	require.NotContains(t, body, "message_start")
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Empty(t, rec.Header().Get("X-Request-Id"), "account headers must stay private while the prelude is held")
	require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
}

func TestForwardAsAnthropic_ContentReleasedNeverFailsOver(t *testing.T) {
	stream := preContentCreatedFrame +
		`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"partial"}` + "\n\n" +
		preContentFailoverFailed
	rec, c, err := forwardPreContent(t, rawChatCompletionsTestConfig(), nil, io.NopCloser(strings.NewReader(stream)))

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "released content must not fail over: %v", err)
	body := rec.Body.String()
	start := strings.Index(body, "event: message_start")
	text := strings.Index(body, `"text":"partial"`)
	errEvt := strings.Index(body, "event: error")
	require.True(t, start >= 0 && text > start && errEvt > text, "body order: %q", body)
	require.Contains(t, body, `"status_code":`)
	mark, marked := GetOpsStreamError(c)
	require.True(t, marked, "released stream errors must remain visible to request-result logging")
	require.GreaterOrEqual(t, mark.IntendedStatus, 400)
}

func TestForwardAsAnthropic_InterruptedAfterContent(t *testing.T) {
	const partial = preContentCreatedFrame + `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
	for _, tc := range []struct {
		name, tail string
		readErr    error
		keepalive  int
	}{
		{"eof", "", io.EOF, 0},
		{"eof_with_keepalive", "", io.EOF, 15},
		{"done_without_terminal", "data: [DONE]\n\n", io.EOF, 0},
		{"done_with_keepalive", "data: [DONE]\n\n", io.EOF, 15},
		{"read_error", "", io.ErrUnexpectedEOF, 0},
		{"read_error_with_keepalive", "", io.ErrUnexpectedEOF, 15},
		{"upstream_canceled", "", context.Canceled, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := rawChatCompletionsTestConfig()
			cfg.Gateway.StreamKeepaliveInterval = tc.keepalive
			rec, _, err := forwardPreContent(t, cfg, nil, &errTailReader{data: []byte(partial + tc.tail), err: tc.readErr})
			if tc.readErr == io.EOF {
				require.ErrorContains(t, err, "missing terminal event")
			} else {
				require.ErrorIs(t, err, tc.readErr)
			}
			var failoverErr *UpstreamFailoverError
			require.False(t, errors.As(err, &failoverErr))
			require.Equal(t, http.StatusOK, rec.Code)
			before, last, ok := strings.Cut(rec.Body.String(), "\n\nevent: error\ndata: ")
			require.True(t, ok)
			require.Contains(t, before, `"text":"partial"`)
			require.NotContains(t, before, "event: message_stop")
			require.True(t, strings.HasSuffix(last, "\n\n"))
			require.JSONEq(t, `{"type":"error","error":{"type":"api_error","message":"Upstream stream interrupted"}}`, last)
		})
	}
}

func TestForwardAsAnthropic_InterruptedAfterClientCancel(t *testing.T) {
	_, _, body := newPreContentContext()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writer := &cancelOnFirstWriteResponseWriter{cancel: cancel}
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", bytes.NewReader(body))
	stream := preContentCreatedFrame + `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       &errTailReader{data: []byte(stream), err: io.ErrUnexpectedEOF},
	}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	_, err := svc.ForwardAsAnthropic(ctx, c, rawChatCompletionsTestAccount(), body, "", "")
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.Contains(t, writer.body.String(), `"text":"partial"`)
	require.NotContains(t, writer.body.String(), "event: error")
	require.Zero(t, c.GetInt(OpsUpstreamStatusCodeKey))
	events, _ := c.Get(OpsUpstreamErrorsKey)
	require.Empty(t, events)
}

func TestForwardAsAnthropic_TerminalBeforeContentReleasesPrelude(t *testing.T) {
	stream := preContentCreatedFrame +
		`data: {"type":"response.completed","response":{"id":"resp_pre","object":"response","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":0,"total_tokens":3}}}` + "\n\n"
	rec, _, err := forwardPreContent(t, rawChatCompletionsTestConfig(), nil, io.NopCloser(strings.NewReader(stream)))

	require.NoError(t, err)
	body := rec.Body.String()
	start := strings.Index(body, "event: message_start")
	delta := strings.Index(body, "event: message_delta")
	stop := strings.Index(body, "event: message_stop")
	require.True(t, start >= 0 && delta > start && stop > delta, "body order: %q", body)
}

func TestForwardAsAnthropic_IntervalTimeoutReleasesPrelude(t *testing.T) {
	cfg := rawChatCompletionsTestConfig()
	cfg.Gateway.StreamDataIntervalTimeout = 1
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	go func() {
		_, _ = io.WriteString(pw, preContentCreatedFrame)
	}()
	rec, _, err := forwardPreContent(t, cfg, nil, pr)

	require.Error(t, err)
	require.Contains(t, err.Error(), "stream data interval timeout")
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.Contains(t, rec.Body.String(), "message_start")
}

func TestWriteAnthropicErrorAfterCommittedSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	setSSEHeaders(c)
	_, err := io.WriteString(c.Writer, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
	require.NoError(t, err)

	writeAnthropicError(c, http.StatusBadRequest, "invalid_request_error", "prompt is too long")

	body := rec.Body.String()
	require.True(t, strings.HasSuffix(body, "event: error\ndata: {\"error\":{\"message\":\"prompt is too long\",\"type\":\"invalid_request_error\"},\"type\":\"error\"}\n\n"), "body: %q", body)
	for _, line := range strings.Split(body, "\n") {
		require.False(t, strings.HasPrefix(line, "{"), "bare JSON line in SSE body: %q", line)
	}
}

func TestForwardAsAnthropic_OpenCodeUnsupportedModelAfterCommittedSSEIsSSEError(t *testing.T) {
	rec, c, body := newPreContentContext()
	body = []byte(`{"model":"gemini-3-pro","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":true}`)
	setSSEHeaders(c)
	_, err := io.WriteString(c.Writer, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
	require.NoError(t, err)
	account := &Account{
		ID: 1, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://upstream.example"},
	}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}

	_, err = svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")

	require.Error(t, err)
	out := rec.Body.String()
	lastEvent := out[strings.LastIndex(strings.TrimRight(out, "\n"), "\n\n")+2:]
	require.True(t, strings.HasPrefix(lastEvent, "event: error\ndata: {"), "last event: %q", lastEvent)
	for _, line := range strings.Split(out, "\n") {
		require.False(t, strings.HasPrefix(line, "{"), "bare JSON line in SSE body: %q", line)
	}
}

// A ping may commit SSE before there is any translated prelude to release.
func TestAnthropicTerminalFailureAfterPingPreservesSSEAndRequestResult(t *testing.T) {
	rec, c, _ := newPreContentContext()
	setSSEHeaders(c)
	_, err := io.WriteString(c.Writer, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
	require.NoError(t, err)
	payload := `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"context_length_exceeded","message":"prompt is too long"}}}` + "\n\n"
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(payload))}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
	_, err = svc.handleAnthropicStreamingResponse(resp, c, rawChatCompletionsTestAccount(), "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now())
	require.Error(t, err)
	require.Contains(t, rec.Body.String(), "event: error\ndata: ")
	require.Contains(t, rec.Body.String(), `"code":"context_length_exceeded"`)
	require.Contains(t, rec.Body.String(), `"status_code":`)
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		require.False(t, strings.HasPrefix(line, "{"), "bare JSON must not be appended to committed SSE")
	}
	_, marked := GetOpsStreamError(c)
	require.True(t, marked)
}

// The nested terminal usage takes precedence without losing explicit-zero reporting.
func TestAnthropicTerminalUsagePreservesReportedAndNestedPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		payload  string
		reported bool
		input    int
		output   int
	}{
		{"nested_wins", `{"type":"response.completed","usage":{"input_tokens":99,"output_tokens":88},"response":{"id":"resp_usage","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":2}}}`, true, 3, 2},
		{"explicit_zero", `{"type":"response.completed","response":{"id":"resp_usage","status":"completed","output":[],"usage":{"input_tokens":0,"output_tokens":0}}}`, true, 0, 0},
		{"missing", `{"type":"response.completed","response":{"id":"resp_usage","status":"completed","output":[]}}`, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, c, _ := newPreContentContext()
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + tc.payload + "\n\n"))}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
			result, err := svc.handleAnthropicStreamingResponse(resp, c, rawChatCompletionsTestAccount(), "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now())
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.reported, result.Usage.Reported)
			require.Equal(t, tc.input, result.Usage.InputTokens)
			require.Equal(t, tc.output, result.Usage.OutputTokens)
		})
	}
}
