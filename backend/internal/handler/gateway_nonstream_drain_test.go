package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func newDrainTestContext(t *testing.T) (*gin.Context, context.CancelFunc) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	clientCtx, cancel := context.WithCancel(context.Background())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(clientCtx)
	return c, cancel
}

func newDrainTestHandler(timeoutSeconds int) *GatewayHandler {
	cfg := &config.Config{}
	cfg.Gateway.NonStreamClientDisconnectTimeout = timeoutSeconds
	return &GatewayHandler{cfg: cfg}
}

func newDrainObserverLogger() (*zap.Logger, *observer.ObservedLogs) {
	core, logs := observer.New(zapcore.InfoLevel)
	return zap.New(core), logs
}

func waitDisconnected(t *testing.T, tracker *nonStreamDrainTracker) {
	t.Helper()
	require.Eventually(t, func() bool { _, ok := tracker.drain.DisconnectedAt(); return ok }, time.Second, 5*time.Millisecond)
}

func TestPrepareNonStreamDisconnectDrain_HoldsSlotsUntilExplicitRelease(t *testing.T) {
	h := newDrainTestHandler(1800)
	c, cancelClient := newDrainTestContext(t)
	defer cancelClient()

	slotCtx, tracker, cleanup := h.prepareNonStreamDisconnectDrain(c, zap.NewNop(), false)
	require.NotNil(t, tracker)
	require.Equal(t, 1800*time.Second, tracker.drain.Timeout)
	// 后续转发使用的请求 context 带上了续跑策略，且仍随客户端取消。
	require.Same(t, tracker.drain, service.NonStreamDisconnectDrainFromContext(c.Request.Context()))

	var userReleased, accountReleased atomic.Int32
	userRelease := wrapReleaseOnDone(slotCtx, func() { userReleased.Add(1) })
	accountRelease := wrapReleaseOnDone(slotCtx, func() { accountReleased.Add(1) })

	cancelClient()
	require.Error(t, c.Request.Context().Err())
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, int32(0), userReleased.Load(), "user slot must stay held while waiting for upstream")
	require.Equal(t, int32(0), accountReleased.Load(), "account slot must stay held while waiting for upstream")
	waitDisconnected(t, tracker)

	// 上游结束：handler 显式释放账号名额；handler 返回时 defer 释放用户名额并 cleanup。
	accountRelease()
	require.Equal(t, int32(1), accountReleased.Load())
	userRelease()
	cleanup()
	time.Sleep(50 * time.Millisecond)
	accountRelease()
	userRelease()
	require.Equal(t, int32(1), userReleased.Load(), "released exactly once")
	require.Equal(t, int32(1), accountReleased.Load(), "released exactly once")
}

func TestPrepareNonStreamDisconnectDrain_CleanupReleasesForgottenSlots(t *testing.T) {
	h := newDrainTestHandler(1800)
	c, cancelClient := newDrainTestContext(t)
	defer cancelClient()

	slotCtx, _, cleanup := h.prepareNonStreamDisconnectDrain(c, zap.NewNop(), false)
	var released atomic.Int32
	_ = wrapReleaseOnDone(slotCtx, func() { released.Add(1) })

	cancelClient()
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, int32(0), released.Load())
	// handler 返回（cleanup）时兜底释放，等价于原先请求 context 结束时的兜底。
	cleanup()
	require.Eventually(t, func() bool { return released.Load() == 1 }, time.Second, 5*time.Millisecond)
}

func TestPrepareNonStreamDisconnectDrain_StreamAndDisabledKeepOldBehavior(t *testing.T) {
	cases := []struct {
		name    string
		timeout int
		stream  bool
	}{
		{name: "stream", timeout: 1800, stream: true},
		{name: "non-stream disabled", timeout: 0, stream: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newDrainTestHandler(tc.timeout)
			c, cancelClient := newDrainTestContext(t)
			defer cancelClient()
			originalCtx := c.Request.Context()

			slotCtx, tracker, cleanup := h.prepareNonStreamDisconnectDrain(c, zap.NewNop(), tc.stream)
			defer cleanup()
			require.Nil(t, tracker)
			require.Equal(t, originalCtx, slotCtx)
			require.Equal(t, originalCtx, c.Request.Context())
			require.Nil(t, service.NonStreamDisconnectDrainFromContext(c.Request.Context()))
			// nil tracker 的方法可安全调用。
			tracker.noteForward(nil, nil, errors.New("x"))

			var released atomic.Int32
			release := wrapReleaseOnDone(slotCtx, func() { released.Add(1) })
			cancelClient()
			require.Eventually(t, func() bool { return released.Load() == 1 }, time.Second, 5*time.Millisecond)
			release()
			require.Equal(t, int32(1), released.Load())
		})
	}
}

