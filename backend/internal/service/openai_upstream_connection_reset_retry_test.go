package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 移植自上游 Wei-Shaw/sub2api cbde784ed（issue #8933），并补充 fork 专属场景：
// 收窄后的重置判定、与加密内容恢复（beginAttempt / 语义重试）叠加时的幂等性、
// 重放与原请求共用首字超时截止时间。
//
// CDN 重置一条上游 HTTP/2 连接，复用其上的所有流一起失败。重置发生在连接建立
// 之后、首字节到达客户端之前时，Forward 必须在同一账号上重放一次，而不是换号。
// 这些测试钉住重放窗口：首字前重置重放一次，首字后不重放，超时/取消不重放，
// 请求体不可重建不重放。

const openAIResetRetryCompletedStream = "event: response.created\n" +
	`data: {"type":"response.created","response":{"id":"resp_reset_retry","status":"in_progress"}}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","delta":"recovered","output_index":0}` + "\n\n" +
	"event: response.completed\n" +
	`data: {"type":"response.completed","response":{"id":"resp_reset_retry","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"recovered"}]}],"usage":{"input_tokens":5,"output_tokens":2}}}` + "\n\n"

// openAIResetRetryUpstream 按尝试序号编排上游结果，并记录每次的请求体，
// 用来比较重放与原请求。
type openAIResetRetryUpstream struct {
	responses []*http.Response
	errors    []error
	// attempts 中非 nil 的项优先于 responses/errors：用于模拟延迟或在发送时
	// 观察 gin 上下文里的状态。
	attempts []func(req *http.Request) (*http.Response, error)
	// clearGetBody 模拟一次性请求体：第一次发送后无法再用 GetBody 重建。
	clearGetBody bool

	requests []*http.Request
	bodies   [][]byte
}

func (u *openAIResetRetryUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	attempt := len(u.requests)
	u.requests = append(u.requests, req)
	if req.Body != nil {
		body, readErr := io.ReadAll(req.Body)
		if readErr == nil {
			u.bodies = append(u.bodies, append([]byte(nil), body...))
			_ = req.Body.Close()
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
	}
	if u.clearGetBody {
		req.GetBody = nil
	}
	if attempt < len(u.attempts) && u.attempts[attempt] != nil {
		return u.attempts[attempt](req)
	}
	if attempt < len(u.errors) && u.errors[attempt] != nil {
		return nil, u.errors[attempt]
	}
	if attempt < len(u.responses) && u.responses[attempt] != nil {
		return u.responses[attempt], nil
	}
	return nil, errors.New("unexpected upstream attempt")
}

func (u *openAIResetRetryUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func newOpenAIResetRetryForward(t *testing.T, upstream HTTPUpstream, ctx context.Context) (*gin.Context, *httptest.ResponseRecorder, []byte, *OpenAIGatewayService) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5.5","stream":true,"input":[{"type":"message","role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	if ctx == nil {
		ctx = context.Background()
	}
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)).WithContext(ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec, body, &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
}

func newOpenAIResetRetryAccount() *Account {
	return &Account{
		ID:          8933,
		Name:        "openai-oauth",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-account"},
		Status:      StatusActive,
		Schedulable: true,
	}
}

// 生产上 OpenAI 侧全是未开 openai_passthrough 的 API-key 号，主路径按它再测一遍。
func newOpenAIResetRetryAPIKeyAccount() *Account {
	return &Account{
		ID:          1114,
		Name:        "synthetic-apikey",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 3,
		Credentials: map[string]any{"api_key": "synthetic-test-only", "base_url": "https://example.com"},
		Extra:       map[string]any{"use_responses_api": true},
		Status:      StatusActive,
		Schedulable: true,
	}
}

