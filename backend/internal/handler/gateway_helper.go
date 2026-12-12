package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

const gatewayStreamHeartbeatBytesKey = "gateway_stream_heartbeat_bytes"

func recordGatewayStreamHeartbeat(c *gin.Context, written int) {
	if c == nil || written <= 0 {
		return
	}
	total, _ := c.Get(gatewayStreamHeartbeatBytesKey)
	bytes, _ := total.(int)
	c.Set(gatewayStreamHeartbeatBytesKey, bytes+written)
}

func gatewayStreamHasOnlyHeartbeats(c *gin.Context) bool {
	if c == nil || c.Writer == nil {
		return false
	}
	value, ok := c.Get(gatewayStreamHeartbeatBytesKey)
	if !ok {
		return false
	}
	heartbeatBytes, _ := value.(int)
	return heartbeatBytes > 0 && c.Writer.Size() == heartbeatBytes
}

// claudeCodeValidator is a singleton validator for Claude Code client detection
var claudeCodeValidator = service.NewClaudeCodeValidator()

// SetClaudeCodeClientContext 检查请求是否来自 Claude Code 客户端，并设置到 context 中
// 返回更新后的 context
func SetClaudeCodeClientContext(c *gin.Context, body []byte, parsedReq *service.ParsedRequest) {
	if c == nil || c.Request == nil {
		return
	}
	ua := c.GetHeader("User-Agent")
	// Fast path：非 Claude CLI UA 直接判定 false，避免热路径二次 JSON 反序列化。
	if !claudeCodeValidator.ValidateUserAgent(ua) {
		ctx := service.SetClaudeCodeClient(c.Request.Context(), false)
		c.Request = c.Request.WithContext(ctx)
		return
	}

	isClaudeCode := false
	if !strings.Contains(c.Request.URL.Path, "messages") {
		// 与 Validate 行为一致：非 messages 路径 UA 命中即可视为 Claude Code 客户端。
		isClaudeCode = true
	} else {
		// 仅在确认为 Claude CLI 且 messages 路径时再做 body 解析。
		bodyMap := claudeCodeBodyMapFromParsedRequest(parsedReq)
		if bodyMap == nil && len(body) > 0 {
			_ = json.Unmarshal(body, &bodyMap)
		}
		isClaudeCode = claudeCodeValidator.Validate(c.Request, bodyMap)
	}

	// 更新 request context
	ctx := service.SetClaudeCodeClient(c.Request.Context(), isClaudeCode)

	// 仅在确认为 Claude Code 客户端时提取版本号写入 context
	if isClaudeCode {
		if version := claudeCodeValidator.ExtractVersion(ua); version != "" {
			ctx = service.SetClaudeCodeVersion(ctx, version)
		}
	}

	c.Request = c.Request.WithContext(ctx)
}

func claudeCodeBodyMapFromParsedRequest(parsedReq *service.ParsedRequest) map[string]any {
	if parsedReq == nil {
		return nil
	}
	bodyMap := map[string]any{
		"model": parsedReq.Model,
	}
	// 探测识别（max_tokens=1）需要看到该字段，复用已解析请求时一并带上。
	if parsedReq.MaxTokens > 0 {
		bodyMap["max_tokens"] = parsedReq.MaxTokens
	}
	if parsedReq.HasSystem {
		if system, ok := parsedReq.SystemValue(); ok {
			bodyMap["system"] = system
		} else {
			bodyMap["system"] = nil
		}
	}
	if parsedReq.MetadataUserID != "" {
		bodyMap["metadata"] = map[string]any{"user_id": parsedReq.MetadataUserID}
	}
	return bodyMap
}

