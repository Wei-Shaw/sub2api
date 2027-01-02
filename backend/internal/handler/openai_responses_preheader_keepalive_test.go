//go:build unit

package handler

// #9887: /v1/responses 等待上游 HTTP 响应头期间的下游 SSE keepalive 回归。
//
// 修复前，普通转发与 Auto Passthrough 都只在上游响应头到达后才启动心跳：
// 上游迟迟不返回响应头时，下游在整段等待窗口内收不到任何字节，Codex 等客户端
// 会按空闲超时断开。这里用阻塞响应头的上游替身模拟慢上游，断言等待窗口内确实
// 写出了 SSE 注释心跳，同时验证快速错误、快速成功、非流式、关闭心跳、换号与
// 客户端断开等边界语义不被改变。

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	preHeaderKeepaliveCreated = `data: {"type":"response.created","response":{"id":"resp_preheader","object":"response","model":"gpt-5.4","status":"in_progress","output":[]}}` + "\n\n"
	preHeaderKeepaliveSuccess = preHeaderKeepaliveCreated +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"msg_preheader","type":"message","role":"assistant","content":[]}}` + "\n\n" +
		`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"preheader answer"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"resp_preheader","object":"response","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}}` + "\n\n"
)

const preHeaderKeepaliveBytes = ": keepalive\n\n"

type preHeaderKeepaliveUpstream struct {
	service.HTTPUpstream
	mu      sync.Mutex
	calls   []int64
	respond func(call int, req *http.Request) (*http.Response, error)
}

func (u *preHeaderKeepaliveUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls = append(u.calls, accountID)
	call := len(u.calls)
	u.mu.Unlock()
	return u.respond(call, req)
}

func (u *preHeaderKeepaliveUpstream) callIDs() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.calls...)
}

// preHeaderKeepaliveProbeWriter 在收到第一拍心跳时通知测试，从而不需要靠
// sleep 猜测心跳是否写出；同时记录心跳拍数，用于断连后确认不再续拍。
type preHeaderKeepaliveProbeWriter struct {
	gin.ResponseWriter
	mu        sync.Mutex
	beats     int
	firstBeat chan struct{}
	once      sync.Once
}

func (w *preHeaderKeepaliveProbeWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if bytes.Contains(p, []byte(preHeaderKeepaliveBytes)) {
		w.mu.Lock()
		w.beats++
		w.mu.Unlock()
		w.once.Do(func() { close(w.firstBeat) })
	}
	return n, err
}

func (w *preHeaderKeepaliveProbeWriter) beatCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.beats
}

func preHeaderKeepaliveAccount(id int64, priority int, passthrough bool) service.Account {
	account := service.Account{
		ID: id, Name: "preheader-keepalive", Platform: service.PlatformOpenAI,
		Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true,
		Concurrency: 1, Priority: priority,
		Credentials: map[string]any{"access_token": "test-token"},
	}
	if passthrough {
		account.Extra = map[string]any{"openai_passthrough": true}
	}
	return account
}

func preHeaderKeepaliveAPIKeyAccount(id int64, priority int, passthrough bool) service.Account {
	account := service.Account{
		ID: id, Name: "preheader-keepalive-apikey", Platform: service.PlatformOpenAI,
		Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true,
		Concurrency: 1, Priority: priority,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://upstream.example"},
	}
	if passthrough {
		account.Extra = map[string]any{"openai_passthrough": true}
	}
	return account
}

func newPreHeaderKeepaliveHandler(t *testing.T, accounts []service.Account, upstream *preHeaderKeepaliveUpstream, keepaliveSeconds int) *OpenAIGatewayHandler {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.StreamKeepaliveInterval = keepaliveSeconds
	gatewayService := service.NewOpenAIGatewayService(
		openAIImagesFailoverAccountRepo{accounts: accounts}, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := NewOpenAIGatewayHandler(
		gatewayService,
		service.NewConcurrencyService(nil),
		billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, nil, cfg,
	)
	h.maxAccountSwitches = 2
	return h
}

func newPreHeaderKeepaliveContext(t *testing.T, reqCtx context.Context, body string) (*gin.Context, *httptest.ResponseRecorder, *preHeaderKeepaliveProbeWriter) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", strings.NewReader(body))
	if reqCtx != nil {
		req = req.WithContext(reqCtx)
	}
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	groupID := int64(3135)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		ID: 99, GroupID: &groupID,
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI},
		User:  &service.User{ID: 100},
	})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100})
	probe := &preHeaderKeepaliveProbeWriter{ResponseWriter: c.Writer, firstBeat: make(chan struct{})}
	c.Writer = probe
	return c, rec, probe
}

func preHeaderKeepaliveSSEResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_preheader"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func preHeaderKeepaliveJSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid_preheader"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func awaitPreHeaderKeepaliveUpstream(t *testing.T, started <-chan struct{}, rec *httptest.ResponseRecorder, release func(), done <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(8 * time.Second):
		release()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		t.Fatalf("上游请求未被调用; body=%q", rec.Body.String())
	}
}

func awaitPreHeaderKeepaliveBeat(t *testing.T, probe *preHeaderKeepaliveProbeWriter, rec *httptest.ResponseRecorder, release func(), done <-chan struct{}) {
	t.Helper()
	select {
	case <-probe.firstBeat:
	case <-time.After(8 * time.Second):
		release()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		t.Fatalf("等待上游响应头期间没有写出 SSE keepalive; body=%q", rec.Body.String())
	}
}

func awaitPreHeaderKeepaliveDone(t *testing.T, done <-chan struct{}, rec *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("handler 未在预期时间内返回; body=%q", rec.Body.String())
	}
}

func newReleaseOnce(ch chan struct{}) func() {
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

func TestOpenAIResponsesPreHeaderKeepaliveSlowHeaders(t *testing.T) {
	for _, tt := range []struct {
		name        string
		passthrough bool
		apiKey      bool
	}{
		{name: "normal_oauth"},
		{name: "normal_api_key", apiKey: true},
		{name: "auto_passthrough_oauth", passthrough: true},
		{name: "auto_passthrough_api_key", passthrough: true, apiKey: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			releaseNow := newReleaseOnce(release)
			upstream := &preHeaderKeepaliveUpstream{respond: func(call int, _ *http.Request) (*http.Response, error) {
				if call != 1 {
					return nil, io.ErrUnexpectedEOF
				}
				close(started)
				<-release
				return preHeaderKeepaliveSSEResponse(preHeaderKeepaliveSuccess), nil
			}}
			account := preHeaderKeepaliveAccount(1, 0, tt.passthrough)
			if tt.apiKey {
				account = preHeaderKeepaliveAPIKeyAccount(1, 0, tt.passthrough)
			}
			h := newPreHeaderKeepaliveHandler(t, []service.Account{account}, upstream, 1)
			c, rec, probe := newPreHeaderKeepaliveContext(t, nil, `{"model":"gpt-5.4","stream":true,"input":"hello"}`)

			done := make(chan struct{})
			go func() { h.Responses(c); close(done) }()
			awaitPreHeaderKeepaliveUpstream(t, started, rec, releaseNow, done)
			awaitPreHeaderKeepaliveBeat(t, probe, rec, releaseNow, done)
			releaseNow()
			awaitPreHeaderKeepaliveDone(t, done, rec)

			body := rec.Body.String()
			require.Equal(t, http.StatusOK, rec.Code)
			require.True(t, strings.HasPrefix(body, preHeaderKeepaliveBytes), "body=%q", body)
			require.Contains(t, body, "preheader answer")
			require.Contains(t, body, `"type":"response.completed"`)
			require.Equal(t, []int64{1}, upstream.callIDs())
			require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
			require.Equal(t, "no", rec.Result().Header.Get("X-Accel-Buffering"))
		})
	}
}