func TestLogNonStreamDisconnectBilling(t *testing.T) {
	reqLog, logs := newDrainObserverLogger()
	h := newDrainTestHandler(1800)
	account := &service.Account{ID: 42, Name: "test-account-a"}
	result := &service.ForwardResult{
		RequestID:     "rid-1",
		Model:         "claude-sonnet-5-5",
		UpstreamModel: "claude-sonnet-5-5",
		Duration:      320 * time.Second,
		Usage:         service.ClaudeUsage{InputTokens: 100, OutputTokens: 20, CacheCreationInputTokens: 3, CacheReadInputTokens: 4},
	}

	// 客户端未断开：不输出。
	c, cancelClient := newDrainTestContext(t)
	_, tracker, cleanup := h.prepareNonStreamDisconnectDrain(c, reqLog, false)
	logNonStreamDisconnectBilling(c, reqLog, tracker, account, result)
	require.Equal(t, 0, logs.Len())

	// 客户端已断开：输出一条带用量的结构化日志。
	cancelClient()
	waitDisconnected(t, tracker)
	logNonStreamDisconnectBilling(c, reqLog, tracker, account, result)
	tracker.noteForward(account, result, nil)
	cleanup()
	entries := logs.FilterMessage("gateway.nonstream_client_disconnected_billed").All()
	require.Len(t, entries, 1)
	fields := entries[0].ContextMap()
	require.Equal(t, "rid-1", fields["upstream_request_id"])
	require.Equal(t, int64(42), fields["account_id"])
	require.Equal(t, "test-account-a", fields["account_name"])
	require.Equal(t, "claude-sonnet-5-5", fields["billing_model"])
	require.Equal(t, int64(100), fields["input_tokens"])
	require.Equal(t, int64(20), fields["output_tokens"])
	require.Equal(t, int64(3), fields["cache_creation_input_tokens"])
	require.Equal(t, int64(4), fields["cache_read_input_tokens"])
	require.Contains(t, fields, "waited_after_disconnect_ms")
	// 已计费：不应再出未计费日志。
	require.Empty(t, logs.FilterMessage("gateway.nonstream_client_disconnected_unbilled").All())

	// 流式（未开启续跑）：不输出。
	logNonStreamDisconnectBilling(c, reqLog, nil, account, result)
	require.Len(t, logs.FilterMessage("gateway.nonstream_client_disconnected_billed").All(), 1)
}

func TestNonStreamDrainTracker_LogsUnbilledOnlyWhenDisconnectedWithoutResult(t *testing.T) {
	account := &service.Account{ID: 7, Name: "test-account-b"}
	cases := []struct {
		name       string
		disconnect bool
		forward    bool
		result     *service.ForwardResult
		err        error
		wantLog    bool
	}{
		{name: "disconnected and upstream failed", disconnect: true, forward: true, err: &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}, wantLog: true},
		{name: "disconnected but partial result billed", disconnect: true, forward: true, result: &service.ForwardResult{}, err: errors.New("stream cut"), wantLog: false},
		{name: "disconnected before any forward", disconnect: true, forward: false, wantLog: false},
		{name: "client still connected", disconnect: false, forward: true, err: errors.New("boom"), wantLog: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reqLog, logs := newDrainObserverLogger()
			h := newDrainTestHandler(1800)
			c, cancelClient := newDrainTestContext(t)
			defer cancelClient()
			_, tracker, cleanup := h.prepareNonStreamDisconnectDrain(c, reqLog, false)
			if tc.disconnect {
				cancelClient()
				waitDisconnected(t, tracker)
			}
			if tc.forward {
				tracker.noteForward(account, tc.result, tc.err)
			}
			cleanup()
			entries := logs.FilterMessage("gateway.nonstream_client_disconnected_unbilled").All()
			if !tc.wantLog {
				require.Empty(t, entries)
				return
			}
			require.Len(t, entries, 1)
			require.Equal(t, zapcore.WarnLevel, entries[0].Level)
			fields := entries[0].ContextMap()
			require.Equal(t, "upstream_status", fields["reason"])
			require.Equal(t, int64(http.StatusBadGateway), fields["upstream_status_code"])
			require.Equal(t, int64(7), fields["account_id"])
			require.Equal(t, "test-account-b", fields["account_name"])
			require.Equal(t, int64(1800*1000), fields["drain_timeout_ms"])
			require.Contains(t, fields, "waited_after_disconnect_ms")
			require.Contains(t, fields, "error")
		})
	}
}

func TestClassifyNonStreamUnbilled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newCtx := func(opsStatus int) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		if opsStatus > 0 {
			c.Set(service.OpsUpstreamStatusCodeKey, opsStatus)
		}
		return c
	}
	const drain = 1800 * time.Second
	cases := []struct {
		name       string
		opsStatus  int
		err        error
		waited     time.Duration
		wantReason string
		wantStatus int
	}{
		{name: "failover error status", err: fmt.Errorf("wrap: %w", &service.UpstreamFailoverError{StatusCode: 503}), wantReason: "upstream_status", wantStatus: 503},
		{name: "ops recorded status", opsStatus: 502, err: context.Canceled, wantReason: "upstream_status", wantStatus: 502},
		{name: "response header timeout", err: errors.New("net/http: timeout awaiting response headers"), waited: 5 * time.Minute, wantReason: "response_header_timeout"},
		{name: "drain timeout", err: fmt.Errorf("upstream request failed: %w", context.Canceled), waited: drain, wantReason: "drain_timeout"},
		{name: "other cancel", err: context.Canceled, waited: time.Second, wantReason: "canceled"},
		{name: "network error", err: errors.New("dial tcp: connection refused"), waited: time.Second, wantReason: "error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reason, status := classifyNonStreamUnbilled(newCtx(tc.opsStatus), tc.err, tc.waited, drain)
			require.Equal(t, tc.wantReason, reason)
			require.Equal(t, tc.wantStatus, status)
		})
	}
}