// 并发槽位等待相关常量
//
// 性能优化说明：
// 原实现使用固定间隔（100ms）轮询并发槽位，存在以下问题：
// 1. 高并发时频繁轮询增加 Redis 压力
// 2. 固定间隔可能导致多个请求同时重试（惊群效应）
//
// 新实现使用指数退避 + 抖动算法：
// 1. 初始退避 100ms，每次乘以 1.5，最大 2s
// 2. 添加 ±20% 的随机抖动，分散重试时间点
// 3. 减少 Redis 压力，避免惊群效应
const (
	// maxConcurrencyWait 等待并发槽位的最大时间
	maxConcurrencyWait = 30 * time.Second
	// defaultPingInterval 流式响应等待时发送 ping 的默认间隔
	defaultPingInterval = 10 * time.Second
	// initialBackoff 初始退避时间
	initialBackoff = 100 * time.Millisecond
	// backoffMultiplier 退避时间乘数（指数退避）
	backoffMultiplier = 1.5
	// maxBackoff 最大退避时间
	maxBackoff = 2 * time.Second
)

// SSEPingFormat defines the format of SSE ping events for different platforms
type SSEPingFormat string

const (
	// SSEPingFormatClaude is the Claude/Anthropic SSE ping format
	SSEPingFormatClaude SSEPingFormat = "data: {\"type\": \"ping\"}\n\n"
	// SSEPingFormatNone indicates no ping should be sent (e.g., OpenAI has no ping spec)
	SSEPingFormatNone SSEPingFormat = ""
	// SSEPingFormatComment is an SSE comment ping for OpenAI/Codex CLI clients
	SSEPingFormatComment SSEPingFormat = ":\n\n"
)

// ConcurrencyError represents a concurrency limit error with context
type ConcurrencyError struct {
	SlotType  string
	IsTimeout bool
}

func (e *ConcurrencyError) Error() string {
	if e.IsTimeout {
		return fmt.Sprintf("timeout waiting for %s concurrency slot", e.SlotType)
	}
	return fmt.Sprintf("%s concurrency limit reached", e.SlotType)
}

type WaitQueueFullError struct {
	SlotType string
}

func (e *WaitQueueFullError) Error() string {
	return "Too many pending requests, please retry later"
}

// ConcurrencyHelper provides common concurrency slot management for gateway handlers
type ConcurrencyHelper struct {
	concurrencyService *service.ConcurrencyService
	pingFormat         SSEPingFormat
	pingInterval       time.Duration
}

// NewConcurrencyHelper creates a new ConcurrencyHelper
func NewConcurrencyHelper(concurrencyService *service.ConcurrencyService, pingFormat SSEPingFormat, pingInterval time.Duration) *ConcurrencyHelper {
	if pingInterval < 0 {
		pingInterval = defaultPingInterval
	}
	return &ConcurrencyHelper{
		concurrencyService: concurrencyService,
		pingFormat:         pingFormat,
		pingInterval:       pingInterval,
	}
}

// wrapReleaseOnDone ensures release runs at most once and still triggers on context cancellation.
// 用于避免客户端断开或上游超时导致的并发槽位泄漏。
// 优化：基于 context.AfterFunc 注册回调，避免每请求额外守护 goroutine。
func wrapReleaseOnDone(ctx context.Context, releaseFunc func()) func() {
	if releaseFunc == nil {
		return nil
	}
	var once sync.Once
	releaseOnce := func() {
		once.Do(releaseFunc)
	}
	stop := context.AfterFunc(ctx, releaseOnce)

	return func() {
		_ = stop()
		releaseOnce()
	}
}

// IncrementWaitCount increments the wait count for a user
func (h *ConcurrencyHelper) IncrementWaitCount(ctx context.Context, userID int64, maxWait int) (bool, error) {
	return h.concurrencyService.IncrementWaitCount(ctx, userID, maxWait)
}

// DecrementWaitCount decrements the wait count for a user
func (h *ConcurrencyHelper) DecrementWaitCount(ctx context.Context, userID int64) {
	h.concurrencyService.DecrementWaitCount(ctx, userID)
}

// IncrementAccountWaitCount increments the wait count for an account
func (h *ConcurrencyHelper) IncrementAccountWaitCount(ctx context.Context, accountID int64, maxWait int) (bool, error) {
	return h.concurrencyService.IncrementAccountWaitCount(ctx, accountID, maxWait)
}

// DecrementAccountWaitCount decrements the wait count for an account
func (h *ConcurrencyHelper) DecrementAccountWaitCount(ctx context.Context, accountID int64) {
	h.concurrencyService.DecrementAccountWaitCount(ctx, accountID)
}

