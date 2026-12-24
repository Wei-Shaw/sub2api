package handler

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// nonStreamClientDisconnectTimeout 返回非流式请求客户端断开后的后台等待上限；0 表示关闭。
func (h *GatewayHandler) nonStreamClientDisconnectTimeout() time.Duration {
	if h == nil || h.cfg == nil || h.cfg.Gateway.NonStreamClientDisconnectTimeout <= 0 {
		return 0
	}
	return time.Duration(h.cfg.Gateway.NonStreamClientDisconnectTimeout) * time.Second
}

// nonStreamDrainTracker 跟踪一次开启了续跑的非流式请求：最后一次转发的账号与结果，
// 用于在请求结束时为「客户端已断开、最终没有可计费结果」的情况打未计费日志。
// 只在 handler 自身的 goroutine 内使用，无需加锁。nil 表示未开启（方法均可安全调用）。
type nonStreamDrainTracker struct {
	drain      *service.NonStreamDisconnectDrain
	reqLog     *zap.Logger
	forwarded  bool
	billable   bool
	account    *service.Account
	err        error
	returnedAt time.Time
}

// prepareNonStreamDisconnectDrain 为非流式请求开启客户端断开后的上游续跑（见
// service.WithNonStreamDisconnectDrain），并返回并发名额的释放 context：
//
//   - 未开启（流式或配置为 0）：返回 c.Request.Context()，名额仍在客户端断开时释放，行为不变；
//   - 开启：返回一个不随客户端断开、只在 handler 返回时取消的 context，使用户/账号名额
//     在后台等待上游期间继续占用，上游结束后由既有的显式释放/defer 释放（仍只释放一次）。
//
// 必须在 reqStream 已知、首次 wrapReleaseOnDone 之前调用；cleanup 须 defer，它同时负责
// 输出未计费日志（gateway.nonstream_client_disconnected_unbilled）。
func (h *GatewayHandler) prepareNonStreamDisconnectDrain(c *gin.Context, reqLog *zap.Logger, stream bool) (context.Context, *nonStreamDrainTracker, func()) {
	if stream || c == nil || c.Request == nil {
		return requestContextOrBackground(c), nil, func() {}
	}
	drainCtx, drain := service.WithNonStreamDisconnectDrain(c.Request.Context(), h.nonStreamClientDisconnectTimeout())
	if drain == nil {
		return c.Request.Context(), nil, func() {}
	}
	c.Request = c.Request.WithContext(drainCtx)
	slotCtx, cancelSlot := context.WithCancel(context.WithoutCancel(drainCtx))
	tracker := &nonStreamDrainTracker{drain: drain, reqLog: reqLog}
	return slotCtx, tracker, func() {
		cancelSlot()
		tracker.logUnbilled(c)
		drain.Stop()
	}
}

func requestContextOrBackground(c *gin.Context) context.Context {
	if c == nil || c.Request == nil {
		return context.Background()
	}
	return c.Request.Context()
}

// noteForward 记录一次转发的结果；有结果（含与错误一起返回的部分结果）即视为可计费，
// 各 handler 对它都会提交 usage。
func (t *nonStreamDrainTracker) noteForward(account *service.Account, result *service.ForwardResult, err error) {
	if t == nil {
		return
	}
	t.forwarded = true
	t.account = account
	t.err = err
	t.returnedAt = time.Now()
	if result != nil {
		t.billable = true
	}
}

// waitedAfterDisconnect 返回客户端断开到 at 之间的时长；客户端在 at 之前没有断开返回 false。
func (t *nonStreamDrainTracker) waitedAfterDisconnect(at time.Time) (time.Duration, bool) {
	disconnectedAt, ok := t.drain.DisconnectedAt()
	if !ok || disconnectedAt.After(at) {
		return 0, false
	}
	return at.Sub(disconnectedAt), true
}