func TestOpenAIResponsesPreHeaderKeepaliveFastErrorKeepsHTTPStatus(t *testing.T) {
	for _, tt := range []struct {
		name        string
		passthrough bool
	}{
		{name: "normal"},
		{name: "auto_passthrough", passthrough: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &preHeaderKeepaliveUpstream{respond: func(int, *http.Request) (*http.Response, error) {
				// 确定性 400：既不触发同账号重试等待，也不是可换号的容量错误，
				// 能直接验证「上游响应头先于首拍心跳返回时保留真实 HTTP 状态码」。
				return preHeaderKeepaliveJSONResponse(http.StatusBadRequest,
					`{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"bad prompt from upstream"}}`), nil
			}}
			h := newPreHeaderKeepaliveHandler(t, []service.Account{preHeaderKeepaliveAccount(1, 0, tt.passthrough)}, upstream, 1)
			c, rec, probe := newPreHeaderKeepaliveContext(t, nil, `{"model":"gpt-5.4","stream":true,"input":"hello"}`)

			h.Responses(c)

			body := rec.Body.String()
			require.Equal(t, http.StatusBadRequest, rec.Code, "body=%q", body)
			require.Zero(t, probe.beatCount(), "快速失败必须在首拍心跳之前返回真实状态码")
			require.NotContains(t, body, preHeaderKeepaliveBytes)
			require.Contains(t, body, `"error"`)
			require.Contains(t, rec.Result().Header.Get("Content-Type"), "application/json")
		})
	}
}

func TestOpenAIResponsesPreHeaderKeepaliveErrorAfterKeepalive(t *testing.T) {
	for _, tt := range []struct {
		name         string
		passthrough  bool
		apiKey       bool
		upstreamCode int
		upstreamBody string
		wantCode     string
		wantMessage  string
	}{
		{
			name:         "normal_invalid_prompt",
			upstreamBody: `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"bad prompt from upstream"}}`,
			wantCode:     "invalid_prompt",
			wantMessage:  "bad prompt from upstream",
		},
		{
			name:         "normal_api_key_invalid_prompt",
			apiKey:       true,
			upstreamBody: `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"bad prompt from upstream"}}`,
			wantCode:     "invalid_prompt",
			wantMessage:  "bad prompt from upstream",
		},
		{
			name:         "passthrough_context_length",
			passthrough:  true,
			upstreamBody: `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"context too large"}}`,
			wantCode:     "context_length_exceeded",
			wantMessage:  "context too large",
		},
		{
			name:         "normal_api_key_503_exhausted",
			apiKey:       true,
			upstreamCode: http.StatusServiceUnavailable,
			upstreamBody: `{"error":{"type":"server_error","message":"upstream unavailable"}}`,
			wantCode:     "upstream_error",
			wantMessage:  "Upstream service temporarily unavailable",
		},
		{
			name:         "passthrough_api_key_503_exhausted",
			passthrough:  true,
			apiKey:       true,
			upstreamCode: http.StatusServiceUnavailable,
			upstreamBody: `{"error":{"type":"server_error","message":"upstream unavailable"}}`,
			wantCode:     "upstream_error",
			wantMessage:  "Upstream service temporarily unavailable",
		},
		{
			name:         "passthrough_generic_400",
			passthrough:  true,
			upstreamBody: `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"bad prompt from upstream"}}`,
			wantCode:     "upstream_error",
			wantMessage:  "Upstream request failed",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			releaseNow := newReleaseOnce(release)
			upstreamStatus := tt.upstreamCode
			if upstreamStatus == 0 {
				upstreamStatus = http.StatusBadRequest
			}
			upstream := &preHeaderKeepaliveUpstream{respond: func(call int, _ *http.Request) (*http.Response, error) {
				if call != 1 {
					return nil, io.ErrUnexpectedEOF
				}
				close(started)
				<-release
				return preHeaderKeepaliveJSONResponse(upstreamStatus, tt.upstreamBody), nil
			}}
			account := preHeaderKeepaliveAccount(1, 0, tt.passthrough)
			if tt.apiKey {
				account = preHeaderKeepaliveAPIKeyAccount(1, 0, tt.passthrough)
			}
			h := newPreHeaderKeepaliveHandler(t, []service.Account{account}, upstream, 1)
			c, rec, probe := newPreHeaderKeepaliveContext(t, nil, `{"model":"gpt-5.4","stream":true,"input":"hello"}`)

			done := make(chan struct{})
			go func() { h.Responses(c); close(done) }()
			awaitPreHeaderKeepaliveUpstream(t, started, rec, releaseNow, done)
			awaitPreHeaderKeepaliveBeat(t, probe, rec, releaseNow, done)
			releaseNow()
			awaitPreHeaderKeepaliveDone(t, done, rec)

			body := rec.Body.String()
			require.Equal(t, http.StatusOK, rec.Code, "心跳已提交 200: body=%q", body)
			require.True(t, strings.HasPrefix(body, preHeaderKeepaliveBytes), "body=%q", body)
			require.Equal(t, 1, strings.Count(body, "event: response.failed"), "body=%q", body)
			require.Contains(t, body, `"code":"`+tt.wantCode+`"`, "body=%q", body)
			require.Contains(t, body, tt.wantMessage, "body=%q", body)
			requireNoBareJSONLine(t, body)
			require.Equal(t, []int64{1}, upstream.callIDs())
		})
	}
}