// TryAcquireUserSlot 尝试立即获取用户并发槽位。
// 返回值: (releaseFunc, acquired, error)
func (h *ConcurrencyHelper) TryAcquireUserSlot(ctx context.Context, userID int64, maxConcurrency int) (func(), bool, error) {
	result, err := h.concurrencyService.AcquireUserSlot(ctx, userID, maxConcurrency)
	if err != nil {
		return nil, false, err
	}
	if !result.Acquired {
		return nil, false, nil
	}
	return result.ReleaseFunc, true, nil
}

// TryAcquireUserSlotForAPIKey 尝试立即获取用户并发槽位；配置了 API Key 并发上限时
// 同时占用 API Key 槽位。
// 返回值: (releaseFunc, acquired, error)
func (h *ConcurrencyHelper) TryAcquireUserSlotForAPIKey(ctx context.Context, userID int64, maxConcurrency int, apiKeyID int64, apiKeyMaxConcurrency int) (func(), bool, error) {
	if h == nil || h.concurrencyService == nil {
		return nil, false, fmt.Errorf("concurrency service is unavailable")
	}
	// API Key 配了上限时走组合抢占：先 AK 后 user，user 抢不到立即释放 AK。
	// 未配置（0=不限）时保留原来的统计路径，行为与升级前一致。
	if apiKeyMaxConcurrency > 0 && apiKeyID > 0 {
		result, _, err := h.concurrencyService.AcquireUserAndAPIKeySlot(ctx, userID, maxConcurrency, apiKeyID, apiKeyMaxConcurrency)
		if err != nil {
			return nil, false, err
		}
		if result == nil || !result.Acquired {
			return nil, false, nil
		}
		return result.ReleaseFunc, true, nil
	}
	releaseFunc, acquired, err := h.TryAcquireUserSlot(ctx, userID, maxConcurrency)
	if err != nil || !acquired {
		return releaseFunc, acquired, err
	}
	return h.withAPIKeySlot(ctx, apiKeyID, releaseFunc), true, nil
}

// AcquireUserSlotForAPIKeyWithWait acquires a user concurrency slot for a
// connection that cannot carry SSE pings, such as a WebSocket turn. Like the
// HTTP path, it waits in the bounded per-user queue for up to timeout instead
// of failing as soon as the user is at the limit.
//
// When the API key carries its own concurrency limit, both levels are acquired
// in one round and the wait lands on whichever queue is saturated, so a turn
// never holds one level while it waits on the other.
//
// It returns *WaitQueueFullError when the queue is full, *ConcurrencyError when
// the wait times out, and the context error when ctx ends first.
func (h *ConcurrencyHelper) AcquireUserSlotForAPIKeyWithWait(ctx context.Context, userID int64, maxConcurrency int, apiKeyID int64, apiKeyMaxConcurrency int, timeout time.Duration) (func(), error) {
	if apiKeyMaxConcurrency > 0 && apiKeyID > 0 {
		return h.waitForUserAndAPIKeySlot(ctx, userID, maxConcurrency, apiKeyID, apiKeyMaxConcurrency, timeout)
	}
	releaseFunc, acquired, err := h.TryAcquireUserSlot(ctx, userID, maxConcurrency)
	if err != nil {
		return nil, err
	}
	if acquired {
		return h.withAPIKeySlot(ctx, apiKeyID, releaseFunc), nil
	}

	queueLimit := service.CalculateMaxWait(maxConcurrency) - maxConcurrency
	if queueLimit < 1 {
		queueLimit = 1
	}
	canWait, err := h.IncrementWaitCount(ctx, userID, queueLimit)
	if err != nil {
		return nil, err
	}
	if !canWait {
		return nil, &WaitQueueFullError{SlotType: "user"}
	}
	defer h.DecrementWaitCount(ctx, userID)

	releaseFunc, err = h.waitForUserSlot(ctx, userID, maxConcurrency, timeout)
	if err != nil {
		return nil, err
	}
	return h.withAPIKeySlot(ctx, apiKeyID, releaseFunc), nil
}