// openAIResetRetryReplayEvents 返回 ops 里的同号重放标记事件。
func openAIResetRetryReplayEvents(c *gin.Context) []*OpsUpstreamErrorEvent {
	v, _ := c.Get(OpsUpstreamErrorsKey)
	events, _ := v.([]*OpsUpstreamErrorEvent)
	var out []*OpsUpstreamErrorEvent
	for _, ev := range events {
		if ev != nil && ev.Kind == "same_account_retry" && strings.HasPrefix(ev.Message, openAIUpstreamResetReplayOpsMessage) {
			out = append(out, ev)
		}
	}
	return out
}

func openAIResetRetryStreamResponse(requestID string, body io.ReadCloser) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{requestID}},
		Body:       body,
	}
}

func openAIResetRetryResetStream(requestID string, err error) *http.Response {
	return openAIResetRetryStreamResponse(requestID, &openAIStreamReadThenErrorCloser{
		reader: strings.NewReader(""),
		err:    err,
	})
}

// 首字节前连接被重置：同号重放一次后成功，客户端拿到完整响应。
func TestOpenAIForwardRetriesConnectionResetBeforeOutputOnSameAccount(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account func() *Account
	}{
		{name: "oauth", account: newOpenAIResetRetryAccount},
		{name: "apikey", account: newOpenAIResetRetryAPIKeyAccount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAIResetRetryUpstream{
				responses: []*http.Response{
					openAIResetRetryResetStream("rid-reset-before-output", syscall.ECONNRESET),
					openAIResetRetryStreamResponse("rid-retry-ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
				},
			}
			c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

			result, err := svc.Forward(c.Request.Context(), c, tc.account(), body)

			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.requests, 2, "reset before any client byte must be replayed exactly once")
			require.Equal(t, upstream.requests[0].URL.String(), upstream.requests[1].URL.String(),
				"the replay must stay on the same upstream endpoint/account")
			require.Len(t, upstream.bodies, 2)
			require.Equal(t, upstream.bodies[0], upstream.bodies[1], "the replay must resend the original request body")
			require.Equal(t, 5, result.Usage.InputTokens)
			require.Contains(t, rec.Body.String(), "response.completed")
			require.NotContains(t, rec.Body.String(), "upstream_stream_read_error")
			replays := openAIResetRetryReplayEvents(c)
			require.Len(t, replays, 1, "the replay must leave one same_account_retry ops marker")
			require.Equal(t, tc.account().ID, replays[0].AccountID)
		})
	}
}

// 响应头到达前连接被重置：同号重放一次后成功。包含 fork PING 探测报出的
// "http2: client connection lost"。
func TestOpenAIForwardRetriesTransportConnectionResetBeforeResponseHeaders(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "econnreset", err: syscall.ECONNRESET},
		{name: "http2_client_connection_lost", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: errors.New("http2: client connection lost")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAIResetRetryUpstream{
				errors: []error{tc.err, nil},
				responses: []*http.Response{
					nil,
					openAIResetRetryStreamResponse("rid-retry-after-header-reset", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
				},
			}
			c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

			result, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAPIKeyAccount(), body)

			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.requests, 2, "a reset before response headers must be replayed exactly once")
			require.Len(t, upstream.bodies, 2)
			require.Equal(t, upstream.bodies[0], upstream.bodies[1], "the replay must resend the original request body")
			require.Equal(t, 5, result.Usage.InputTokens)
			require.Contains(t, rec.Body.String(), "response.completed")
			replays := openAIResetRetryReplayEvents(c)
			require.Len(t, replays, 1, "the replay must leave one same_account_retry ops marker")
			require.Equal(t, int64(1114), replays[0].AccountID)
			v, _ := c.Get(OpsUpstreamErrorsKey)
			events, _ := v.([]*OpsUpstreamErrorEvent)
			for _, ev := range events {
				require.NotEqual(t, "request_error", ev.Kind, "a replayed reset must not take the transport failover path")
			}
		})
	}
}

// 重放本身再次被重置：整个请求只多试一次，随后按原错误返回 failover。
func TestOpenAIForwardRetriesConnectionResetOnlyOnce(t *testing.T) {
	upstream := &openAIResetRetryUpstream{responses: []*http.Response{
		openAIResetRetryResetStream("rid-reset-first", syscall.ECONNRESET),
		openAIResetRetryResetStream("rid-reset-second", syscall.ECONNRESET),
	}}
	c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

	_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	require.Len(t, upstream.requests, 2, "a second reset must not start a third attempt")
}