func TestOpenAIResponsesPreHeaderKeepaliveFailoverAfterSlowFirstAccount(t *testing.T) {
	for _, tt := range []struct {
		name        string
		passthrough bool
	}{
		{name: "normal"},
		{name: "auto_passthrough", passthrough: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			releaseNow := newReleaseOnce(release)
			upstream := &preHeaderKeepaliveUpstream{respond: func(call int, _ *http.Request) (*http.Response, error) {
				if call == 1 {
					close(started)
					<-release
					return preHeaderKeepaliveJSONResponse(529,
						`{"error":{"type":"overloaded_error","message":"temporarily overloaded"}}`), nil
				}
				return preHeaderKeepaliveSSEResponse(preHeaderKeepaliveSuccess), nil
			}}
			accounts := []service.Account{
				preHeaderKeepaliveAccount(1, 0, tt.passthrough),
				preHeaderKeepaliveAccount(2, 1, tt.passthrough),
			}
			h := newPreHeaderKeepaliveHandler(t, accounts, upstream, 1)
			c, rec, probe := newPreHeaderKeepaliveContext(t, nil, `{"model":"gpt-5.4","stream":true,"input":"hello"}`)

			done := make(chan struct{})
			go func() { h.Responses(c); close(done) }()
			awaitPreHeaderKeepaliveUpstream(t, started, rec, releaseNow, done)
			awaitPreHeaderKeepaliveBeat(t, probe, rec, releaseNow, done)
			releaseNow()
			awaitPreHeaderKeepaliveDone(t, done, rec)

			body := rec.Body.String()
			require.Equal(t, []int64{1, 2}, upstream.callIDs(), "心跳不得阻止换号: body=%q", body)
			require.True(t, strings.HasPrefix(body, preHeaderKeepaliveBytes), "body=%q", body)
			require.Contains(t, body, "preheader answer")
			require.NotContains(t, body, "event: response.failed", "body=%q", body)
			require.NotContains(t, body, "temporarily overloaded", "body=%q", body)
			require.Equal(t, 1, strings.Count(body, `"type":"response.completed"`), "body=%q", body)
		})
	}
}