// waitForUserSlot polls for a user slot with the same backoff as
// waitForSlotWithPingTimeout, without writing anything to the client.
func (h *ConcurrencyHelper) waitForUserSlot(ctx context.Context, userID int64, maxConcurrency int, timeout time.Duration) (func(), error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	backoff := initialBackoff
	timer := time.NewTimer(backoff)
	defer timer.Stop()

	for {
		select {
		case <-waitCtx.Done():
			if parentErr := ctx.Err(); parentErr != nil {
				return nil, parentErr
			}
			return nil, &ConcurrencyError{SlotType: "user", IsTimeout: true}
		case <-timer.C:
			result, err := h.concurrencyService.AcquireUserSlot(waitCtx, userID, maxConcurrency)
			if err != nil {
				if parentErr := ctx.Err(); parentErr != nil {
					return nil, parentErr
				}
				if waitCtx.Err() != nil {
					return nil, &ConcurrencyError{SlotType: "user", IsTimeout: true}
				}
				return nil, err
			}
			if result.Acquired {
				return result.ReleaseFunc, nil
			}
			backoff = nextBackoff(backoff)
			timer.Reset(backoff)
		}
	}
}

// waitForUserAndAPIKeySlot waits for the combined "API key slot + user slot"
// pair. It mirrors waitForUserSlot, but acquires both levels in one round and
// queues on whichever level is saturated.
func (h *ConcurrencyHelper) waitForUserAndAPIKeySlot(ctx context.Context, userID int64, maxConcurrency int, apiKeyID int64, apiKeyMaxConcurrency int, timeout time.Duration) (func(), error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	queueLimitFor := func(limit int) int {
		queued := service.CalculateMaxWait(limit) - limit
		if queued < 1 {
			queued = 1
		}
		return queued
	}

	waitingOn := ""
	waitingID := int64(0)
	// 待机队列计数必须在所有退出路径上撤销，否则超时后队列会永久占位。
	leaveQueue := func() {
		switch waitingOn {
		case "api_key":
			h.concurrencyService.DecrementAPIKeyWaitCount(ctx, waitingID)
		case "user":
			h.DecrementWaitCount(ctx, waitingID)
		}
		waitingOn, waitingID = "", 0
	}
	defer leaveQueue()

	enterQueue := func(slotType string, id int64, limit int) (bool, error) {
		if waitingOn == slotType && waitingID == id {
			return true, nil
		}
		leaveQueue()
		var (
			canWait bool
			err     error
		)
		if slotType == "api_key" {
			canWait, err = h.concurrencyService.IncrementAPIKeyWaitCount(ctx, id, queueLimitFor(limit))
		} else {
			canWait, err = h.IncrementWaitCount(ctx, id, queueLimitFor(limit))
		}
		if err != nil || !canWait {
			return false, err
		}
		waitingOn, waitingID = slotType, id
		return true, nil
	}

	// attemptAcquire 抢一次组合槽位；抢不到时把当前请求挂到被卡住的那一级队列上，
	// 队列已满则返回 *WaitQueueFullError，让调用方立刻失败而不是空转。
	attemptAcquire := func() (func(), bool, error) {
		result, waitOn, err := h.concurrencyService.AcquireUserAndAPIKeySlot(waitCtx, userID, maxConcurrency, apiKeyID, apiKeyMaxConcurrency)
		if err != nil {
			return nil, false, err
		}
		if result != nil && result.Acquired {
			return result.ReleaseFunc, true, nil
		}
		if waitOn == "" {
			waitOn = "user"
		}
		id := userID
		limit := maxConcurrency
		if waitOn == "api_key" {
			id, limit = apiKeyID, apiKeyMaxConcurrency
		}
		canWait, queueErr := enterQueue(waitOn, id, limit)
		if queueErr != nil {
			return nil, false, queueErr
		}
		if !canWait {
			return nil, false, &WaitQueueFullError{SlotType: waitOn}
		}
		return nil, false, nil
	}

	if releaseFunc, acquired, err := attemptAcquire(); err != nil || acquired {
		return releaseFunc, err
	}

	backoff := initialBackoff
	timer := time.NewTimer(backoff)
	defer timer.Stop()

	for {
		select {
		case <-waitCtx.Done():
			if parentErr := ctx.Err(); parentErr != nil {
				return nil, parentErr
			}
			blockedOn := waitingOn
			if blockedOn == "" {
				blockedOn = "user"
			}
			return nil, &ConcurrencyError{SlotType: blockedOn, IsTimeout: true}
		case <-timer.C:
			releaseFunc, acquired, err := attemptAcquire()
			if err != nil {
				if parentErr := ctx.Err(); parentErr != nil {
					return nil, parentErr
				}
				if waitCtx.Err() != nil {
					return nil, &ConcurrencyError{SlotType: "user", IsTimeout: true}
				}
				return nil, err
			}
			if acquired {
				return releaseFunc, nil
			}
			backoff = nextBackoff(backoff)
			timer.Reset(backoff)
		}
	}
}