// 先在响应头前被重置、重放又在流里被重置：两种形态共用同一次额度。
func TestOpenAIForwardConnectionResetBudgetIsSharedAcrossTransportAndStream(t *testing.T) {
	upstream := &openAIResetRetryUpstream{
		errors: []error{syscall.ECONNRESET, nil, nil},
		responses: []*http.Response{
			nil,
			openAIResetRetryResetStream("rid-reset-second", syscall.ECONNRESET),
			openAIResetRetryStreamResponse("rid-unused", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
		},
	}
	c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

	_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAPIKeyAccount(), body)

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Len(t, upstream.requests, 2, "transport and stream resets share one replay")
}

// 已经向客户端写出字节后再重置：SSE 无法续传，不得重放（回归）。
func TestOpenAIForwardDoesNotRetryConnectionResetAfterClientOutput(t *testing.T) {
	upstream := &openAIResetRetryUpstream{
		responses: []*http.Response{
			openAIResetRetryStreamResponse("rid-reset-after-output", &openAIStreamReadThenErrorCloser{
				reader: strings.NewReader("event: response.output_text.delta\n" +
					`data: {"type":"response.output_text.delta","delta":"partial","output_index":0}` + "\n\n"),
				err: syscall.ECONNRESET,
			}),
		},
	}
	c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

	_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)

	require.Error(t, err)
	require.Contains(t, err.Error(), "stream read error")
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "a post-output reset cannot be replayed")
	require.Len(t, upstream.requests, 1, "no replay once bytes reached the client")
	require.Contains(t, rec.Body.String(), "partial")
}

// 超时 / 客户端取消不是共享连接被重置，不得重放。
func TestOpenAIForwardDoesNotRetryConnectionResetOnTimeoutOrCancel(t *testing.T) {
	timeoutErr := &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: &net.OpError{
		Op: "read", Net: "tcp", Err: openAIResetRetryTimeoutError{},
	}}
	for _, tc := range []struct {
		name string
		err  error
		ctx  context.Context
	}{
		{name: "deadline_exceeded", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: context.DeadlineExceeded}},
		{name: "network_timeout", err: timeoutErr},
		{name: "client_canceled", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: syscall.ECONNRESET}, ctx: canceledOpenAIResetRetryContext()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAIResetRetryUpstream{
				errors: []error{tc.err},
				responses: []*http.Response{
					openAIResetRetryStreamResponse("rid-unused", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
				},
			}
			c, _, body, svc := newOpenAIResetRetryForward(t, upstream, tc.ctx)

			_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)

			require.Error(t, err)
			require.Len(t, upstream.requests, 1, "timeout/cancel must not be replayed")
		})
	}
}

// fork 收窄：裸 EOF、拨号/代理/TLS 握手阶段的重置都不重放，继续走原有换号。
func TestOpenAIForwardDoesNotRetryBareEOFOrDialPhaseReset(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "bare_eof", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: io.EOF}},
		{name: "proxyconnect_reset", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: &net.OpError{
			Op: "proxyconnect", Net: "tcp", Err: syscall.ECONNRESET,
		}}},
		{name: "tls_fingerprint_handshake_reset", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: errors.Join(
			errors.New("TLS handshake failed"), syscall.ECONNRESET,
		)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAIResetRetryUpstream{
				errors: []error{tc.err},
				responses: []*http.Response{
					openAIResetRetryStreamResponse("rid-unused", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
				},
			}
			c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

			_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAPIKeyAccount(), body)

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr, "existing transport failover must still own this error")
			require.Len(t, upstream.requests, 1, "dial-phase or bare EOF failures must not be replayed")
		})
	}
}