// logUnbilled 在请求结束时调用：开启了续跑、确实转发过、客户端在最后一次转发返回前已断开、
// 且没有拿到可计费结果时，输出一条 Warn，供统计续跑后仍然漏计的请求。
func (t *nonStreamDrainTracker) logUnbilled(c *gin.Context) {
	if t == nil || !t.forwarded || t.billable || t.reqLog == nil {
		return
	}
	waited, ok := t.waitedAfterDisconnect(t.returnedAt)
	if !ok {
		return
	}
	reason, status := classifyNonStreamUnbilled(c, t.err, waited, t.drain.Timeout)
	fields := []zap.Field{
		zap.String("reason", reason),
		zap.Int("upstream_status_code", status),
		zap.Int64("waited_after_disconnect_ms", waited.Milliseconds()),
		zap.Int64("drain_timeout_ms", t.drain.Timeout.Milliseconds()),
	}
	if t.account != nil {
		fields = append(fields, zap.Int64("account_id", t.account.ID), zap.String("account_name", t.account.Name))
	}
	if t.err != nil {
		msg := t.err.Error()
		if len(msg) > 300 {
			msg = msg[:300]
		}
		fields = append(fields, zap.String("error", msg))
	}
	t.reqLog.Warn("gateway.nonstream_client_disconnected_unbilled", fields...)
}

// classifyNonStreamUnbilled 归类断开后没能计费的原因：
//   - upstream_status：上游返回了错误状态码（status 为该状态码）；
//   - response_header_timeout：等待上游响应头超时（gateway.response_header_timeout）；
//   - drain_timeout：超过续跑上限，上游请求被取消；
//   - canceled：其他取消（如同账号重试的退避等待随客户端中止）；
//   - error：其他错误（网络错误等）。
func classifyNonStreamUnbilled(c *gin.Context, err error, waited, drainTimeout time.Duration) (string, int) {
	var failoverErr *service.UpstreamFailoverError
	if errors.As(err, &failoverErr) && failoverErr.StatusCode > 0 {
		return "upstream_status", failoverErr.StatusCode
	}
	if status := opsUpstreamStatusCode(c); status > 0 {
		return "upstream_status", status
	}
	msg := ""
	if err != nil {
		msg = strings.ToLower(err.Error())
	}
	if strings.Contains(msg, "timeout awaiting response headers") {
		return "response_header_timeout", 0
	}
	canceled := errors.Is(err, context.Canceled) || strings.Contains(msg, "context canceled")
	if canceled && drainTimeout > 0 && waited >= drainTimeout-time.Second {
		return "drain_timeout", 0
	}
	if canceled {
		return "canceled", 0
	}
	return "error", 0
}

func opsUpstreamStatusCode(c *gin.Context) int {
	if c == nil {
		return 0
	}
	value, ok := c.Get(service.OpsUpstreamStatusCodeKey)
	if !ok {
		return 0
	}
	switch status := value.(type) {
	case int:
		return status
	case int64:
		return int(status)
	}
	return 0
}

// logNonStreamDisconnectBilling 为「客户端已断开、后台等到上游结果并进入计费」的非流式请求
// 打一条可追溯日志。未开启续跑或客户端未断开时不输出。
func logNonStreamDisconnectBilling(c *gin.Context, reqLog *zap.Logger, tracker *nonStreamDrainTracker, account *service.Account, result *service.ForwardResult) {
	if tracker == nil || result == nil || reqLog == nil {
		return
	}
	disconnectedAt, ok := tracker.drain.DisconnectedAt()
	if !ok || c == nil || c.Request == nil || c.Request.Context().Err() == nil {
		return
	}
	fields := []zap.Field{
		zap.String("upstream_request_id", result.RequestID),
		zap.String("billing_model", result.Model),
		zap.String("upstream_model", result.UpstreamModel),
		zap.Int64("waited_after_disconnect_ms", time.Since(disconnectedAt).Milliseconds()),
		zap.Int64("upstream_duration_ms", result.Duration.Milliseconds()),
		zap.Int("input_tokens", result.Usage.InputTokens),
		zap.Int("output_tokens", result.Usage.OutputTokens),
		zap.Int("cache_creation_input_tokens", result.Usage.CacheCreationInputTokens),
		zap.Int("cache_read_input_tokens", result.Usage.CacheReadInputTokens),
	}
	if account != nil {
		fields = append(fields, zap.Int64("account_id", account.ID), zap.String("account_name", account.Name))
	}
	reqLog.Info("gateway.nonstream_client_disconnected_billed", fields...)
}