// AcquireOpenAIWSIngressLease bounds the whole client WebSocket lifecycle,
// independently from per-turn user and account slots.
func (h *ConcurrencyHelper) AcquireOpenAIWSIngressLease(ctx context.Context, apiKeyID int64, maxConnections int) (*service.OpenAIWSIngressLease, bool, error) {
	if h == nil || h.concurrencyService == nil {
		return nil, false, fmt.Errorf("concurrency service is unavailable")
	}
	return h.concurrencyService.AcquireOpenAIWSIngressLease(ctx, apiKeyID, maxConnections)
}

// TryAcquireAccountSlot 尝试立即获取账号并发槽位。
// 返回值: (releaseFunc, acquired, error)
func (h *ConcurrencyHelper) TryAcquireAccountSlot(ctx context.Context, accountID int64, maxConcurrency int) (func(), bool, error) {
	result, err := h.concurrencyService.AcquireAccountSlot(ctx, accountID, maxConcurrency)
	if err != nil {
		return nil, false, err
	}
	if !result.Acquired {
		return nil, false, nil
	}
	return result.ReleaseFunc, true, nil
}

// AcquireUserSlotWithWait acquires a user concurrency slot, waiting if necessary.
// For streaming requests, sends ping events during the wait.
// streamStarted is updated if streaming response has begun.
func (h *ConcurrencyHelper) AcquireUserSlotWithWait(c *gin.Context, userID int64, maxConcurrency int, isStream bool, streamStarted *bool) (func(), error) {
	if apiKeyID, apiKeyMax := apiKeyLimitsFromGin(c); apiKeyMax > 0 && apiKeyID > 0 {
		return h.acquireUserAndAPIKeySlotWithWait(c, userID, maxConcurrency, apiKeyID, apiKeyMax, maxConcurrencyWait, isStream, streamStarted)
	}
	return h.acquireUserSlotWithWaitTimeout(c, userID, maxConcurrency, maxConcurrencyWait, isStream, streamStarted)
}

// apiKeyLimitsFromGin 返回当前请求的 API Key ID 与其并发上限（0 = 不限制）。
// 认证中间件已把 key 放进 gin.Context，热路径不再回源 DB。
func apiKeyLimitsFromGin(c *gin.Context) (int64, int) {
	if c == nil {
		return 0, 0
	}
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.ID <= 0 {
		return 0, 0
	}
	return apiKey.ID, apiKey.Concurrency
}