// body 不可重放（GetBody 为空）时放弃重放，返回原错误。
func TestOpenAIForwardDoesNotRetryConnectionResetWhenBodyIsNotReplayable(t *testing.T) {
	upstream := &openAIResetRetryUpstream{
		clearGetBody: true,
		errors:       []error{syscall.ECONNRESET},
		responses: []*http.Response{
			openAIResetRetryStreamResponse("rid-unused", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
		},
	}
	c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

	_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	require.Len(t, upstream.requests, 1, "a body that cannot be recreated must not be replayed")
}

// 被重置的那次尝试暂存了 SSE 的 Content-Type；重放拿到 JSON 错误时必须按 JSON 下发。
func TestOpenAIForwardConnectionResetReplayDropsStagedSSEContentType(t *testing.T) {
	upstream := &openAIResetRetryUpstream{
		responses: []*http.Response{
			openAIResetRetryResetStream("rid-reset", syscall.ECONNRESET),
			{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"synthetic_bad_request","message":"synthetic bad request"}}`)),
			},
		},
	}
	c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

	_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAPIKeyAccount(), body)

	require.Error(t, err)
	require.Len(t, upstream.requests, 2)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.NotContains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
}

// 重放与原请求共用 startTime 起算的首字超时截止时间：第一次在 600ms 时被重置，
// 重放卡住，必须在原截止时间（约 1s）超时，而不是重新计时到 1.6s。
func TestOpenAIForwardConnectionResetReplaySharesFirstOutputDeadline(t *testing.T) {
	resetAfterDelay := func(*http.Request) (*http.Response, error) {
		time.Sleep(600 * time.Millisecond)
		return nil, syscall.ECONNRESET
	}
	for _, tc := range []struct {
		name   string
		replay func(t *testing.T) func(*http.Request) (*http.Response, error)
		stage  string
	}{
		{
			name:  "replay_blocks_before_headers",
			stage: "response_headers",
			replay: func(*testing.T) func(*http.Request) (*http.Response, error) {
				return func(req *http.Request) (*http.Response, error) {
					select {
					case <-req.Context().Done():
						return nil, req.Context().Err()
					case <-time.After(3 * time.Second):
						return nil, errors.New("replay was not bounded by the original first-output deadline")
					}
				}
			},
		},
		{
			name: "replay_blocks_before_first_event",
			replay: func(t *testing.T) func(*http.Request) (*http.Response, error) {
				pr, pw := io.Pipe()
				t.Cleanup(func() { _ = pw.Close() })
				return func(*http.Request) (*http.Response, error) {
					return openAIResetRetryStreamResponse("rid-replay-silent", pr), nil
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			upstream := &openAIResetRetryUpstream{attempts: []func(*http.Request) (*http.Response, error){resetAfterDelay, tc.replay(t)}}
			svc := &OpenAIGatewayService{
				cfg: &config.Config{Gateway: config.GatewayConfig{
					OpenAIFirstOutputTimeoutSeconds: 1,
					MaxLineSize:                     defaultMaxLineSize,
				}},
				httpUpstream: upstream,
			}
			body := []byte(`{"model":"gpt-5.5","stream":true,"reasoning":{"effort":"low"},"input":"hello"}`)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))

			started := time.Now()
			_, err := svc.Forward(context.Background(), c, newOpenAIResetRetryAPIKeyAccount(), body)
			elapsed := time.Since(started)

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusGatewayTimeout, failoverErr.StatusCode)
			require.Contains(t, string(failoverErr.ResponseBody), "first_output_timeout")
			require.Len(t, upstream.requests, 2, "the reset must still be replayed once")
			require.Less(t, elapsed, 1400*time.Millisecond, "the replay must not restart the first-output clock")
			require.GreaterOrEqual(t, elapsed, 900*time.Millisecond)
		})
	}
}

// 加密语义重试（mode=off 的 summary 修复）与重置重放叠加：每次 attempt 开头都会
// 再跑 beginAttempt / initializeOpenAIEncryptedSemanticRetry。重放不得消耗语义
// 重试额度、不得改写请求体，之后真正的 invalid_encrypted_content 仍能修复一次。
func TestOpenAIConnectionResetReplayKeepsEncryptedSemanticRetryIntact(t *testing.T) {
	failedSSE := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"type\":\"invalid_request_error\",\"code\":\"invalid_encrypted_content\",\"message\":\"Encrypted content could not be verified\"}}}\n\n"
	body := []byte(`{"model":"gpt-6-astra","stream":true,"input":[{"type":"reasoning","encrypted_content":"synthetic-ciphertext","summary":[{"type":"summary_text","text":"retain this summary"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"synthetic followup"}]}]}`)
	okSSE := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"

	newCtx := func() (*gin.Context, *httptest.ResponseRecorder) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
		return c, rec
	}
	type semanticSnapshot struct {
		eligible, tried, applied bool
		budget                   *openAIEncryptedRetryBudget
	}
	snapshot := func(c *gin.Context) semanticSnapshot {
		state := openAIEncryptedSemanticRetryStateFor(c)
		if state == nil {
			return semanticSnapshot{}
		}
		return semanticSnapshot{eligible: state.eligible, tried: state.tried, applied: state.applied, budget: state.budget}
	}

	t.Run("reset_then_semantic_retry", func(t *testing.T) {
		for _, form := range []string{"stream", "transport"} {
			t.Run(form, func(t *testing.T) {
				c, rec := newCtx()
				var seen []semanticSnapshot
				record := func(resp *http.Response, err error) func(*http.Request) (*http.Response, error) {
					return func(*http.Request) (*http.Response, error) {
						seen = append(seen, snapshot(c))
						return resp, err
					}
				}
				first := record(openAIResetRetryResetStream("rid-reset", syscall.ECONNRESET), nil)
				if form == "transport" {
					first = record(nil, syscall.ECONNRESET)
				}
				upstream := &openAIResetRetryUpstream{attempts: []func(*http.Request) (*http.Response, error){
					first,
					record(encTestSSE(http.StatusOK, failedSSE), nil),
					record(encTestSSE(http.StatusOK, okSSE), nil),
				}}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

				result, err := svc.Forward(context.Background(), c, newOpenAIResetRetryAPIKeyAccount(), body)

				require.NoError(t, err)
				require.NotNil(t, result)
				require.Len(t, upstream.bodies, 3)
				require.Equal(t, upstream.bodies[0], upstream.bodies[1], "the reset replay must resend the untouched body")
				require.Equal(t, "synthetic-ciphertext", gjson.GetBytes(upstream.bodies[1], "input.0.encrypted_content").String())
				require.False(t, gjson.GetBytes(upstream.bodies[2], "input.0.encrypted_content").Exists(), "the semantic retry must still run once after the replay")
				require.Equal(t, "retain this summary", gjson.GetBytes(upstream.bodies[2], "input.0.summary.0.text").String())
				require.NotContains(t, rec.Body.String(), "invalid_encrypted_content")
				require.Len(t, seen, 3)
				require.Equal(t, seen[0], seen[1], "re-running the attempt setup for the replay must leave the semantic retry state unchanged")
				require.True(t, seen[0].eligible)
				require.False(t, seen[1].tried, "the reset replay must not consume the semantic retry")
				require.True(t, seen[2].tried)
			})
		}
	})

	// 反过来：语义重试已生效（带 30s 预算 ctx），这次重试又被重置。重放必须
	// 沿用同一份预算（不续期），并重发剥离后的请求体。
	t.Run("semantic_retry_then_reset", func(t *testing.T) {
		c, rec := newCtx()
		var seen []semanticSnapshot
		var deadlines []time.Time
		record := func(resp *http.Response, err error) func(*http.Request) (*http.Response, error) {
			return func(*http.Request) (*http.Response, error) {
				snap := snapshot(c)
				seen = append(seen, snap)
				if snap.budget != nil {
					deadlines = append(deadlines, snap.budget.deadline)
				}
				return resp, err
			}
		}
		upstream := &openAIResetRetryUpstream{attempts: []func(*http.Request) (*http.Response, error){
			record(encTestSSE(http.StatusOK, failedSSE), nil),
			record(openAIResetRetryResetStream("rid-reset-during-semantic-retry", syscall.ECONNRESET), nil),
			record(encTestSSE(http.StatusOK, okSSE), nil),
		}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

		result, err := svc.Forward(context.Background(), c, newOpenAIResetRetryAPIKeyAccount(), body)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Len(t, upstream.bodies, 3)
		require.False(t, gjson.GetBytes(upstream.bodies[1], "input.0.encrypted_content").Exists())
		require.Equal(t, upstream.bodies[1], upstream.bodies[2], "the reset replay must resend the stripped retry body")
		require.NotContains(t, rec.Body.String(), "invalid_encrypted_content")
		require.Len(t, seen, 3)
		require.NotNil(t, seen[1].budget)
		require.Same(t, seen[1].budget, seen[2].budget, "the replay must reuse the semantic retry budget, not open a new one")
		require.Len(t, deadlines, 2)
		require.Equal(t, deadlines[0], deadlines[1], "the semantic retry deadline must not be renewed by the replay")
	})
}

// 加密恢复 mode=on 与重置重放叠加：preStrip 在循环外只跑一次，beginAttempt 在
// 重放时再跑一次也只是重置本次尝试的状态。拒绝归因、剥离重试和指标都不受影响。
func TestOpenAIConnectionResetReplayKeepsEncryptedRecoveryIntact(t *testing.T) {
	store := newMemoryOpenAIEncryptedRecoveryStore()
	upstream := &openAIResetRetryUpstream{responses: []*http.Response{
		// 第 0 轮：本账号输出一段密文，记下来历。
		encTestSSE(http.StatusOK, encTestOKSSE(encTestOwnCipher)),
		// 第 1 轮：重置 → 重放被上游点名坏密文 → 剥离重试成功。
		openAIResetRetryResetStream("rid-reset-round1", syscall.ECONNRESET),
		encTestSSE(http.StatusOK, encTestFailedSSE(encTestFragmentMessage)),
		encTestSSE(http.StatusOK, encTestOKSSE("")),
		// 第 2 轮：预剥离后发送，响应头前被重置 → 重放成功。
		nil,
		encTestSSE(http.StatusOK, encTestOKSSE("")),
	}, errors: []error{nil, nil, nil, nil, syscall.ECONNRESET, nil}}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, openaiEncryptedRecoveryStore: store}
	account := encTestAccount(1094, "on", map[string]any{accountExtraOpenAIEncryptedRecoveryGroupIDs: []any{float64(62)}})

	c0, _ := encTestContext(62)
	_, err := svc.Forward(context.Background(), c0, account, encTestKABody("ka-session"))
	require.NoError(t, err)

	c1, rec1 := encTestContext(62)
	result, err := svc.Forward(context.Background(), c1, account, encTestKABody("ka-session", encTestOwnCipher, encTestForeignCipher))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 4)
	require.Equal(t, upstream.bodies[1], upstream.bodies[2], "the reset replay must resend the same body")
	require.Equal(t, []string{encTestOwnCipher, encTestForeignCipher}, encTestInputCiphers(upstream.bodies[2]))
	require.Equal(t, []string{encTestOwnCipher}, encTestInputCiphers(upstream.bodies[3]))
	require.NotContains(t, rec1.Body.String(), "invalid_encrypted_content")
	require.Equal(t, int64(1), encTestMetric(store, "invalid_encrypted_content", 1094, "on"))
	require.Equal(t, int64(1), encTestMetric(store, "strip_retry", 1094, "on", "result=success"))

	c2, _ := encTestContext(62)
	_, err = svc.Forward(context.Background(), c2, account, encTestKABody("ka-session", encTestOwnCipher, encTestForeignCipher))
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 6)
	require.Equal(t, upstream.bodies[4], upstream.bodies[5], "the replay must resend the pre-stripped body unchanged")
	require.Equal(t, []string{encTestOwnCipher}, encTestInputCiphers(upstream.bodies[5]))
	require.Equal(t, int64(1), encTestMetric(store, "pre_strip", 1094, "on"), "pre-strip must run once per request, not per replay")
	require.Equal(t, int64(1), encTestMetric(store, "invalid_encrypted_content", 1094, "on"))
}

// 反过来：剥离重试那一次被重置。重放必须重发剥离后的请求体，且剥离重试的
// 结果（retryPending）只结算一次。
func TestOpenAIConnectionResetReplayDuringEncryptedRecoveryStripRetry(t *testing.T) {
	store := newMemoryOpenAIEncryptedRecoveryStore()
	upstream := &openAIResetRetryUpstream{responses: []*http.Response{
		encTestSSE(http.StatusOK, encTestOKSSE(encTestOwnCipher)),
		encTestSSE(http.StatusOK, encTestFailedSSE(encTestFragmentMessage)),
		openAIResetRetryResetStream("rid-reset-during-strip-retry", syscall.ECONNRESET),
		encTestSSE(http.StatusOK, encTestOKSSE("")),
	}}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, openaiEncryptedRecoveryStore: store}
	account := encTestAccount(1094, "on", map[string]any{accountExtraOpenAIEncryptedRecoveryGroupIDs: []any{float64(62)}})

	c0, _ := encTestContext(62)
	_, err := svc.Forward(context.Background(), c0, account, encTestKABody("strip-reset-session"))
	require.NoError(t, err)

	c1, rec1 := encTestContext(62)
	result, err := svc.Forward(context.Background(), c1, account, encTestKABody("strip-reset-session", encTestOwnCipher, encTestForeignCipher))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 4)
	require.Equal(t, []string{encTestOwnCipher}, encTestInputCiphers(upstream.bodies[2]))
	require.Equal(t, upstream.bodies[2], upstream.bodies[3], "the replay must resend the stripped retry body")
	require.NotContains(t, rec1.Body.String(), "invalid_encrypted_content")
	require.Equal(t, int64(1), encTestMetric(store, "invalid_encrypted_content", 1094, "on"))
	require.Equal(t, int64(1), encTestMetric(store, "strip_retry", 1094, "on", "result=success"))
}

// 直接钉住两个 attempt 开头钩子的幂等性：同一请求体连续调用两次，状态与调用一次相同。
func TestOpenAIEncryptedAttemptSetupIsIdempotentForReplay(t *testing.T) {
	body := encTestKABody("idem-session", encTestOwnCipher)

	recovery := &openAIEncryptedRecovery{armed: true, mode: OpenAIEncryptedRecoveryModeOn}
	recovery.beginAttempt(body)
	afterFirst := *recovery
	recovery.beginAttempt(body)
	require.Equal(t, afterFirst, *recovery)
	require.Equal(t, body, recovery.body)

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	summaryBody := []byte(`{"input":[{"type":"reasoning","encrypted_content":"opaque","summary":[{"type":"summary_text","text":"keep"}]}]}`)
	account := newOpenAIResetRetryAPIKeyAccount()
	initializeOpenAIEncryptedSemanticRetry(c, account, summaryBody)
	state := openAIEncryptedSemanticRetryStateFor(c)
	require.NotNil(t, state)
	once := *state
	initializeOpenAIEncryptedSemanticRetry(c, account, summaryBody)
	require.Same(t, state, openAIEncryptedSemanticRetryStateFor(c))
	require.Equal(t, once, *state)
	require.True(t, state.eligible)
	require.False(t, state.tried)
}

func TestOpenAIUpstreamConnectionResetClassifier(t *testing.T) {
	wrap := func(err error) error {
		return &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: err}
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "econnreset", err: syscall.ECONNRESET, want: true},
		{name: "wrapped_econnreset", err: wrap(&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}), want: true},
		{name: "epipe", err: wrap(&net.OpError{Op: "write", Net: "tcp", Err: syscall.EPIPE}), want: true},
		{name: "unexpected_eof", err: io.ErrUnexpectedEOF, want: true},
		{name: "http2_connection_lost", err: errors.New("http2: client connection lost"), want: true},
		{name: "wrapped_http2_connection_lost", err: wrap(errors.New("http2: client connection lost")), want: true},
		{name: "http2_goaway", err: errors.New("http2: server sent GOAWAY and closed the connection; LastStreamID=3"), want: true},
		{name: "http2_stream_internal_error", err: errors.New("stream error: stream ID 5; INTERNAL_ERROR; received from peer"), want: true},
		{name: "http2_stream_cancel", err: errors.New("stream error: stream ID 7; CANCEL; received from peer"), want: true},
		{name: "http2_stream_refused", err: errors.New("stream error: stream ID 9; REFUSED_STREAM"), want: true},
		// fork 收窄：这些上游会判为重置，这里不认。
		{name: "bare_eof", err: io.EOF, want: false},
		{name: "wrapped_bare_eof", err: wrap(io.EOF), want: false},
		{name: "http2_stream_protocol_error", err: errors.New("stream error: stream ID 5; PROTOCOL_ERROR; received from peer"), want: false},
		{name: "http2_stream_enhance_your_calm", err: errors.New("stream error: stream ID 5; ENHANCE_YOUR_CALM; received from peer"), want: false},
		{name: "proxyconnect_reset", err: wrap(&net.OpError{Op: "proxyconnect", Net: "tcp", Err: syscall.ECONNRESET}), want: false},
		{name: "socks5_reset", err: wrap(errors.Join(errors.New("SOCKS5 connect"), syscall.ECONNRESET)), want: false},
		{name: "tls_handshake_reset", err: wrap(errors.Join(errors.New("TLS handshake failed"), syscall.ECONNRESET)), want: false},
		// 与上游一致的排除项。
		{name: "context_canceled", err: context.Canceled, want: false},
		{name: "deadline_exceeded", err: context.DeadlineExceeded, want: false},
		{name: "timeout_text", err: errors.New("http2: timeout awaiting response headers"), want: false},
		{name: "etimedout", err: wrap(&net.OpError{Op: "read", Net: "tcp", Err: syscall.ETIMEDOUT}), want: false},
		{name: "connection_refused", err: errors.New("dial tcp 192.0.2.1:443: connect: connection refused"), want: false},
		{name: "dial_reset", err: wrap(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNRESET}), want: false},
		{name: "dns", err: errors.New(`lookup upstream.example: no such host`), want: false},
		{name: "unrelated", err: errors.New("boom"), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOpenAIUpstreamConnectionResetError(tc.err))
		})
	}
}

type openAIResetRetryTimeoutError struct{}

func (openAIResetRetryTimeoutError) Error() string   { return "i/o timeout" }
func (openAIResetRetryTimeoutError) Timeout() bool   { return true }
func (openAIResetRetryTimeoutError) Temporary() bool { return true }

func canceledOpenAIResetRetryContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// 流式读错误在首字节前才标记为可由 Forward 重放；其他读错误保持原有 failover 语义。
func TestOpenAIStreamReadErrorMarksConnectionResetOnlyBeforeOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		payload   string
		err       error
		wantReset bool
	}{
		{name: "reset_before_output", payload: "", err: syscall.ECONNRESET, wantReset: true},
		{name: "unexpected_eof_before_output", payload: "", err: io.ErrUnexpectedEOF, wantReset: true},
		{name: "http2_connection_lost_before_output", payload: "", err: errors.New("http2: client connection lost"), wantReset: true},
		{name: "other_read_error", payload: "", err: errors.New("boom"), wantReset: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
			resp := openAIResetRetryStreamResponse("rid-stream-reset", &openAIStreamReadThenErrorCloser{
				reader: strings.NewReader(tc.payload),
				err:    tc.err,
			})

			_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, newOpenAIResetRetryAccount(), time.Now(), "gpt-5.5", "gpt-5.5")

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, tc.wantReset, failoverErr.ConnectionResetBeforeOutput)
			require.False(t, c.Writer.Written(), "no client-visible byte before the first output")
		})
	}
}