func TestOpenAIResponsesPreHeaderKeepaliveNonStreamingAndDisabled(t *testing.T) {
	t.Run("non_streaming_request_does_not_get_keepalive", func(t *testing.T) {
		upstream := &preHeaderKeepaliveUpstream{respond: func(int, *http.Request) (*http.Response, error) {
			time.Sleep(1200 * time.Millisecond)
			return preHeaderKeepaliveJSONResponse(http.StatusOK,
				`{"id":"resp_nonstream","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`), nil
		}}
		h := newPreHeaderKeepaliveHandler(t, []service.Account{preHeaderKeepaliveAccount(1, 0, false)}, upstream, 1)
		c, rec, probe := newPreHeaderKeepaliveContext(t, nil, `{"model":"gpt-5.4","stream":false,"input":"hello"}`)

		h.Responses(c)

		body := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code, "body=%q", body)
		require.Zero(t, probe.beatCount())
		require.NotContains(t, body, preHeaderKeepaliveBytes)
		require.True(t, strings.HasPrefix(strings.TrimSpace(body), "{"), "body=%q", body)
	})

	t.Run("disabled_interval_keeps_writer_untouched", func(t *testing.T) {
		upstream := &preHeaderKeepaliveUpstream{respond: func(int, *http.Request) (*http.Response, error) {
			time.Sleep(1200 * time.Millisecond)
			return preHeaderKeepaliveSSEResponse(preHeaderKeepaliveSuccess), nil
		}}
		h := newPreHeaderKeepaliveHandler(t, []service.Account{preHeaderKeepaliveAccount(1, 0, false)}, upstream, 0)
		c, rec, probe := newPreHeaderKeepaliveContext(t, nil, `{"model":"gpt-5.4","stream":true,"input":"hello"}`)

		h.Responses(c)

		body := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code, "body=%q", body)
		require.Zero(t, probe.beatCount())
		require.NotContains(t, body, preHeaderKeepaliveBytes)
		require.Contains(t, body, "preheader answer")
	})
}

func TestOpenAIResponsesPreHeaderKeepaliveStopsOnClientDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	release := make(chan struct{})
	releaseNow := newReleaseOnce(release)
	upstream := &preHeaderKeepaliveUpstream{respond: func(call int, _ *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return preHeaderKeepaliveSSEResponse(preHeaderKeepaliveSuccess), nil
	}}
	h := newPreHeaderKeepaliveHandler(t, []service.Account{preHeaderKeepaliveAccount(1, 0, false)}, upstream, 1)
	c, rec, probe := newPreHeaderKeepaliveContext(t, ctx, `{"model":"gpt-5.4","stream":true,"input":"hello"}`)

	done := make(chan struct{})
	go func() { h.Responses(c); close(done) }()
	awaitPreHeaderKeepaliveUpstream(t, started, rec, releaseNow, done)
	awaitPreHeaderKeepaliveBeat(t, probe, rec, releaseNow, done)
	cancel()
	// 等待超过一个心跳周期：若断连后心跳 goroutine 未退出，应能看到第二拍。
	time.Sleep(1600 * time.Millisecond)
	require.Equal(t, 1, probe.beatCount(), "客户端断开后不应再写出心跳; body=%q", rec.Body.String())
	releaseNow()
	awaitPreHeaderKeepaliveDone(t, done, rec)
	require.Equal(t, 1, strings.Count(rec.Body.String(), preHeaderKeepaliveBytes))
}

// 上游 transport panic 时心跳必须立刻停拍；否则 recover 后 goroutine 仍会向
// 已结束请求的 writer 写字节（高优先级 OCR finding）。
func TestOpenAIResponsesPreHeaderKeepaliveStopsOnUpstreamPanic(t *testing.T) {
	for _, tt := range []struct {
		name        string
		passthrough bool
	}{
		{name: "normal"},
		{name: "auto_passthrough", passthrough: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			releaseNow := newReleaseOnce(release)
			upstream := &preHeaderKeepaliveUpstream{respond: func(int, *http.Request) (*http.Response, error) {
				close(started)
				<-release
				panic("upstream transport panic")
			}}
			account := preHeaderKeepaliveAccount(1, 0, tt.passthrough)
			h := newPreHeaderKeepaliveHandler(t, []service.Account{account}, upstream, 1)
			c, rec, probe := newPreHeaderKeepaliveContext(t, nil, `{"model":"gpt-5.4","stream":true,"input":"hello"}`)
			t.Cleanup(func() { service.StopOpenAICompactSSEKeepaliveCommitted(c) })

			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { _ = recover() }()
				_, _ = h.gatewayService.Forward(c.Request.Context(), c, &account,
					[]byte(`{"model":"gpt-5.4","stream":true,"input":"hello"}`))
			}()
			awaitPreHeaderKeepaliveUpstream(t, started, rec, releaseNow, done)
			awaitPreHeaderKeepaliveBeat(t, probe, rec, releaseNow, done)
			releaseNow()
			awaitPreHeaderKeepaliveDone(t, done, rec)

			beatsAfterPanic := probe.beatCount()
			time.Sleep(1500 * time.Millisecond)
			require.Equal(t, beatsAfterPanic, probe.beatCount(), "panic 后心跳必须已停止; body=%q", rec.Body.String())
		})
	}
}