// acquireUserAndAPIKeySlotWithWait 在同一轮里抢占「API Key 槽 -> 用户槽」，两级共用
// 同一个 deadline 与同一套退避/SSE ping；API Key 满则在 AK 队列等待，用户槽满则在
// 用户队列等待。两个队列使用独立计数器，避免把大量 key 耦进同一个用户等待队列。
func (h *ConcurrencyHelper) acquireUserAndAPIKeySlotWithWait(
	c *gin.Context,
	userID int64,
	userMaxConcurrency int,
	apiKeyID int64,
	apiKeyMaxConcurrency int,
	timeout time.Duration,
	isStream bool,
	streamStarted *bool,
) (func(), error) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()

	queueLimit := func(limit int) int {
		queued := service.CalculateMaxWait(limit) - limit
		if queued < 1 {
			queued = 1
		}
		return queued
	}
	idFor := func(slotType string) int64 {
		if slotType == "api_key" {
			return apiKeyID
		}
		return userID
	}
	limitFor := func(slotType string) int {
		if slotType == "api_key" {
			return apiKeyMaxConcurrency
		}
		return userMaxConcurrency
	}

	waitingOn := ""
	waitingID := int64(0)
	// 注意：defer 的参数在注册时求值，这里必须用闭包读取最终值，否则超时/出错时
	// 不会退出等待队列，计数会泄漏。
	defer func() {
		h.leaveWaitQueue(waitingOn, waitingID)
	}()

	// enterWaitQueue 切换到「当前阻塞维度」的等待队列；切换时先退出旧队列。
	enterWaitQueue := func(slotType string, id int64, limit int) (bool, error) {
		h.leaveWaitQueue(waitingOn, waitingID)
		waitingOn, waitingID = "", 0
		var (
			canWait bool
			err     error
		)
		if slotType == "api_key" {
			canWait, err = h.concurrencyService.IncrementAPIKeyWaitCount(ctx, id, queueLimit(limit))
		} else {
			canWait, err = h.concurrencyService.IncrementWaitCount(ctx, id, queueLimit(limit))
		}
		if err != nil {
			return false, err
		}
		if canWait {
			waitingOn, waitingID = slotType, id
		}
		return canWait, nil
	}

	attempt := func() (*service.AcquireResult, string, error) {
		return h.concurrencyService.AcquireUserAndAPIKeySlot(ctx, userID, userMaxConcurrency, apiKeyID, apiKeyMaxConcurrency)
	}

	result, waitOn, err := attempt()
	if err != nil {
		return nil, err
	}
	if result != nil && result.Acquired {
		return result.ReleaseFunc, nil
	}
	if waitOn == "" {
		waitOn = "user"
	}
	canWait, err := enterWaitQueue(waitOn, idFor(waitOn), limitFor(waitOn))
	if err != nil {
		return nil, err
	}
	if !canWait {
		return nil, &WaitQueueFullError{SlotType: waitOn}
	}

	needPing := isStream && h.pingFormat != "" && h.pingInterval > 0
	var flusher http.Flusher
	if needPing {
		var ok bool
		flusher, ok = c.Writer.(http.Flusher)
		if !ok {
			return nil, fmt.Errorf("streaming not supported")
		}
	}
	var pingCh <-chan time.Time
	if needPing {
		pingTicker := time.NewTicker(h.pingInterval)
		defer pingTicker.Stop()
		pingCh = pingTicker.C
	}

	waitStarted := time.Now()
	backoff := initialBackoff
	timer := time.NewTimer(backoff)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			if parentErr := c.Request.Context().Err(); parentErr != nil {
				return nil, parentErr
			}
			blockedOn := waitingOn
			if blockedOn == "" {
				blockedOn = "user"
			}
			if blockedOn == "api_key" {
				// 可观测性：AK 闸拒绝时记录 key/上限/等待耗时，便于区分「限额 429」与 Redis 故障。
				logger.LegacyPrintf(
					"handler.concurrency",
					"gateway.api_key_slot_rejected api_key_id=%d limit=%d user_id=%d wait_ms=%d",
					apiKeyID, apiKeyMaxConcurrency, userID, time.Since(waitStarted).Milliseconds(),
				)
			}
			return nil, &ConcurrencyError{
				SlotType:  blockedOn,
				IsTimeout: true,
			}

		case <-pingCh:
			if !*streamStarted {
				c.Header("Content-Type", "text/event-stream")
				c.Header("Cache-Control", "no-cache")
				c.Header("Connection", "keep-alive")
				c.Header("X-Accel-Buffering", "no")
				*streamStarted = true
			}
			written, err := fmt.Fprint(c.Writer, string(h.pingFormat))
			if err != nil {
				return nil, err
			}
			recordGatewayStreamHeartbeat(c, written)
			flusher.Flush()

		case <-timer.C:
			result, waitOn, err := attempt()
			if err != nil {
				return nil, err
			}
			if result != nil && result.Acquired {
				h.leaveWaitQueue(waitingOn, waitingID)
				waitingOn, waitingID = "", 0
				return result.ReleaseFunc, nil
			}
			if waitOn != "" && waitOn != waitingOn {
				canWait, err := enterWaitQueue(waitOn, idFor(waitOn), limitFor(waitOn))
				if err != nil {
					return nil, err
				}
				if !canWait {
					return nil, &WaitQueueFullError{SlotType: waitOn}
				}
			}
			backoff = nextBackoff(backoff)
			timer.Reset(backoff)
		}
	}
}

// leaveWaitQueue 退出等待队列，使用后台 ctx 保证一定执行。
func (h *ConcurrencyHelper) leaveWaitQueue(slotType string, id int64) {
	if slotType == "" || id <= 0 || h == nil || h.concurrencyService == nil {
		return
	}
	if slotType == "api_key" {
		h.concurrencyService.DecrementAPIKeyWaitCount(context.Background(), id)
		return
	}
	h.concurrencyService.DecrementWaitCount(context.Background(), id)
}

func (h *ConcurrencyHelper) acquireUserSlotWithWaitTimeout(c *gin.Context, userID int64, maxConcurrency int, timeout time.Duration, isStream bool, streamStarted *bool) (func(), error) {
	ctx := c.Request.Context()

	// Try to acquire immediately
	releaseFunc, acquired, err := h.TryAcquireUserSlot(ctx, userID, maxConcurrency)
	if err != nil {
		return nil, err
	}

	if acquired {
		return h.withAPIKeySlotFromGin(c, releaseFunc), nil
	}

	queueLimit := service.CalculateMaxWait(maxConcurrency) - maxConcurrency
	if queueLimit < 1 {
		queueLimit = 1
	}
	canWait, err := h.IncrementWaitCount(ctx, userID, queueLimit)
	if err != nil {
		return nil, err
	}
	if !canWait {
		return nil, &WaitQueueFullError{SlotType: "user"}
	}
	defer h.DecrementWaitCount(ctx, userID)

	// Need to wait - handle streaming ping if needed
	releaseFunc, err = h.waitForSlotWithPingTimeout(c, "user", userID, maxConcurrency, timeout, isStream, streamStarted, false)
	if err != nil {
		return nil, err
	}
	return h.withAPIKeySlotFromGin(c, releaseFunc), nil
}

func (h *ConcurrencyHelper) withAPIKeySlotFromGin(c *gin.Context, releaseFunc func()) func() {
	if c == nil {
		return releaseFunc
	}
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		return releaseFunc
	}
	return h.withAPIKeySlot(c.Request.Context(), apiKey.ID, releaseFunc)
}

func (h *ConcurrencyHelper) withAPIKeySlot(ctx context.Context, apiKeyID int64, releaseFunc func()) func() {
	if h == nil || h.concurrencyService == nil || apiKeyID <= 0 {
		return releaseFunc
	}
	apiKeyReleaseFunc := h.concurrencyService.TrackAPIKeySlot(ctx, apiKeyID)
	return func() {
		if releaseFunc != nil {
			releaseFunc()
		}
		if apiKeyReleaseFunc != nil {
			apiKeyReleaseFunc()
		}
	}
}

// AcquireAccountSlotWithWait acquires an account concurrency slot, waiting if necessary.
// For streaming requests, sends ping events during the wait.
// streamStarted is updated if streaming response has begun.
func (h *ConcurrencyHelper) AcquireAccountSlotWithWait(c *gin.Context, accountID int64, maxConcurrency int, isStream bool, streamStarted *bool) (func(), error) {
	ctx := c.Request.Context()

	// Try to acquire immediately
	releaseFunc, acquired, err := h.TryAcquireAccountSlot(ctx, accountID, maxConcurrency)
	if err != nil {
		return nil, err
	}

	if acquired {
		return releaseFunc, nil
	}

	// Need to wait - handle streaming ping if needed
	return h.waitForSlotWithPing(c, "account", accountID, maxConcurrency, isStream, streamStarted)
}