// 请求被过滤后无可换号账号时，若等待响应头期间的心跳已把响应提交为 200
// （仅注释字节），必须补流内终止事件，不能静默结束流；心跳未提交时保持原 JSON 路径。
func TestOpenAIRequestFilteredExhaustedAfterKeepaliveWritesTerminalFailure(t *testing.T) {
	t.Run("keepalive_only_committed", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
		service.MarkOpenAICompactClientStream(c)
		service.StartOpenAICompactSSEKeepalive(c, 10*time.Millisecond)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && c.Writer.Size() <= 0 {
			time.Sleep(10 * time.Millisecond)
		}
		require.Greater(t, c.Writer.Size(), 0, "前提：心跳已提交响应头")

		h := &OpenAIGatewayHandler{}
		h.handleFailoverExhausted(c, &service.UpstreamFailoverError{
			Reason:     service.OpenAIRequestFilteredReason,
			StatusCode: http.StatusBadRequest,
		}, false)

		body := rec.Body.String()
		require.True(t, strings.HasPrefix(body, preHeaderKeepaliveBytes), "body=%q", body)
		require.Equal(t, 1, strings.Count(body, "event: response.failed"), "body=%q", body)
		require.Contains(t, body, `"code":"request_filtered"`, "body=%q", body)
		require.Contains(t, body, "Request filtered by the upstream gateway", "body=%q", body)
		requireNoBareJSONLine(t, body)
	})

	t.Run("not_committed_keeps_json_error", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)

		h := &OpenAIGatewayHandler{}
		h.handleFailoverExhausted(c, &service.UpstreamFailoverError{
			Reason:     service.OpenAIRequestFilteredReason,
			StatusCode: http.StatusBadRequest,
		}, false)

		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), `"code":"request_filtered"`)
		require.NotContains(t, rec.Body.String(), "event: response.failed")
	})

	// 没有 keepalive 实例、但排队等待的 ping 已把响应提交为 SSE 的场景：
	// 同样不能静默结束流（OCR review on #9887）。
	t.Run("queue_ping_only_committed_without_keepalive", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		written, err := c.Writer.Write([]byte(":\n\n"))
		require.NoError(t, err)
		service.RecordOpenAIStreamKeepaliveBytes(c, written)

		h := &OpenAIGatewayHandler{}
		h.handleFailoverExhausted(c, &service.UpstreamFailoverError{
			Reason:     service.OpenAIRequestFilteredReason,
			StatusCode: http.StatusBadRequest,
		}, false)

		body := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code, "body=%q", body)
		require.Equal(t, 1, strings.Count(body, "event: response.failed"), "body=%q", body)
		require.Contains(t, body, `"code":"request_filtered"`, "body=%q", body)
		requireNoBareJSONLine(t, body)
	})

	// 仅 MarkResponseCommitted、尚未写出任何字节（也无 SSE 头）时，不得凭空拼
	// response.failed 帧（OCR review on #9887：已提交但非 SSE 的响应不能写 SSE 帧）。
	t.Run("committed_without_any_write_does_not_get_sse_frame", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
		c.Header("Content-Type", "application/json")
		service.MarkResponseCommitted(c)

		h := &OpenAIGatewayHandler{}
		h.handleFailoverExhausted(c, &service.UpstreamFailoverError{
			Reason:     service.OpenAIRequestFilteredReason,
			StatusCode: http.StatusBadRequest,
		}, false)

		require.False(t, c.Writer.Written(), "不应凭空写出 SSE 帧")
		require.Empty(t, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "event: response.failed")
	})
}