// waitForSlotWithPing waits for a concurrency slot, sending ping events for streaming requests.
// streamStarted pointer is updated when streaming begins (for proper error handling by caller).
func (h *ConcurrencyHelper) waitForSlotWithPing(c *gin.Context, slotType string, id int64, maxConcurrency int, isStream bool, streamStarted *bool) (func(), error) {
	return h.waitForSlotWithPingTimeout(c, slotType, id, maxConcurrency, maxConcurrencyWait, isStream, streamStarted, false)
}

// waitForSlotWithPingTimeout waits for a concurrency slot with a custom timeout.
func (h *ConcurrencyHelper) waitForSlotWithPingTimeout(c *gin.Context, slotType string, id int64, maxConcurrency int, timeout time.Duration, isStream bool, streamStarted *bool, tryImmediate bool) (func(), error) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()

	acquireSlot := func() (*service.AcquireResult, error) {
		if slotType == "user" {
			return h.concurrencyService.AcquireUserSlot(ctx, id, maxConcurrency)
		}
		return h.concurrencyService.AcquireAccountSlot(ctx, id, maxConcurrency)
	}

	if tryImmediate {
		result, err := acquireSlot()
		if err != nil {
			return nil, err
		}
		if result.Acquired {
			return result.ReleaseFunc, nil
		}
	}

	// Determine if ping is needed (streaming + ping format defined)
	needPing := isStream && h.pingFormat != "" && h.pingInterval > 0

	var flusher http.Flusher
	if needPing {
		var ok bool
		flusher, ok = c.Writer.(http.Flusher)
		if !ok {
			return nil, fmt.Errorf("streaming not supported")
		}
	}

	// Only create ping ticker if ping is needed
	var pingCh <-chan time.Time
	if needPing {
		pingTicker := time.NewTicker(h.pingInterval)
		defer pingTicker.Stop()
		pingCh = pingTicker.C
	}

	backoff := initialBackoff
	timer := time.NewTimer(backoff)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			if parentErr := c.Request.Context().Err(); parentErr != nil {
				return nil, parentErr
			}
			return nil, &ConcurrencyError{
				SlotType:  slotType,
				IsTimeout: true,
			}

		case <-pingCh:
			// Send ping to keep connection alive
			if !*streamStarted {
				c.Header("Content-Type", "text/event-stream")
				c.Header("Cache-Control", "no-cache")
				c.Header("Connection", "keep-alive")
				c.Header("X-Accel-Buffering", "no")
				*streamStarted = true
			}
			written, err := fmt.Fprint(c.Writer, string(h.pingFormat))
			if err != nil {
				return nil, err
			}
			recordGatewayStreamHeartbeat(c, written)
			flusher.Flush()

		case <-timer.C:
			// Try to acquire slot
			result, err := acquireSlot()
			if err != nil {
				return nil, err
			}

			if result.Acquired {
				return result.ReleaseFunc, nil
			}
			backoff = nextBackoff(backoff)
			timer.Reset(backoff)
		}
	}
}

// AcquireAccountSlotWithWaitTimeout acquires an account slot with a custom timeout (keeps SSE ping).
func (h *ConcurrencyHelper) AcquireAccountSlotWithWaitTimeout(c *gin.Context, accountID int64, maxConcurrency int, timeout time.Duration, isStream bool, streamStarted *bool) (func(), error) {
	return h.waitForSlotWithPingTimeout(c, "account", accountID, maxConcurrency, timeout, isStream, streamStarted, true)
}

// nextBackoff 计算下一次退避时间
// 性能优化：使用指数退避 + 随机抖动，避免惊群效应
// current: 当前退避时间
// 返回值：下一次退避时间（100ms ~ 2s 之间）
func nextBackoff(current time.Duration) time.Duration {
	// 指数退避：当前时间 * 1.5
	next := time.Duration(float64(current) * backoffMultiplier)
	if next > maxBackoff {
		next = maxBackoff
	}
	// 添加 ±20% 的随机抖动（jitter 范围 0.8 ~ 1.2）
	// 抖动可以分散多个请求的重试时间点，避免同时冲击 Redis
	jitter := 0.8 + rand.Float64()*0.4
	jittered := time.Duration(float64(next) * jitter)
	if jittered < initialBackoff {
		return initialBackoff
	}
	if jittered > maxBackoff {
		return maxBackoff
	}
	return jittered
}
