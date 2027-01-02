package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/cespare/xxhash/v2"
	gocache "github.com/patrickmn/go-cache"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"golang.org/x/sync/singleflight"
)

const (
	claudeAPIURL            = "https://api.anthropic.com/v1/messages?beta=true"
	claudeAPICountTokensURL = "https://api.anthropic.com/v1/messages/count_tokens?beta=true"
	stickySessionTTL        = time.Hour // 粘性会话TTL
	defaultMaxLineSize      = 500 * 1024 * 1024
	// Canonical Claude Code banner. Keep it EXACT (no trailing whitespace/newlines)
	// to match real Claude CLI traffic as closely as possible. When we need a visual
	// separator between system blocks, we add "\n\n" at concatenation time.
	claudeCodeSystemPrompt = "You are Claude Code, Anthropic's official CLI for Claude."
	// claudeCodeSystemPromptExpansion 是真实 Claude Code 主系统提示词中"与具体工具无关"
	// 的通用段落（身份/用途总述 + 安全声明 + URL 告警 + Tone and style），逐字取自真实
	// CLI（2.1.x 一致）。伪装路径用它把 system 块数从 2 提升到 3、体量贴近真实 CC，同时
	// 刻意排除 # Doing tasks / # Using your tools / # Executing actions 等会污染被代理
	// 用户行为的工具专属指令。
	claudeCodeSystemPromptExpansion = `You are an interactive agent that helps users with software engineering tasks. Use the instructions below and the tools available to you to assist the user.

IMPORTANT: Assist with authorized security testing, defensive security, CTF challenges, and educational contexts. Refuse requests for destructive techniques, DoS attacks, mass targeting, supply chain compromise, or detection evasion for malicious purposes. Dual-use security tools (C2 frameworks, credential testing, exploit development) require clear authorization context: pentesting engagements, CTF competitions, security research, or defensive use cases.
IMPORTANT: You must NEVER generate or guess URLs for the user unless you are confident that the URLs are for helping the user with programming. You may use URLs provided by the user in their messages or local files.

# Tone and style
 - Only use emojis if the user explicitly requests it. Avoid using emojis in all communication unless asked.
 - Your responses should be short and concise.
 - When referencing specific functions or pieces of code include the pattern file_path:line_number to allow the user to easily navigate to the source code location.
 - When referencing GitHub issues or pull requests, use the owner/repo#123 format (e.g. anthropics/claude-code#100) so they render as clickable links.
 - Do not use a colon before tool calls. Your tool calls may not be shown directly in the output, so text like "Let me read the file:" followed by a read tool call should just be "Let me read the file." with a period.`
	maxCacheControlBlocks = 4 // Anthropic API 允许的最大 cache_control 块数量

	defaultUserGroupRateCacheTTL           = 30 * time.Second
	defaultModelsListCacheTTL              = 15 * time.Second
	postUsageBillingTimeout                = 15 * time.Second
	claudeCodeNoopDeltaKeepaliveMinVersion = "2.1.193"
	debugGatewayBodyEnv                    = "SUB2API_DEBUG_GATEWAY_BODY"
	// 上游错误体只需要提取错误 JSON/日志摘要，默认 512KiB 避免错误风暴叠加大请求体。
	gatewayUpstreamErrorBodyReadLimit int64 = 512 << 10
)

const (
	claudeMimicDebugInfoKey = "claude_mimic_debug_info"
)

const (
	cacheTTLTarget5m                   = "5m"
	cacheTTLTarget1h                   = "1h"
	compositeModelOwnershipCachePrefix = "composite-owner|"
)

// ForceCacheBillingContextKey 强制缓存计费上下文键
// 用于粘性会话切换时，将 input_tokens 转为 cache_read_input_tokens 计费
type forceCacheBillingKeyType struct{}

// accountWithLoad 账号与负载信息的组合，用于负载感知调度
type accountWithLoad struct {
	account  *Account
	loadInfo *AccountLoadInfo
}

var ForceCacheBillingContextKey = forceCacheBillingKeyType{}

var (
	windowCostPrefetchCacheHitTotal  atomic.Int64
	windowCostPrefetchCacheMissTotal atomic.Int64
	windowCostPrefetchBatchSQLTotal  atomic.Int64
	windowCostPrefetchFallbackTotal  atomic.Int64
	windowCostPrefetchErrorTotal     atomic.Int64

	userGroupRateCacheHitTotal      atomic.Int64
	userGroupRateCacheMissTotal     atomic.Int64
	userGroupRateCacheLoadTotal     atomic.Int64
	userGroupRateCacheSFSharedTotal atomic.Int64
	userGroupRateCacheFallbackTotal atomic.Int64

	modelsListCacheHitTotal   atomic.Int64
	modelsListCacheMissTotal  atomic.Int64
	modelsListCacheStoreTotal atomic.Int64

	// Deprecated: flusher_enabled=true 后不再增长(仅 flag=false 降级直写路径使用);新主路径见 FlusherMetrics。remove after 2026-09。
	// userPlatformQuotaDBIncrErrorTotal 统计 finalizePostUsageBilling 异步 goroutine
	// 中 IncrementUsageWithReset 失败次数。Redis 已成功累加 + DB 写失败意味着
	// Redis cache TTL 过期或被清后该笔 cost 会丢失（与实际消费偏差）。
	// oncall 通过 GatewayUserPlatformQuotaIncrStats() 暴露给 ops 面板做阈值告警。
	userPlatformQuotaDBIncrErrorTotal atomic.Int64
	// Deprecated: flusher_enabled=true 后不再增长(仅 flag=false 降级直写路径使用);新主路径见 FlusherMetrics。remove after 2026-09。
	// userPlatformQuotaDBIncrLegacyErrorTotal 统计 legacy postUsageBilling
	// （applyUsageBilling 在 repo==nil 时 fallback）路径下的失败次数；
	// 与 DB Incr 失败分开计数，便于区分"主路径暂时故障"vs"基础设施长期未配齐"。
	userPlatformQuotaDBIncrLegacyErrorTotal atomic.Int64
	// userPlatformQuotaSentinelSetCacheErrorTotal 统计 checkUserPlatformQuotaEligibility
	// 在 DB 无行时回填 sentinel cache entry 写 Redis 失败的次数（phase A）。
	userPlatformQuotaSentinelSetCacheErrorTotal atomic.Int64
)

func GatewayWindowCostPrefetchStats() (cacheHit, cacheMiss, batchSQL, fallback, errCount int64) {
	return windowCostPrefetchCacheHitTotal.Load(),
		windowCostPrefetchCacheMissTotal.Load(),
		windowCostPrefetchBatchSQLTotal.Load(),
		windowCostPrefetchFallbackTotal.Load(),
		windowCostPrefetchErrorTotal.Load()
}

func GatewayUserGroupRateCacheStats() (cacheHit, cacheMiss, load, singleflightShared, fallback int64) {
	return userGroupRateCacheHitTotal.Load(),
		userGroupRateCacheMissTotal.Load(),
		userGroupRateCacheLoadTotal.Load(),
		userGroupRateCacheSFSharedTotal.Load(),
		userGroupRateCacheFallbackTotal.Load()
}

func GatewayModelsListCacheStats() (cacheHit, cacheMiss, store int64) {
	return modelsListCacheHitTotal.Load(), modelsListCacheMissTotal.Load(), modelsListCacheStoreTotal.Load()
}

// GatewayUserPlatformQuotaIncrStats 返回 (mainPathErr, legacyPathErr, sentinelSetErr)。
// mainPathErr：finalizePostUsageBilling 异步 goroutine 写 DB 失败累计次数；
// legacyPathErr：postUsageBilling fallback 路径写 DB 失败累计次数；
// sentinelSetErr：DB 无行时回填 sentinel cache entry 写 Redis 失败累计次数。
// ops 监控面板可以按"持续上升斜率"做告警阈值。
func GatewayUserPlatformQuotaIncrStats() (mainPathErr, legacyPathErr, sentinelSetErr int64) {
	return userPlatformQuotaDBIncrErrorTotal.Load(),
		userPlatformQuotaDBIncrLegacyErrorTotal.Load(),
		userPlatformQuotaSentinelSetCacheErrorTotal.Load()
}

// GatewayUserPlatformQuotaFlusherStats 暴露 flusher 运行指标供 ops/health 面板查询。
func GatewayUserPlatformQuotaFlusherStats(f *UserPlatformQuotaUsageFlusher) map[string]int64 {
	if f == nil || f.metrics == nil {
		return nil
	}
	m := f.metrics
	return map[string]int64{
		"flush_success":        m.FlushSuccessTotal.Load(),
		"flush_error":          m.FlushErrorTotal.Load(),
		"flush_batch_size":     m.FlushBatchSizeTotal.Load(),
		"flush_latency_ms_max": m.FlushLatencyMsMax.Load(),
		"dirty_readd":          m.DirtyReaddTotal.Load(),
		"dirty_lost":           m.DirtyLostTotal.Load(),
		"flush_fk_violation":   m.FlushFKViolationTotal.Load(),
	}
}

func openAIStreamEventIsTerminal(data string) bool {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return false
	}
	if trimmed == "[DONE]" {
		return true
	}
	return openAIStreamEventTypeIsTerminal(gjson.Get(trimmed, "type").String())
}

// openAIStreamEventIsTerminalWithType 复用已提取的 type，避免 SSE 热路径重复扫描 JSON。
func openAIStreamEventIsTerminalWithType(data, eventType string) bool {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return false
	}
	if trimmed == "[DONE]" {
		return true
	}
	return openAIStreamEventTypeIsTerminal(eventType)
}

func openAIStreamEventTypeIsTerminal(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled", "error":
		return true
	default:
		return false
	}
}

func anthropicStreamEventIsTerminal(eventName, data string) bool {
	if strings.EqualFold(strings.TrimSpace(eventName), "message_stop") {
		return true
	}
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return false
	}
	if trimmed == "[DONE]" {
		return true
	}
	return gjson.Get(trimmed, "type").String() == "message_stop"
}

// anthropicStreamDataIsPing reports whether an Anthropic SSE data payload is a
// ping event, which only keeps the connection alive and carries no output.
func anthropicStreamDataIsPing(data string) bool {
	return gjson.Get(data, "type").String() == "ping"
}

func cloneStringSlice(src []string) []string {
	if len(src) == 0 {
		return nil
	}
	dst := make([]string, len(src))
	copy(dst, src)
	return dst
}

// IsForceCacheBilling 检查是否启用强制缓存计费
func IsForceCacheBilling(ctx context.Context) bool {
	v, _ := ctx.Value(ForceCacheBillingContextKey).(bool)
	return v
}

// WithForceCacheBilling 返回带有强制缓存计费标记的上下文
func WithForceCacheBilling(ctx context.Context) context.Context {
	return context.WithValue(ctx, ForceCacheBillingContextKey, true)
}

func (s *GatewayService) debugModelRoutingEnabled() bool {
	if s == nil {
		return false
	}
	return s.debugModelRouting.Load()
}

func (s *GatewayService) debugClaudeMimicEnabled() bool {
	if s == nil {
		return false
	}
	return s.debugClaudeMimic.Load()
}

func parseDebugEnvBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func shortSessionHash(sessionHash string) string {
	if sessionHash == "" {
		return ""
	}
	if len(sessionHash) <= 8 {
		return sessionHash
	}
	return sessionHash[:8]
}

func redactAuthHeaderValue(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	// Keep scheme for debugging, redact secret.
	if strings.HasPrefix(strings.ToLower(v), "bearer ") {
		return "Bearer [redacted]"
	}
	return "[redacted]"
}

func safeHeaderValueForLog(key string, v string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	switch key {
	case "authorization", "x-api-key":
		return redactAuthHeaderValue(v)
	default:
		return strings.TrimSpace(v)
	}
}

func extractSystemPreviewFromBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	sys := gjson.GetBytes(body, "system")
	if !sys.Exists() {
		return ""
	}

	switch {
	case sys.IsArray():
		var preview string
		sys.ForEach(func(_, item gjson.Result) bool {
			if !item.IsObject() {
				return true
			}
			if strings.EqualFold(item.Get("type").String(), "text") {
				if t := item.Get("text").String(); strings.TrimSpace(t) != "" {
					preview = t
					return false
				}
			}
			return true
		})
		return preview
	case sys.Type == gjson.String:
		return sys.String()
	default:
		return ""
	}
}

func buildClaudeMimicDebugLine(req *http.Request, body []byte, account *Account, tokenType string, mimicClaudeCode bool) string {
	if req == nil {
		return ""
	}

	// Only log a minimal fingerprint to avoid leaking user content.
	interesting := []string{
		"user-agent",
		"x-app",
		"anthropic-dangerous-direct-browser-access",
		"anthropic-version",
		"anthropic-beta",
		"x-stainless-lang",
		"x-stainless-package-version",
		"x-stainless-os",
		"x-stainless-arch",
		"x-stainless-runtime",
		"x-stainless-runtime-version",
		"x-stainless-retry-count",
		"x-stainless-timeout",
		"authorization",
		"x-api-key",
		"content-type",
		"accept",
		"x-stainless-helper-method",
	}

	h := make([]string, 0, len(interesting))
	for _, k := range interesting {
		if v := getHeaderRaw(req.Header, k); v != "" {
			h = append(h, fmt.Sprintf("%s=%q", k, safeHeaderValueForLog(k, v)))
		}
	}

	metaUserID := strings.TrimSpace(gjson.GetBytes(body, "metadata.user_id").String())
	sysPreview := strings.TrimSpace(extractSystemPreviewFromBody(body))

	// Truncate preview to keep logs sane.
	if len(sysPreview) > 300 {
		sysPreview = sysPreview[:300] + "..."
	}
	sysPreview = strings.ReplaceAll(sysPreview, "\n", "\\n")
	sysPreview = strings.ReplaceAll(sysPreview, "\r", "\\r")

	aid := int64(0)
	aname := ""
	if account != nil {
		aid = account.ID
		aname = account.Name
	}

	return fmt.Sprintf(
		"url=%s account=%d(%s) tokenType=%s mimic=%t meta.user_id=%q system.preview=%q headers={%s}",
		req.URL.String(),
		aid,
		aname,
		tokenType,
		mimicClaudeCode,
		metaUserID,
		sysPreview,
		strings.Join(h, " "),
	)
}

// claudeMimicDebugLine defers building the diagnostics line until an error
// path actually needs it. The line is read only on Claude Code credential-scope
// errors, so building it eagerly cost every OAuth request a header walk, a
// system-prompt scan and several fmt.Sprintf calls for nothing.
type claudeMimicDebugLine struct {
	once            sync.Once
	req             *http.Request
	body            []byte
	account         *Account
	tokenType       string
	mimicClaudeCode bool
	line            string
}

func newClaudeMimicDebugLine(req *http.Request, body []byte, account *Account, tokenType string, mimicClaudeCode bool) *claudeMimicDebugLine {
	return &claudeMimicDebugLine{
		req:             req,
		body:            body,
		account:         account,
		tokenType:       tokenType,
		mimicClaudeCode: mimicClaudeCode,
	}
}

func (l *claudeMimicDebugLine) String() string {
	if l == nil {
		return ""
	}
	l.once.Do(func() {
		l.line = buildClaudeMimicDebugLine(l.req, l.body, l.account, l.tokenType, l.mimicClaudeCode)
		// Drop references so the request/body are not retained after use.
		l.req, l.body, l.account = nil, nil, nil
	})
	return l.line
}

// claudeMimicDebugLineFromContext returns the stored diagnostics line, building
// it on first use. It also accepts a plain string for compatibility.
func claudeMimicDebugLineFromContext(c interface {
	Get(string) (any, bool)
}) string {
	if c == nil {
		return ""
	}
	v, ok := c.Get(claudeMimicDebugInfoKey)
	if !ok {
		return ""
	}
	switch line := v.(type) {
	case *claudeMimicDebugLine:
		return line.String()
	case string:
		return line
	default:
		return ""
	}
}

func logClaudeMimicDebug(req *http.Request, body []byte, account *Account, tokenType string, mimicClaudeCode bool) {
	line := buildClaudeMimicDebugLine(req, body, account, tokenType, mimicClaudeCode)
	if line == "" {
		return
	}
	logger.LegacyPrintf("service.gateway", "[ClaudeMimicDebug] %s", line)
}

func isClaudeCodeCredentialScopeError(msg string) bool {
	m := strings.ToLower(strings.TrimSpace(msg))
	if m == "" {
		return false
	}
	return strings.Contains(m, "only authorized for use with claude code") &&
		strings.Contains(m, "cannot be used for other api requests")
}

var (
	claudeCliUserAgentRe = regexp.MustCompile(`(?i)^claude-cli/\d+\.\d+\.\d+`)

	// claudeCodePromptPrefixes 用于检测 Claude Code 系统提示词的前缀列表
	// 支持多种变体：标准版、Agent SDK 版、Explore Agent 版、Compact 版等
	// 注意：前缀之间不应存在包含关系，否则会导致冗余匹配
	claudeCodePromptPrefixes = []string{
		"You are Claude Code, Anthropic's official CLI for Claude",             // 标准版 & Agent SDK 版（含 running within...）
		"You are a Claude agent, built on Anthropic's Claude Agent SDK",        // Agent SDK 变体
		"You are a file search specialist for Claude Code",                     // Explore Agent 版
		"You are a helpful AI assistant tasked with summarizing conversations", // Compact 版
	}
)

// ErrNoAvailableAccounts 表示没有可用的账号
var ErrNoAvailableAccounts = errors.New("no available accounts")

// ErrChannelModelRestricted 表示请求模型被渠道限制模型配置（restrict_models）拒绝。
// 通过 channelModelRestrictedError 同时包装 ErrNoAvailableAccounts 与 ErrChannelModelRestricted，
// 既保持既有 errors.Is(err, ErrNoAvailableAccounts) 兼容性，又允许 handler 精确返回 404 model_not_found。
var ErrChannelModelRestricted = errors.New("channel pricing restriction")

type channelModelRestrictedError struct {
	model string
}

func (e *channelModelRestrictedError) Error() string {
	return fmt.Sprintf("%s supporting model: %s (channel pricing restriction)", ErrNoAvailableAccounts.Error(), e.model)
}

func (e *channelModelRestrictedError) Unwrap() []error {
	return []error{ErrNoAvailableAccounts, ErrChannelModelRestricted}
}

func newChannelModelRestrictedError(requestedModel string) error {
	return &channelModelRestrictedError{model: requestedModel}
}

// ErrClaudeCodeOnly 表示分组仅允许 Claude Code 客户端访问
var ErrClaudeCodeOnly = errors.New("this group only allows Claude Code clients")

// allowedHeaders 白名单headers（参考CRS项目）
var allowedHeaders = map[string]bool{
	"accept":                                    true,
	"x-stainless-retry-count":                   true,
	"x-stainless-timeout":                       true,
	"x-stainless-lang":                          true,
	"x-stainless-package-version":               true,
	"x-stainless-os":                            true,
	"x-stainless-arch":                          true,
	"x-stainless-runtime":                       true,
	"x-stainless-runtime-version":               true,
	"x-stainless-helper-method":                 true,
	"anthropic-dangerous-direct-browser-access": true,
	"anthropic-version":                         true,
	"x-app":                                     true,
	"anthropic-beta":                            true,
	"accept-language":                           true,
	"sec-fetch-mode":                            true,
	"user-agent":                                true,
	"content-type":                              true,
	"accept-encoding":                           true,
	"x-claude-code-session-id":                  true,
	"x-client-request-id":                       true,
}

// ErrStickySessionNotFound is returned by GatewayCache.GetSessionAccountID
// when no binding exists for the session. It abstracts away the underlying
// cache implementation (e.g. redis.Nil), mirroring ErrRefreshTokenNotFound.
var ErrStickySessionNotFound = errors.New("sticky session not found")

// ErrReasoningContentNotFound is returned by GatewayCache.GetReasoningContent
// when no cached reasoning content exists for the reasoning item ID.
var ErrReasoningContentNotFound = errors.New("reasoning content not found")

// GatewayCache 定义网关服务的缓存操作接口。
// 提供粘性会话（Sticky Session）的存储、查询、刷新和删除功能。
//
// GatewayCache defines cache operations for gateway service.
// Provides sticky session storage, retrieval, refresh and deletion capabilities.
type GatewayCache interface {
	// GetSessionAccountID 获取粘性会话绑定的账号 ID；无绑定时返回
	// ErrStickySessionNotFound，使 service 层无需依赖具体缓存实现即可
	// 区分"未绑定"与真实读取失败。
	// Get the account ID bound to a sticky session. Returns
	// ErrStickySessionNotFound when no binding exists so service code can
	// distinguish a miss from a real read failure without importing the
	// cache driver.
	GetSessionAccountID(ctx context.Context, groupID int64, sessionHash string) (int64, error)
	// SetSessionAccountID 设置粘性会话与账号的绑定关系
	// Set the binding between sticky session and account
	SetSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64, ttl time.Duration) error
	// RefreshSessionTTL 刷新粘性会话的过期时间
	// Refresh the expiration time of a sticky session
	RefreshSessionTTL(ctx context.Context, groupID int64, sessionHash string, ttl time.Duration) error
	// DeleteSessionAccountID 删除粘性会话绑定，用于账号不可用时主动清理
	// Delete sticky session binding, used to proactively clean up when account becomes unavailable
	DeleteSessionAccountID(ctx context.Context, groupID int64, sessionHash string) error

	// Grok async video billing snapshot (create → status success).
	// SetGrokVideoPendingBilling stores create-time model/duration/resolution for status billing.
	SetGrokVideoPendingBilling(ctx context.Context, key string, payload []byte, ttl time.Duration) error
	// GetGrokVideoPendingBilling returns the create-time billing snapshot; miss → nil, nil.
	GetGrokVideoPendingBilling(ctx context.Context, key string) ([]byte, error)
	// ClaimGrokVideoBilled atomically marks a video request as billed (SetNX).
	// Returns true when this caller won the claim; false when already billed or claim unavailable.
	ClaimGrokVideoBilled(ctx context.Context, key string, ttl time.Duration) (bool, error)
	// ReleaseGrokVideoBilled clears a claim so a failed RecordUsage can retry billing.
	ReleaseGrokVideoBilled(ctx context.Context, key string) error

	// Reasoning content cache (Responses→Chat Completions 桥接）。
	// SetReasoningContent 按 reasoning item id 缓存 reasoning 全文，供后续请求
	// 在客户端不回传明文 summary 时回注 reasoning_content（DeepSeek thinking
	// mode 要求回传，否则 400）。
	SetReasoningContent(ctx context.Context, itemID string, content string, ttl time.Duration) error
	// GetReasoningContent 返回缓存的 reasoning 全文；未命中返回
	// ErrReasoningContentNotFound，使 service 层无需依赖具体缓存实现即可
	// 区分"未缓存"与真实读取失败。
	GetReasoningContent(ctx context.Context, itemID string) (string, error)
}

// GatewayStickySessionCompareCache is an optional GatewayCache capability. The
// production Redis cache compares and writes atomically; cache stubs do not
// need to implement it for ordinary gateway tests.
type GatewayStickySessionCompareCache interface {
	// CompareAndBindSessionAccountID writes accountID and returns true when the
	// key is missing, already holds accountID (only the TTL is refreshed) or
	// holds one of replaceableAccountIDs, i.e. a value this request may have
	// written itself. A key holding any other account was rebound by another
	// request: it is left alone and false is returned.
	CompareAndBindSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64, replaceableAccountIDs []int64, ttl time.Duration) (bool, error)
}

// GatewayStickySessionRollbackCache is an optional GatewayCache capability for
// atomically rolling back a tentative sticky binding written before forwarding.
type GatewayStickySessionRollbackCache interface {
	// CompareAndRollbackSessionAccountID checks whether the key still holds
	// expectedAccountID. When it matches, the key is deleted if restoreAccountID
	// <= 0, or restored to restoreAccountID preserving remaining TTL (falling
	// back to fallbackTTL when the key has no positive TTL). When the key holds
	// any other value, it is left untouched and false is returned.
	CompareAndRollbackSessionAccountID(ctx context.Context, groupID int64, sessionHash string, expectedAccountID int64, restoreAccountID int64, fallbackTTL time.Duration) (bool, error)
}

// derefGroupID safely dereferences *int64 to int64, returning 0 if nil
func derefGroupID(groupID *int64) int64 {
	if groupID == nil {
		return 0
	}
	return *groupID
}

func resolveUserGroupRateCacheTTL(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Gateway.UserGroupRateCacheTTLSeconds <= 0 {
		return defaultUserGroupRateCacheTTL
	}
	return time.Duration(cfg.Gateway.UserGroupRateCacheTTLSeconds) * time.Second
}

func resolveModelsListCacheTTL(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Gateway.ModelsListCacheTTLSeconds <= 0 {
		return defaultModelsListCacheTTL
	}
	return time.Duration(cfg.Gateway.ModelsListCacheTTLSeconds) * time.Second
}

// A group can switch between a concrete platform and composite routing.
// Keep the existing invalidation keys, but only reuse the same account scope.
type modelsListCacheEntry struct {
	models []string
	shared bool
}

func modelsListCacheKey(groupID *int64, platform string) string {
	return fmt.Sprintf("%d|%s", derefGroupID(groupID), strings.TrimSpace(platform))
}

func compositeModelOwnershipCacheKey(groupID int64, model string) string {
	return fmt.Sprintf("%s%d|%s", compositeModelOwnershipCachePrefix, groupID, strings.TrimSpace(model))
}

func prefetchedStickyGroupIDFromContext(ctx context.Context) (int64, bool) {
	return PrefetchedStickyGroupIDFromContext(ctx)
}

func prefetchedStickyAccountIDFromContext(ctx context.Context, groupID *int64) int64 {
	prefetchedGroupID, ok := prefetchedStickyGroupIDFromContext(ctx)
	if !ok || prefetchedGroupID != derefGroupID(groupID) {
		return 0
	}
	if accountID, ok := PrefetchedStickyAccountIDFromContext(ctx); ok && accountID > 0 {
		return accountID
	}
	return 0
}

// shouldClearStickySession 检查账号是否处于不可调度状态，需要清理粘性会话绑定。
// 委托 IsSchedulable() 判断账号级可调度性（状态、配额、过载、限流等），
// 额外检查模型级限流。
//
// shouldClearStickySession checks if an account is in an unschedulable state
// and the sticky session binding should be cleared.
// Delegates to IsSchedulable() for account-level checks, plus model-level rate limiting.
func shouldClearStickySession(account *Account, requestedModel string) bool {
	if account == nil {
		return false
	}
	if !account.IsSchedulable() {
		return true
	}
	if remaining := account.GetRateLimitRemainingTimeWithContext(context.Background(), requestedModel); remaining > 0 {
		return true
	}
	return false
}

type AccountWaitPlan struct {
	AccountID      int64
	MaxConcurrency int
	Timeout        time.Duration
	MaxWaiting     int
}

type AccountSelectionResult struct {
	Account     *Account
	Acquired    bool
	ReleaseFunc func()
	WaitPlan    *AccountWaitPlan // nil means no wait allowed
	// stickySessionHit 标记账号来自会话粘性绑定命中，供非高级调度路径回填决策标签。
	stickySessionHit bool
	// stickyInitialAccountID 记录选号入口在实际生效分组上观测到的既有粘性绑定账号 ID。
	stickyInitialAccountID int64
	// stickyInitialKnown 标记选号入口是否明确观测到了既有绑定状态（命中或确认不存在，非读取失败）。
	stickyInitialKnown bool
	// stickySessionCleared 标记本次选号因原绑定账号不可用而主动删除了既有粘性绑定。
	stickySessionCleared bool
	// stickySessionBound 标记本次选号在转发前向缓存写入了当前选中账号的临时粘性绑定。
	stickySessionBound bool
	// preserveStickyBinding 标记本次选号为临时溢出，调用方准入后不得覆写既有粘性绑定。
	preserveStickyBinding bool
	// profitGate 携带本次选号真实生效的利润门（无门为 nil）。门安装在调度栈的
	// 局部 ctx 上，handler 必须经 ContextWithSelectionProfitGate 重放后才能在
	// 调度栈之外做抢槽后终检与准入后粘性绑定。
	profitGate *openAIProfitControlGate
	// EffectiveGroup 与 SelectionCtx 携带 ClaudeCodeOnly 降级切换后实际生效的分组与选号上下文。
	EffectiveGroup *Group
	SelectionCtx   context.Context
}

// ProfitGateActive 报告本次选号是否处于利润门之下。
func (r *AccountSelectionResult) ProfitGateActive() bool {
	return r != nil && r.profitGate != nil
}

// PreserveStickyBinding 报告本次选号是否需要保留既有粘性绑定（临时溢出不得覆写）。
func (r *AccountSelectionResult) PreserveStickyBinding() bool {
	return r != nil && r.preserveStickyBinding
}

// StickyInitialAccountID 返回选号入口在实际生效分组上观测到的既有粘性绑定账号 ID。
func (r *AccountSelectionResult) StickyInitialAccountID() int64 {
	if r == nil {
		return 0
	}
	return r.stickyInitialAccountID
}

// StickyInitialKnown 报告选号入口是否明确观测到了既有绑定状态（非缓存读取错误）。
func (r *AccountSelectionResult) StickyInitialKnown() bool {
	return r != nil && r.stickyInitialKnown
}

// StickySessionCleared 报告本次选号是否因既有绑定账号不可用而主动删除了粘性绑定。
func (r *AccountSelectionResult) StickySessionCleared() bool {
	return r != nil && r.stickySessionCleared
}

// StickySessionBound 报告本次选号是否在转发前向缓存写入了临时粘性绑定。
func (r *AccountSelectionResult) StickySessionBound() bool {
	return r != nil && r.stickySessionBound
}

// ClaudeUsage 表示Claude API返回的usage信息
type ClaudeUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreation5mTokens    int // 5分钟缓存创建token（来自嵌套 cache_creation 对象）
	CacheCreation1hTokens    int // 1小时缓存创建token（来自嵌套 cache_creation 对象）
	ImageOutputTokens        int `json:"image_output_tokens,omitempty"`

	// thinkingTokens 是 usage.output_tokens_details.thinking_tokens（output_tokens 的子集，不另计费），
	// 只用于转 OpenAI 格式时输出 reasoning_tokens；上游给了才算数（0 也算）。
	thinkingTokens        int
	thinkingTokensPresent bool

	cacheCreationInputTokensPresent     bool
	cacheCreationInputTokensFromDetails bool
	promptTotalTokens                   int
	promptTotalPresent                  bool
}

// ForwardResult 转发结果
type AudioUsage struct {
	Mode            string  // realtime | tts | stt
	DurationOrUnits float64 // minutes / million-chars / hours
}

type ForwardResult struct {
	RequestID string
	// UpstreamHeaders 是直接上游的响应头，用于按账户配置解析上游请求标识。
	UpstreamHeaders http.Header
	Usage           ClaudeUsage
	Model           string
	// UpstreamModel is the actual upstream model after mapping.
	// Prefer empty when it is identical to Model; persistence normalizes equal values away as no-op mappings.
	UpstreamModel string
	// UpstreamResponseModel is captured from the raw successful upstream
	// response before any client-facing rewrite or protocol conversion.
	UpstreamResponseModel         string
	UpstreamResponseModelConflict bool
	// UpstreamResponseServiceTier is the tier the upstream reports having used
	// (Anthropic usage.speed: "fast" / "standard"); "" when not declared.
	UpstreamResponseServiceTier string
	Stream                      bool
	Duration                    time.Duration
	FirstTokenMs                *int // 首字时间（流式请求）
	ClientDisconnect            bool // 客户端是否在流式传输过程中断开
	ReasoningEffort             *string
	// RequestedReasoningEffort is the client-requested effort before mapping.
	RequestedReasoningEffort *string
	// ServiceTier records the tier requested by the client. OpenAI uses
	// service_tier; Anthropic speed=fast is normalized to "fast". Usage recording
	// lowers it to UpstreamResponseServiceTier when the upstream reports a
	// cheaper tier (see ResolveBillingServiceTier).
	ServiceTier *string

	// 图片生成计费字段（图片生成模型使用）
	ImageCount int // 生成的图片数量
	// Gemini 的 ImageCount 可来自模型名兜底，只有实际返回图片时才检查用量明细。
	geminiImageOutputObserved bool
	// ImageEndpoint 标记请求来自专用图片端点（/v1/images/*、图片模型端点）。
	// 分组 image_count_billing 开关只对这类请求生效，混合的 Responses/Chat/WS
	// 请求带图片工具时仍按 token 计费。
	ImageEndpoint      bool
	ImageSize          string // 最终计费尺寸 "1K", "2K", "4K"
	ImageInputSize     string // 请求中的原始图片尺寸
	ImageOutputSize    string // 上游响应中的图片尺寸
	ImageOutputSizes   []string
	ImageSizeSource    string
	ImageSizeBreakdown map[string]int
	SearchCount        int
	AudioUsage         *AudioUsage
	// Distinct Google Search grounding queries returned by a native Gemini response.
	geminiGroundingQueryCount int
	// CacheStorageTokenHours 显式上下文缓存的存储量（缓存 token 数 × 存储小时数），按计费模型的
	// 存储单价折算为费用后叠加在 token 费用之上。
	CacheStorageTokenHours float64
	// UpstreamPriceMultiplier 是上游按实际请求端点计价相对计费模型价格的倍数（见 VertexUpstreamPriceMultiplier），
	// 只作用于 token 费用；0 按 1 处理。
	UpstreamPriceMultiplier float64
}

// upstreamPriceFactor 返回 UpstreamPriceMultiplier，未设置时为 1。
func (r *ForwardResult) upstreamPriceFactor() float64 {
	if r == nil || r.UpstreamPriceMultiplier <= 0 {
		return 1
	}
	return r.UpstreamPriceMultiplier
}

// GatewayFailureStage identifies which request stage failed. The zero value is
// intentionally treated as inference so existing UpstreamFailoverError callers
// retain their current behavior.
type GatewayFailureStage string

const (
	GatewayFailureStageInference            GatewayFailureStage = "inference"
	GatewayFailureStageAccountAuth          GatewayFailureStage = "account_auth"
	GatewayFailureStageRequestCompatibility GatewayFailureStage = "request_compatibility"
)

// GatewayFailureScope identifies whether selecting another account can help.
type GatewayFailureScope string

const (
	GatewayFailureScopeAccount  GatewayFailureScope = "account"
	GatewayFailureScopeProvider GatewayFailureScope = "provider"
	GatewayFailureScopeRequest  GatewayFailureScope = "request"
)

// NextAccountAction is tri-state for backwards compatibility. The zero value
// means legacy retry behavior; only NextAccountStop explicitly short-circuits.
type NextAccountAction uint8

const (
	NextAccountLegacyRetry NextAccountAction = iota
	NextAccountRetry
	NextAccountStop
)

type GatewayFailureReason string

// UpstreamFailoverError indicates an upstream or credential error that may
// trigger account failover. Additive metadata keeps existing composite literals
// source-compatible and preserves their legacy retry-next-account behavior.
type UpstreamFailoverError struct {
	StatusCode               int
	ResponseBody             []byte        // 上游响应体，用于错误透传规则匹配
	ResponseHeaders          http.Header   // 上游响应头，用于透传 cf-ray/cf-mitigated/content-type 等诊断信息
	ForceCacheBilling        bool          // Antigravity 粘性会话切换时设为 true
	RetryableOnSameAccount   bool          // 临时性错误（如 Google 间歇性 400、空响应），应在同一账号上重试 N 次再切换
	SameAccountRetryDelay    time.Duration // 同账号重试的最小间隔；零值使用 handler 默认值
	UpstreamRetryAfter       time.Duration // 上游原始 Retry-After 建议时长（未截断），用于决策与可观测日志
	SameAccountRetryDeadline time.Time     // 同账号重试截止时间；零值表示仅受 retryLimit 限制
	SameAccountRetryMax      int           // 可选的错误级同账号重试上限，低于 handler 默认预算时优先采用
	RequestScopedTransient   bool          // 故障因素与账号无关（如上游按客户端身份/模型容量降载）：可同账号重试，但不得据此对账号做临时封禁
	SafeToFailoverAfterWrite bool          // 仅写出 SSE 注释等非语义字节时，仍可在同一客户端流中切换账号
	BoundUpstreamPassthrough bool          // 绑定显式缓存的请求在上游网关账号上收到的 429 / 5xx：反映持有缓存的上游账号状态，原样回写不走错误映射
	Stage                    GatewayFailureStage
	Scope                    GatewayFailureScope
	Reason                   GatewayFailureReason
	NextAccountAction        NextAccountAction
	ClientStatusCode         int
	ClientMessage            string
	StreamFailedFrame        *OpenAIStreamFailedFrame // 触发本次 failover 的流内 failed/error 帧；耗尽时用于错误透传规则匹配
	// ConnectionResetBeforeOutput marks a connection reset/EOF observed after the
	// upstream connection was established and before any byte reached the client.
	// The request body is replayable, so it may be retried once on the same
	// account over a fresh connection; the reset is not an account failure and
	// must not trigger sticky-session escape or a schedule-result failure.
	ConnectionResetBeforeOutput bool
	// StreamReadErrorCode is the stable client code for an upstream stream that
	// broke before any output. ClientMessage holds the matching sanitized text.
	StreamReadErrorCode string
	// streamUsageLimitReached 标记流内 usage_limit_reached：账号未消耗同账号重试窗口
	// 就直接切换，因此换号只受常规切换上限约束，不受 OAuth 429 的账号数上限约束。
	streamUsageLimitReached bool
}

func (e *UpstreamFailoverError) Error() string {
	if e != nil && e.Stage == GatewayFailureStageAccountAuth {
		return fmt.Sprintf("credential failure: %s (failover)", e.Reason)
	}
	if e != nil && e.Stage == GatewayFailureStageRequestCompatibility {
		return fmt.Sprintf("request compatibility failure: %s (failover)", e.Reason)
	}
	return fmt.Sprintf("upstream error: %d (failover)", e.StatusCode)
}

func (e *UpstreamFailoverError) ShouldRetryNextAccount() bool {
	return e != nil && e.NextAccountAction != NextAccountStop
}

func (e *UpstreamFailoverError) IsCredentialFailure() bool {
	return e != nil && e.Stage == GatewayFailureStageAccountAuth
}

// ShouldReportAccountScheduleFailure prevents provider- and request-scoped
// credential failures and local request incompatibility from being misattributed
// to account health. Legacy and inference failures retain their existing behavior.
func (e *UpstreamFailoverError) ShouldReportAccountScheduleFailure() bool {
	if e == nil || e.Stage == GatewayFailureStageRequestCompatibility {
		return false
	}
	return !e.IsCredentialFailure() || e.Scope == GatewayFailureScopeAccount
}

// sseStreamErrorEventError 表示上游 SSE 流体内出现 event:error 帧。
// RawData 是该事件 data: 行的原始 JSON 字符串
// （Anthropic 标准结构 {"type":"error","error":{"type":"...","message":"..."}}）。
// Error() 保持原字符串以兼容现有日志/检索；调用方应通过 errors.As
// 提取 RawData 并构造 UpstreamFailoverError.ResponseBody。
type sseStreamErrorEventError struct {
	RawData       string
	ObservedUsage *ClaudeUsage
}

func (e *sseStreamErrorEventError) Error() string { return "have error in stream" }

// TempUnscheduleRetryableError 对 RetryableOnSameAccount 类型的 failover 错误触发临时封禁。
// 由 handler 层在同账号重试全部用尽、切换账号时调用。
func (s *GatewayService) TempUnscheduleRetryableError(ctx context.Context, accountID int64, failoverErr *UpstreamFailoverError) {
	if failoverErr == nil || !failoverErr.RetryableOnSameAccount {
		return
	}
	// 请求级瞬时故障与账号健康无关：封禁只会把与故障无关的账号一并摘掉，
	// 而故障因素（客户端身份、模型容量）在下一个账号上完全相同。
	if failoverErr.RequestScopedTransient {
		return
	}
	// 根据状态码选择封禁策略
	switch failoverErr.StatusCode {
	case http.StatusBadRequest:
		tempUnscheduleGoogleConfigError(ctx, s.accountRepo, accountID, "[handler]")
	case http.StatusBadGateway:
		tempUnscheduleEmptyResponse(ctx, s.accountRepo, accountID, "[handler]")
	}
}

// GatewayService handles API gateway operations
type GatewayService struct {
	accountRepo           AccountRepository
	groupRepo             GroupRepository
	usageLogRepo          UsageLogRepository
	usageBillingRepo      UsageBillingRepository
	userRepo              UserRepository
	userSubRepo           UserSubscriptionRepository
	userGroupRateRepo     UserGroupRateRepository
	cache                 GatewayCache
	digestStore           *DigestSessionStore
	cfg                   *config.Config
	schedulerSnapshot     *SchedulerSnapshotService
	billingService        *BillingService
	rateLimitService      *RateLimitService
	billingCacheService   *BillingCacheService
	identityService       *IdentityService
	httpUpstream          HTTPUpstream
	deferredService       *DeferredService
	concurrencyService    *ConcurrencyService
	claudeTokenProvider   *ClaudeTokenProvider
	sessionLimitCache     SessionLimitCache // 会话数量限制缓存（仅 Anthropic OAuth/SetupToken）
	rpmCache              RPMCache          // RPM 计数缓存（仅 Anthropic OAuth/SetupToken）
	userGroupRateResolver *userGroupRateResolver
	userGroupRateCache    *gocache.Cache
	userGroupRateSF       singleflight.Group
	modelsListCache       *gocache.Cache
	modelsListCacheTTL    time.Duration

	modelAvailabilityDiagCache modelAvailabilityDiagnosisCache

	settingService        *SettingService
	responseHeaderFilter  *responseheaders.CompiledHeaderFilter
	debugModelRouting     atomic.Bool
	debugClaudeMimic      atomic.Bool
	channelService        *ChannelService
	resolver              *ModelPricingResolver
	compositeResolver     *CompositeRouteResolver
	debugGatewayBodyFile  atomic.Pointer[os.File] // non-nil when SUB2API_DEBUG_GATEWAY_BODY is set
	tlsFPProfileService   *TLSFingerprintProfileService
	balanceNotifyService  *BalanceNotifyService
	userPlatformQuotaRepo UserPlatformQuotaRepository
}

// NewGatewayService creates a new GatewayService
func NewGatewayService(
	accountRepo AccountRepository,
	groupRepo GroupRepository,
	usageLogRepo UsageLogRepository,
	usageBillingRepo UsageBillingRepository,
	userRepo UserRepository,
	userSubRepo UserSubscriptionRepository,
	userGroupRateRepo UserGroupRateRepository,
	cache GatewayCache,
	cfg *config.Config,
	schedulerSnapshot *SchedulerSnapshotService,
	concurrencyService *ConcurrencyService,
	billingService *BillingService,
	rateLimitService *RateLimitService,
	billingCacheService *BillingCacheService,
	identityService *IdentityService,
	httpUpstream HTTPUpstream,
	deferredService *DeferredService,
	claudeTokenProvider *ClaudeTokenProvider,
	sessionLimitCache SessionLimitCache,
	rpmCache RPMCache,
	digestStore *DigestSessionStore,
	settingService *SettingService,
	tlsFPProfileService *TLSFingerprintProfileService,
	channelService *ChannelService,
	resolver *ModelPricingResolver,
	compositeResolver *CompositeRouteResolver,
	balanceNotifyService *BalanceNotifyService,
	userPlatformQuotaRepo UserPlatformQuotaRepository,
) *GatewayService {
	userGroupRateTTL := resolveUserGroupRateCacheTTL(cfg)
	modelsListTTL := resolveModelsListCacheTTL(cfg)

	svc := &GatewayService{
		accountRepo:           accountRepo,
		groupRepo:             groupRepo,
		usageLogRepo:          usageLogRepo,
		usageBillingRepo:      usageBillingRepo,
		userRepo:              userRepo,
		userSubRepo:           userSubRepo,
		userGroupRateRepo:     userGroupRateRepo,
		cache:                 cache,
		digestStore:           digestStore,
		cfg:                   cfg,
		schedulerSnapshot:     schedulerSnapshot,
		concurrencyService:    concurrencyService,
		billingService:        billingService,
		rateLimitService:      rateLimitService,
		billingCacheService:   billingCacheService,
		identityService:       identityService,
		httpUpstream:          httpUpstream,
		deferredService:       deferredService,
		claudeTokenProvider:   claudeTokenProvider,
		sessionLimitCache:     sessionLimitCache,
		rpmCache:              rpmCache,
		userGroupRateCache:    gocache.New(userGroupRateTTL, time.Minute),
		settingService:        settingService,
		modelsListCache:       gocache.New(modelsListTTL, time.Minute),
		modelsListCacheTTL:    modelsListTTL,
		responseHeaderFilter:  compileResponseHeaderFilter(cfg),
		tlsFPProfileService:   tlsFPProfileService,
		channelService:        channelService,
		resolver:              resolver,
		compositeResolver:     compositeResolver,
		balanceNotifyService:  balanceNotifyService,
		userPlatformQuotaRepo: userPlatformQuotaRepo,
	}
	if compositeResolver != nil {
		compositeResolver.SetModelOwnershipResolver(svc.resolveCompositeModelOwnership)
	}
	svc.userGroupRateResolver = newUserGroupRateResolver(
		userGroupRateRepo,
		svc.userGroupRateCache,
		userGroupRateTTL,
		&svc.userGroupRateSF,
		"service.gateway",
	)
	svc.debugModelRouting.Store(parseDebugEnvBool(os.Getenv("SUB2API_DEBUG_MODEL_ROUTING")))
	svc.debugClaudeMimic.Store(parseDebugEnvBool(os.Getenv("SUB2API_DEBUG_CLAUDE_MIMIC")))
	if path := strings.TrimSpace(os.Getenv(debugGatewayBodyEnv)); path != "" {
		svc.initDebugGatewayBodyFile(path)
	}
	return svc
}

// GenerateSessionHash 从预解析请求计算粘性会话 hash
func (s *GatewayService) GenerateSessionHash(parsed *ParsedRequest) string {
	if parsed == nil {
		return ""
	}

	// 1. 最高优先级：从 metadata.user_id 提取 session_xxx
	if parsed.MetadataUserID != "" {
		uid := ParseMetadataUserID(parsed.MetadataUserID)
		if uid != nil && uid.SessionID != "" {
			slog.Info("sticky.hash_source",
				"source", "metadata_user_id",
				"session_id", uid.SessionID,
				"device_id", uid.DeviceID,
				"is_new_format", uid.IsNewFormat,
			)
			return uid.SessionID
		}
		slog.Info("sticky.hash_metadata_parse_failed",
			"metadata_user_id", parsed.MetadataUserID,
			"parsed_nil", uid == nil,
		)
	}

	// 2. 提取带 cache_control: {type: "ephemeral"} 的内容。messages 里第一个断点不在开头的 system/developer
	// 消息上（即落在首条非 system/developer 消息或其后）时跳过本步：这类断点随轮次后移，按它取 key 会让同一对话换号。
	cacheableContent := s.extractCacheableContent(parsed)
	if cacheableContent != "" {
		hash := s.hashContent(cacheableContent)
		slog.Info("sticky.hash_source",
			"source", "cacheable_content",
			"hash", hash,
		)
		return hash
	}

	// 3. 最后 fallback: session上下文 + system + 开头的 system/developer 消息 + 首条其他消息，同一对话各轮的锚点相同。
	// Anthropic 的顶层 system 常带逐轮变化的文本（时间等），不进锚点。
	var combined strings.Builder
	// 混入请求上下文区分因子，避免不同用户相同消息产生相同 hash
	if parsed.SessionContext != nil {
		_, _ = combined.WriteString(parsed.SessionContext.ClientIP)
		_, _ = combined.WriteString(":")
		_, _ = combined.WriteString(NormalizeSessionUserAgent(parsed.SessionContext.UserAgent))
		_, _ = combined.WriteString(":")
		_, _ = combined.WriteString(strconv.FormatInt(parsed.SessionContext.APIKeyID, 10))
		_, _ = combined.WriteString("|")
	}
	if parsed.protocol != domain.PlatformAnthropic {
		if systemText := extractTextFromSystemRaw(parsed.SystemRaw()); systemText != "" {
			_, _ = combined.WriteString(systemText)
		}
	}
	contentStart := combined.Len()
	appendFirstMessageTextFromRaw(&combined, parsed.MessagesRaw())
	if combined.Len() == contentStart {
		appendResponsesSessionAnchorFromRaw(&combined, parsed.InputRaw())
	}
	if combined.Len() > 0 {
		hash := s.hashContent(combined.String())
		slog.Info("sticky.hash_source",
			"source", "message_content_fallback",
			"hash", hash,
			"content_len", combined.Len(),
		)
		return hash
	}

	return ""
}

// BindStickySession sets session -> account binding with standard TTL.
func (s *GatewayService) BindStickySession(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	if sessionHash == "" || accountID <= 0 || s.cache == nil {
		return nil
	}
	return s.cache.SetSessionAccountID(ctx, derefGroupID(groupID), sessionHash, accountID, stickySessionTTL)
}

// BindStickySessionUnlessRebound writes the terminal session -> account binding
// unless another request rebound the key while this one was forwarding. The
// write only covers values this request may have written itself: a missing key,
// accountID (only the TTL is refreshed) and the accounts it failed over from.
// Any other value belongs to another request and survives. Caches without the
// compare capability fall back to the unconditional write.
func (s *GatewayService) BindStickySessionUnlessRebound(ctx context.Context, groupID *int64, sessionHash string, accountID int64, replaceableAccountIDs []int64) error {
	if sessionHash == "" || accountID <= 0 || s.cache == nil {
		return nil
	}
	if cache, ok := s.cache.(GatewayStickySessionCompareCache); ok {
		_, err := cache.CompareAndBindSessionAccountID(ctx, derefGroupID(groupID), sessionHash, accountID, replaceableAccountIDs, stickySessionTTL)
		return err
	}
	return s.BindStickySession(ctx, groupID, sessionHash, accountID)
}

type stickySelectionTrackerKey struct{}

type stickySelectionTracker struct {
	initialAccountID int64
	initialKnown     bool
	cleared          bool
	bound            bool
}

func withStickySelectionTracker(ctx context.Context) (context.Context, *stickySelectionTracker) {
	tracker := &stickySelectionTracker{}
	return context.WithValue(ctx, stickySelectionTrackerKey{}, tracker), tracker
}

func stickySelectionTrackerFromContext(ctx context.Context) *stickySelectionTracker {
	if ctx == nil {
		return nil
	}
	tracker, _ := ctx.Value(stickySelectionTrackerKey{}).(*stickySelectionTracker)
	return tracker
}

func markStickySelectionCleared(ctx context.Context) {
	if tracker := stickySelectionTrackerFromContext(ctx); tracker != nil {
		tracker.cleared = true
	}
}

func markStickySelectionBound(ctx context.Context) {
	if tracker := stickySelectionTrackerFromContext(ctx); tracker != nil {
		tracker.bound = true
	}
}

// bindGatewayStickySessionDuringSelection preserves the normal eager sticky
// behavior unless a profit gate is installed. Profit-controlled requests bind
// only after the terminal post-slot check, otherwise a rejected candidate could
// overwrite a healthy pre-existing sticky binding.
func (s *GatewayService) bindGatewayStickySessionDuringSelection(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	if gatewayProfitControlGateActive(ctx) {
		return nil
	}
	if sessionHash == "" || accountID <= 0 || s.cache == nil {
		return nil
	}
	err := s.BindStickySession(ctx, groupID, sessionHash, accountID)
	if err == nil {
		markStickySelectionBound(ctx)
	}
	return err
}

// RollbackTentativeStickySession reverts a tentative sticky binding written
// before forwarding when the request fails without serving the session. Only a
// key still pointing to expectedAccountID is modified; a binding written by a
// concurrent request survives untouched. When restoreAccountID > 0, the key is
// restored to restoreAccountID; otherwise it is deleted.
func (s *GatewayService) RollbackTentativeStickySession(ctx context.Context, groupID *int64, sessionHash string, expectedAccountID int64, restoreAccountID int64) error {
	if sessionHash == "" || expectedAccountID <= 0 || s.cache == nil {
		return nil
	}
	if expectedAccountID == restoreAccountID {
		return nil
	}
	gid := derefGroupID(groupID)
	if cache, ok := s.cache.(GatewayStickySessionRollbackCache); ok {
		_, err := cache.CompareAndRollbackSessionAccountID(ctx, gid, sessionHash, expectedAccountID, restoreAccountID, stickySessionTTL)
		return err
	}
	current, err := s.cache.GetSessionAccountID(ctx, gid, sessionHash)
	if err != nil || current != expectedAccountID {
		return nil
	}
	if restoreAccountID > 0 {
		return s.cache.SetSessionAccountID(ctx, gid, sessionHash, restoreAccountID, stickySessionTTL)
	}
	return s.cache.DeleteSessionAccountID(ctx, gid, sessionHash)
}

// RefreshStickySessionIfBound refreshes the sticky session TTL when the session
// is still bound to accountID (or writes it when absent), without overwriting a
// concurrent rebinding to a different account.
func (s *GatewayService) RefreshStickySessionIfBound(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	return s.BindStickySessionUnlessRebound(ctx, groupID, sessionHash, accountID, nil)
}

// BindStickySessionAfterProfitAdmissionStatus records a terminally admitted
// account and reports whether this call wrote a binding to cache. Without a
// profit gate it writes unconditionally. With a gate it writes only when no
// binding currently exists (or already holds accountID) so a temporarily
// ineligible sticky account remains bound.
func (s *GatewayService) BindStickySessionAfterProfitAdmissionStatus(ctx context.Context, groupID *int64, sessionHash string, accountID int64) (bool, error) {
	if sessionHash == "" || accountID <= 0 || s.cache == nil {
		return false, nil
	}
	if !gatewayProfitControlGateActive(ctx) {
		err := s.BindStickySession(ctx, groupID, sessionHash, accountID)
		return err == nil, err
	}
	existingAccountID, err := s.cache.GetSessionAccountID(ctx, derefGroupID(groupID), sessionHash)
	if err != nil && !errors.Is(err, ErrStickySessionNotFound) {
		// 读失败时无法判断既有绑定，保守跳过而不是冒着覆盖健康绑定的风险写入。
		slog.Warn("profit_control_sticky_binding_read_failed", "group_id", derefGroupID(groupID), "account_id", accountID, "error", err)
		return false, nil
	}
	if existingAccountID > 0 && existingAccountID != accountID {
		return false, nil
	}
	err = s.BindStickySession(ctx, groupID, sessionHash, accountID)
	return err == nil, err
}

// BindStickySessionAfterProfitAdmission records a terminally admitted account.
func (s *GatewayService) BindStickySessionAfterProfitAdmission(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	_, err := s.BindStickySessionAfterProfitAdmissionStatus(ctx, groupID, sessionHash, accountID)
	return err
}

// ShouldClearStickyAccount reports whether account is currently unschedulable
// or model-rate-limited for requestedModel and should clear its sticky binding.
func (s *GatewayService) ShouldClearStickyAccount(account *Account, requestedModel string) bool {
	return shouldClearStickySession(account, requestedModel)
}

// GetCachedSessionAccountID retrieves the account ID bound to a sticky session.
// Returns 0 if no binding exists or on error.
func (s *GatewayService) GetCachedSessionAccountID(ctx context.Context, groupID *int64, sessionHash string) (int64, error) {
	if sessionHash == "" || s.cache == nil {
		return 0, nil
	}
	accountID, err := s.cache.GetSessionAccountID(ctx, derefGroupID(groupID), sessionHash)
	if err != nil {
		return 0, err
	}
	return accountID, nil
}

// FindGeminiSession 查找 Gemini 会话（基于内容摘要链的 Fallback 匹配）
// 返回最长匹配的会话信息（uuid, accountID）
func (s *GatewayService) FindGeminiSession(_ context.Context, groupID int64, prefixHash, digestChain string) (uuid string, accountID int64, matchedChain string, found bool) {
	if digestChain == "" || s.digestStore == nil {
		return "", 0, "", false
	}
	return s.digestStore.Find(groupID, prefixHash, digestChain)
}

// SaveGeminiSession 保存 Gemini 会话。oldDigestChain 为 Find 返回的 matchedChain，用于删旧 key。
func (s *GatewayService) SaveGeminiSession(_ context.Context, groupID int64, prefixHash, digestChain, uuid string, accountID int64, oldDigestChain string) error {
	if digestChain == "" || s.digestStore == nil {
		return nil
	}
	s.digestStore.Save(groupID, prefixHash, digestChain, uuid, accountID, oldDigestChain)
	return nil
}

// FindAnthropicSession 查找 Anthropic 会话（基于内容摘要链的 Fallback 匹配）
func (s *GatewayService) FindAnthropicSession(_ context.Context, groupID int64, prefixHash, digestChain string) (uuid string, accountID int64, matchedChain string, found bool) {
	if digestChain == "" || s.digestStore == nil {
		return "", 0, "", false
	}
	return s.digestStore.Find(groupID, prefixHash, digestChain)
}

// SaveAnthropicSession 保存 Anthropic 会话
func (s *GatewayService) SaveAnthropicSession(_ context.Context, groupID int64, prefixHash, digestChain, uuid string, accountID int64, oldDigestChain string) error {
	if digestChain == "" || s.digestStore == nil {
		return nil
	}
	s.digestStore.Save(groupID, prefixHash, digestChain, uuid, accountID, oldDigestChain)
	return nil
}

func (s *GatewayService) extractCacheableContent(parsed *ParsedRequest) string {
	if parsed == nil {
		return ""
	}

	systemText := extractCacheableTextFromSystemRaw(parsed.SystemRaw())
	messageText, skipMessages := extractCacheableTextFromMessagesRaw(parsed.MessagesRaw())
	if skipMessages {
		return ""
	}
	if messageText != "" {
		return messageText
	}
	return systemText
}

func parseRawJSONView(raw []byte) gjson.Result {
	if len(raw) == 0 {
		return gjson.Result{}
	}
	// 这里只做同步只读解析，避免 gjson.ParseBytes 为大 messages/contents 复制整段 raw。
	return gjson.Parse(*(*string)(unsafe.Pointer(&raw)))
}

func extractTextFromSystemRaw(raw []byte) string {
	system := parseRawJSONView(raw)
	switch system.Type {
	case gjson.String:
		return system.String()
	case gjson.JSON:
		if !system.IsArray() {
			return ""
		}
		var builder strings.Builder
		system.ForEach(func(_, part gjson.Result) bool {
			if text := part.Get("text").String(); text != "" {
				_, _ = builder.WriteString(text)
			}
			return true
		})
		return builder.String()
	}
	return ""
}

func extractTextFromContentRaw(content gjson.Result) string {
	switch content.Type {
	case gjson.String:
		return content.String()
	case gjson.JSON:
		if !content.IsArray() {
			return ""
		}
		var builder strings.Builder
		content.ForEach(func(_, part gjson.Result) bool {
			if part.Get("type").String() == "text" {
				if text := part.Get("text").String(); text != "" {
					_, _ = builder.WriteString(text)
				}
			}
			return true
		})
		return builder.String()
	}
	return ""
}

// appendFirstMessageTextFromRaw 写入开头的 system/developer 消息和第一条有文本的其他消息的文本；之后的 system/developer 消息是逐轮变化的通知，不写入。
// chat_completions 的 system 提示在 messages 里；只取 messages[0] 会让同一客户端的所有对话共用一个 key。
// 没有文本的消息（纯图片、content 为 null 的 tool_calls）不作锚点，否则这类对话会塌成同一个 key。
// 带 parts 的消息（Gemini contents）不在此列，文本照旧全部写入。
func appendFirstMessageTextFromRaw(builder *strings.Builder, raw []byte) {
	if builder == nil || len(raw) == 0 {
		return
	}
	messages := parseRawJSONView(raw)
	if !messages.IsArray() {
		return
	}
	leading := true
	messages.ForEach(func(_, msg gjson.Result) bool {
		if isInstructionMessageRole(msg.Get("role").String()) {
			if leading {
				_, _ = builder.WriteString(extractTextFromContentRaw(msg.Get("content")))
			}
			return true
		}
		leading = false
		if content := msg.Get("content"); content.Exists() {
			before := builder.Len()
			_, _ = builder.WriteString(extractTextFromContentRaw(content))
			return builder.Len() == before
		}
		parts := msg.Get("parts")
		if parts.IsArray() {
			parts.ForEach(func(_, part gjson.Result) bool {
				if text := part.Get("text").String(); text != "" {
					_, _ = builder.WriteString(text)
				}
				return true
			})
		}
		return true
	})
}

func isInstructionMessageRole(role string) bool {
	return role == "system" || role == "developer"
}

func appendResponsesSessionAnchorFromRaw(builder *strings.Builder, raw []byte) {
	if builder == nil || len(raw) == 0 {
		return
	}
	input := parseRawJSONView(raw)
	if input.Type == gjson.String {
		_, _ = builder.WriteString(input.String())
		return
	}
	if !input.IsArray() {
		return
	}

	input.ForEach(func(_, item gjson.Result) bool {
		if item.Type == gjson.String {
			_, _ = builder.WriteString(item.String())
			return false
		}

		switch item.Get("role").String() {
		case "system", "developer":
			appendResponsesContentText(builder, item.Get("content"))
		case "user":
			appendResponsesContentText(builder, item.Get("content"))
			return false
		default:
			if item.Get("type").String() == "input_text" {
				if text := item.Get("text").String(); text != "" {
					_, _ = builder.WriteString(text)
				}
				return false
			}
		}
		return true
	})
}

func appendResponsesContentText(builder *strings.Builder, content gjson.Result) {
	if builder == nil || !content.Exists() {
		return
	}
	if content.Type == gjson.String {
		_, _ = builder.WriteString(content.String())
		return
	}
	if !content.IsArray() {
		return
	}
	content.ForEach(func(_, part gjson.Result) bool {
		switch part.Get("type").String() {
		case "input_text", "text":
			if text := part.Get("text").String(); text != "" {
				_, _ = builder.WriteString(text)
			}
		}
		return true
	})
}

func extractCacheableTextFromSystemRaw(raw []byte) string {
	system := parseRawJSONView(raw)
	if !system.IsArray() {
		return ""
	}
	var builder strings.Builder
	system.ForEach(func(_, part gjson.Result) bool {
		if part.Get("cache_control.type").String() == "ephemeral" {
			if text := part.Get("text").String(); text != "" {
				_, _ = builder.WriteString(text)
			}
		}
		return true
	})
	return builder.String()
}

// extractCacheableTextFromMessagesRaw 返回第一条带 ephemeral 断点的消息的文本。
// notLeadingInstruction 表示该消息不是开头的 system/developer 消息，即它是首条非 system/developer 消息或排在其后：
// 这样的断点随轮次后移，不能作粘性 key。
func extractCacheableTextFromMessagesRaw(raw []byte) (text string, notLeadingInstruction bool) {
	messages := parseRawJSONView(raw)
	if !messages.IsArray() {
		return "", false
	}
	anchorSeen := false
	messages.ForEach(func(_, msg gjson.Result) bool {
		content := msg.Get("content")
		if content.IsArray() {
			found := false
			content.ForEach(func(_, part gjson.Result) bool {
				if part.Get("cache_control.type").String() == "ephemeral" {
					found = true
					return false
				}
				return true
			})
			if found {
				text = extractTextFromContentRaw(content)
				notLeadingInstruction = anchorSeen || !isInstructionMessageRole(msg.Get("role").String())
				return false
			}
		}
		if !isInstructionMessageRole(msg.Get("role").String()) {
			anchorSeen = true
		}
		return true
	})
	return text, notLeadingInstruction
}

func (s *GatewayService) hashContent(content string) string {
	h := xxhash.Sum64String(content)
	return strconv.FormatUint(h, 36)
}

// GetAccessToken 获取账号凭证
func (s *GatewayService) GetAccessToken(ctx context.Context, account *Account) (string, string, error) {
	switch account.Type {
	case AccountTypeOAuth, AccountTypeSetupToken:
		// Both oauth and setup-token use OAuth token flow
		return s.getOAuthToken(ctx, account)
	case AccountTypeAPIKey:
		apiKey := account.GetCredential("api_key")
		if apiKey == "" {
			return "", "", errors.New("api_key not found in credentials")
		}
		return apiKey, "apikey", nil
	case AccountTypeBedrock:
		return "", "bedrock", nil // Bedrock 使用 SigV4 签名或 API Key，由 forwardBedrock 处理
	case AccountTypeServiceAccount:
		if account.Platform != PlatformAnthropic {
			return "", "", fmt.Errorf("unsupported service account platform: %s", account.Platform)
		}
		if s.claudeTokenProvider == nil {
			return "", "", errors.New("claude token provider not configured")
		}
		accessToken, err := s.claudeTokenProvider.GetAccessToken(ctx, account)
		if err != nil {
			return "", "", err
		}
		return accessToken, "service_account", nil
	default:
		return "", "", fmt.Errorf("unsupported account type: %s", account.Type)
	}
}

func (s *GatewayService) getOAuthToken(ctx context.Context, account *Account) (string, string, error) {
	// 对于 Anthropic OAuth 账号，使用 ClaudeTokenProvider 获取缓存的 token
	if account.Platform == PlatformAnthropic && account.Type == AccountTypeOAuth && s.claudeTokenProvider != nil {
		accessToken, err := s.claudeTokenProvider.GetAccessToken(ctx, account)
		if err != nil {
			return "", "", err
		}
		return accessToken, "oauth", nil
	}

	// Grok OAuth: prefer access_token from credentials (background refresher keeps it warm).
	if account.Platform == PlatformGrok && account.Type == AccountTypeOAuth {
		accessToken := account.GetGrokAccessToken()
		if accessToken == "" {
			return "", "", errors.New("grok access_token not found in credentials")
		}
		return accessToken, "oauth", nil
	}

	// 其他情况（Gemini 有自己的 TokenProvider，setup-token 类型等）直接从账号读取
	accessToken := account.GetCredential("access_token")
	if accessToken == "" {
		return "", "", errors.New("access_token not found in credentials")
	}
	// Token刷新由后台 TokenRefreshService 处理，此处只返回当前token
	return accessToken, "oauth", nil
}

// DoGrokNativeResponsesJSON POSTs a non-streaming Responses body to the account's
// Grok upstream and returns the raw JSON body. Used by /v1/web_search.
// Gin-free: UA is always the pinned Grok CLI identity (resolveGrokUpstreamUserAgent ignores inbound).
func (s *GatewayService) DoGrokNativeResponsesJSON(ctx context.Context, account *Account, body []byte) ([]byte, error) {
	if s == nil || s.httpUpstream == nil {
		return nil, errors.New("http upstream not configured")
	}
	if account == nil {
		return nil, errors.New("account is required")
	}
	if !account.IsGrok() {
		return nil, errors.New("grok account required")
	}
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		// Credential/token failures should try the next Grok account in the pool.
		return nil, &UpstreamFailoverError{
			StatusCode: http.StatusUnauthorized,
			Reason:     GatewayFailureReason("grok_search_token"),
		}
	}
	targetURL, err := buildGrokResponsesURL(account, nil, s.settingService)
	if err != nil {
		return nil, err
	}
	if json.Valid(body) {
		if model := strings.TrimSpace(gjson.GetBytes(body, "model").String()); model == "" {
			if patched, patchErr := sjson.SetBytes(body, "model", xai.DefaultTextModel); patchErr == nil {
				body = patched
			}
		}
	}
	upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build grok responses request: %w", err)
	}
	upstreamReq.Header.Set("Authorization", "Bearer "+token)
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Accept", "application/json")
	upstreamReq.Header.Set("User-Agent", defaultGrokUpstreamUserAgent())
	applyGrokCLIHeaders(upstreamReq.Header)
	account.ApplyHeaderOverrides(upstreamReq.Context(), upstreamReq.Header)
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, &UpstreamFailoverError{StatusCode: http.StatusBadGateway, Reason: GatewayFailureReason("grok_search_transport")}
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if readErr != nil {
		return nil, &UpstreamFailoverError{
			StatusCode: http.StatusBadGateway,
			Reason:     GatewayFailureReason("grok_search_read"),
		}
	}
	if resp.StatusCode >= 400 {
		msg := string(respBytes)
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusPaymentRequired || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return nil, &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBytes}
		}
		return nil, fmt.Errorf("grok upstream %d: %s", resp.StatusCode, msg)
	}
	return respBytes, nil
}

// mixedListingAccountAllowed mirrors the mixed-scheduling rule in
// GeminiMessagesCompatService.listSchedulableAccountsOnce: a gemini group may be
// served by antigravity accounts, so model listing must consider them too.
func mixedListingAccountAllowed(groupPlatform string, account *Account) bool {
	return groupPlatform == PlatformGemini && account.IsMixedSchedulingEnabled()
}

// mixedListingModelAllowed limits what a mixed-scheduling account may advertise
// on the group's platform: only gemini-* wire IDs are meaningful on a gemini group.
func mixedListingModelAllowed(groupPlatform, model string) bool {
	return groupPlatform == PlatformGemini && isAntigravityGeminiModel(model)
}

func (s *GatewayService) listModelCatalogAccounts(ctx context.Context, groupID *int64) ([]Account, error) {
	if groupID != nil {
		return s.accountRepo.ListSchedulableByGroupID(ctx, *groupID)
	}
	if s.cfg.SimpleModeGroupIsolationEnabled() {
		return s.accountRepo.ListSchedulableUngroupedByPlatforms(ctx, domain.ConcretePlatformIDs())
	}
	return s.accountRepo.ListSchedulable(ctx)
}

// GetAvailableModels uses the same platform pool as OpenAI-compatible scheduling.
// Group allowlists and channel restrictions still apply after the catalog lookup.
func (s *GatewayService) GetAvailableModels(ctx context.Context, groupID *int64, platform string) []string {
	shared := s.cfg.UsesSharedSimpleModePool() && domain.UsesOpenAIGateway(platform)
	return s.getAvailableModels(ctx, groupID, platform, shared)
}

// GetCompositePlatformModels keeps discovery scoped to the accounts considered
// by resolveCompositeModelOwnership, even in shared simple mode.
func (s *GatewayService) GetCompositePlatformModels(ctx context.Context, groupID *int64, platform string) []string {
	return s.getAvailableModels(ctx, groupID, platform, false)
}

func (s *GatewayService) getAvailableModels(ctx context.Context, groupID *int64, platform string, shared bool) []string {
	cacheKey := modelsListCacheKey(groupID, platform)
	if s.modelsListCache != nil {
		if cached, found := s.modelsListCache.Get(cacheKey); found {
			if entry, ok := cached.(modelsListCacheEntry); ok && entry.shared == shared {
				modelsListCacheHitTotal.Add(1)
				return cloneStringSlice(entry.models)
			}
		}
	}
	modelsListCacheMissTotal.Add(1)

	var accounts []Account
	var err error
	if shared {
		accounts, err = s.accountRepo.ListSchedulableByPlatform(ctx, platform)
	} else {
		accounts, err = s.listModelCatalogAccounts(ctx, groupID)
	}
	if err != nil || len(accounts) == 0 {
		return nil
	}

	// Filter by platform if specified. Mixed scheduling (a gemini group routing
	// to antigravity accounts) is honoured here as well, so the advertised list
	// stays in sync with what the request path can actually serve.
	if platform != "" {
		filtered := make([]Account, 0)
		for _, acc := range accounts {
			if acc.Platform == platform || mixedListingAccountAllowed(platform, &acc) {
				filtered = append(filtered, acc)
			}
		}
		accounts = filtered
	}

	// Collect unique models from all accounts
	modelSet := make(map[string]struct{})
	hasAnyMapping := false

	for _, acc := range accounts {
		// Default passthrough accepts models independently of model_mapping, so a
		// stale mapping on a passthrough account must not narrow the public list.
		// Treat it like an unmapped account: skip its mapping here and let
		// supplementUnmappedOpenAIModels contribute the default set. Mappings on
		// the ordinary accounts in the same group still count.
		if platform == PlatformOpenAI && acc.IsOpenAIPassthroughEnabled() && !acc.IsOpenAIPassthroughModelFilterEnabled() {
			continue
		}

		mapping := acc.GetModelMapping()
		if len(mapping) > 0 {
			for model := range mapping {
				// Accounts pulled in through mixed scheduling only contribute the
				// models that belong to the listing platform (e.g. an antigravity
				// account's claude-* mappings must not surface on a gemini group).
				if platform != "" && acc.Platform != platform && !mixedListingModelAllowed(platform, model) {
					continue
				}
				modelSet[model] = struct{}{}
				hasAnyMapping = true
			}
		} else if acc.IsSystemOneCapable() {
			// System One 账号（TypeSafe / Ollama Cloud）空 mapping：
			// extra.allowed_models 清单即公开模型列表（空映射下公开名=出站名）；
			// 无清单账号不贡献任何模型名，与 IsModelSupported 的运行时语义一致
			// （TypeSafe 由 admin handler 回落到 jev-latest，Ollama Cloud deny-all）。
			if allowed := acc.GetConfiguredAllowedModels(); len(allowed) > 0 {
				hasAnyMapping = true
				for _, model := range allowed {
					modelSet[model] = struct{}{}
				}
			}
		}
	}

	// If no account has model_mapping, return nil (use default)
	if !hasAnyMapping && platform == PlatformOpenAI {
		models := filterRetiredOpenAIModelIDs(accounts, openai.DefaultModelIDs())
		if len(models) != len(openai.DefaultModels) {
			return models
		}
	}
	if !hasAnyMapping {
		if s.modelsListCache != nil {
			s.modelsListCache.Set(cacheKey, modelsListCacheEntry{shared: shared}, s.modelsListCacheTTL)
			modelsListCacheStoreTotal.Add(1)
		}
		return nil
	}

	// Convert to slice
	models := make([]string, 0, len(modelSet))
	for model := range modelSet {
		models = append(models, model)
	}
	sort.Strings(models)

	if platform == PlatformOpenAI {
		models = supplementUnmappedOpenAIModels(accounts, models)
		models = filterRetiredOpenAIModelIDs(accounts, models)
		// nil means "use defaults" to listing callers; an empty filtered catalog
		// must remain authoritative instead of resurrecting retired defaults.
		if len(models) == 0 {
			return models
		}
	}

	if s.modelsListCache != nil {
		s.modelsListCache.Set(cacheKey, modelsListCacheEntry{models: cloneStringSlice(models), shared: shared}, s.modelsListCacheTTL)
		modelsListCacheStoreTotal.Add(1)
	}
	return cloneStringSlice(models)
}

// compositeOwnershipQueryPlatforms 返回 ownership 候选扫描的平台全集。
// ListModelAvailabilityCandidates 要求显式传入平台列表（空列表返回空结果），
// 这里传入全部可承接请求的具体平台（平台清单），与旧 ListSchedulableByGroupID 的
// 扫描范围保持一致，组隔离由该查询的 groupID 维度保证。
func compositeOwnershipQueryPlatforms() []string {
	return domain.ConcretePlatformIDs()
}

// resolveCompositeModelOwnership 基于持久化配置判断一个公开模型由组内哪些平台
// 提供。数据源是 ListModelAvailabilityCandidates（active + schedulable，显式
// 忽略限流/过载/临时不可调度等瞬态状态），能力谓词是统一共享的
// CompositeAccountClaimStrength。结果只取决于持久化配置（不含限流等瞬态状态），
// 按 modelsListCache 的短 TTL 缓存：每个 composite 请求都会解析归属，不能每次查库；
// 配置变更（含 mapping 移除）最多一个 TTL 后生效，与 /v1/models 列表缓存同口径。
//
// 声明强度分层：精确 mapping 命中与受控 native 空映射同为强声明；通配命中仅
// 为弱声明（fallback）。存在强声明平台时仅强声明平台构成池/单平台，完全无强
// 声明才回退通配命中平台集合，避免通配 catch-all 账号与显式声明平台混池。
//
// 返回：0 候选 → 零值（调用方回退 detector / unknown）；1 候选 → 单平台
// （既有语义）；>1 → Matched=true + CandidatePlatforms（去重升序）的池。
func (s *GatewayService) resolveCompositeModelOwnership(ctx context.Context, groupID int64, model string) (CompositeModelOwnership, error) {
	model = strings.TrimSpace(model)
	if s == nil || s.accountRepo == nil || groupID <= 0 || model == "" {
		return CompositeModelOwnership{}, nil
	}

	cacheKey := compositeModelOwnershipCacheKey(groupID, model)
	if s.modelsListCache != nil {
		if cached, found := s.modelsListCache.Get(cacheKey); found {
			if ownership, ok := cached.(CompositeModelOwnership); ok {
				return cloneCompositeModelOwnership(ownership), nil
			}
		}
	}

	// 归属取决于配置而非运行时健康：限流/临时不可调度不应让同一模型在
	// 「唯一归属」与「歧义」之间来回翻转，否则配置错误只会间歇暴露。
	accounts, err := s.accountRepo.ListModelAvailabilityCandidates(ctx, &groupID, compositeOwnershipQueryPlatforms(), false)
	if err != nil {
		return CompositeModelOwnership{}, err
	}

	strongPlatforms := make(map[string]struct{})
	wildcardPlatforms := make(map[string]struct{})
	ownership := CompositeModelOwnership{}
	for i := range accounts {
		account := &accounts[i]
		platform := strings.TrimSpace(account.Platform)
		if !isConcreteRequestPlatform(platform) {
			continue
		}
		switch CompositeAccountClaimStrength(account, model) {
		case CompositeClaimExplicit:
			strongPlatforms[platform] = struct{}{}
			// OpenAI 网关族的 OAuth / setup-token 凭据只能走 OpenAI 网关：歧义请求
			// 落到默认 Anthropic handler 时会把这些凭据送进不匹配的协议管线。
			ownership.OpenAIGatewayOAuthClaimed = ownership.OpenAIGatewayOAuthClaimed ||
				(account.IsOAuth() && domain.UsesOpenAIGateway(platform))
		case CompositeClaimWildcard:
			wildcardPlatforms[platform] = struct{}{}
		}
	}

	claimedPlatforms := strongPlatforms
	requiredStrength := CompositeClaimExplicit
	if len(claimedPlatforms) == 0 {
		claimedPlatforms = wildcardPlatforms
		requiredStrength = CompositeClaimWildcard
	}

	if len(claimedPlatforms) > 0 {
		ownership.RequiredClaimStrength = requiredStrength
	}
	switch len(claimedPlatforms) {
	case 1:
		for platform := range claimedPlatforms {
			ownership.TargetPlatform = platform
		}
		ownership.Matched = true
	default:
		if len(claimedPlatforms) > 1 {
			candidates := make([]string, 0, len(claimedPlatforms))
			for platform := range claimedPlatforms {
				candidates = append(candidates, platform)
			}
			ownership.Matched = true
			ownership.CandidatePlatforms = normalizeCompositeCandidatePlatforms(candidates)
		}
	}
	if s.modelsListCache != nil {
		s.modelsListCache.Set(cacheKey, cloneCompositeModelOwnership(ownership), s.modelsListCacheTTL)
	}
	return ownership, nil
}

// cloneCompositeModelOwnership 复制候选平台切片：缓存值与调用方互不共享底层数组。
func cloneCompositeModelOwnership(ownership CompositeModelOwnership) CompositeModelOwnership {
	ownership.CandidatePlatforms = cloneStringSlice(ownership.CandidatePlatforms)
	return ownership
}

func explicitModelMappingClaims(account Account, model string) bool {
	if account.Credentials == nil || model == "" {
		return false
	}
	mapped, ok := stringMappingFromRaw(account.Credentials["model_mapping"])[model]
	return ok && strings.TrimSpace(mapped) != ""
}

// GetCompositeRouteModels returns public IDs from enabled exact composite routes.
func (s *GatewayService) GetCompositeRouteModels(ctx context.Context, groupID *int64, endpoint string, includeSystemOne bool) ([]string, error) {
	if s == nil || s.compositeResolver == nil || groupID == nil {
		return nil, nil
	}
	return s.compositeResolver.ListExactPublicModels(ctx, *groupID, endpoint, includeSystemOne)
}

func (s *GatewayService) FilterCompositeCodexModels(ctx context.Context, groupID int64, models []string) ([]string, error) {
	if s == nil || s.compositeResolver == nil {
		return models, nil
	}
	return s.compositeResolver.FilterCodexModels(ctx, groupID, models)
}

// GetSchedulablePlatforms returns the concrete platforms that currently have
// schedulable accounts in the target group.
func (s *GatewayService) GetSchedulablePlatforms(ctx context.Context, groupID *int64) map[string]struct{} {
	platforms := make(map[string]struct{})
	if s == nil || s.accountRepo == nil {
		return platforms
	}

	accounts, err := s.listModelCatalogAccounts(ctx, groupID)
	if err != nil {
		return platforms
	}

	for _, acc := range accounts {
		platform := strings.TrimSpace(acc.Platform)
		if platform != "" {
			platforms[platform] = struct{}{}
		}
	}
	return platforms
}

func (s *GatewayService) InvalidateAvailableModelsCache(groupID *int64, platform string) {
	if s == nil || s.modelsListCache == nil {
		return
	}
	// composite 归属缓存与模型列表共用 modelsListCache：账号 mapping / 白名单变更时
	// 一并失效，配置变更立即生效而不必等 TTL。
	s.invalidateCompositeModelOwnershipCache(groupID)

	normalizedPlatform := strings.TrimSpace(platform)
	// 完整匹配时精准失效；否则按维度批量失效。
	if groupID != nil && normalizedPlatform != "" {
		s.modelsListCache.Delete(modelsListCacheKey(groupID, normalizedPlatform))
		return
	}

	targetGroup := derefGroupID(groupID)
	for key := range s.modelsListCache.Items() {
		parts := strings.SplitN(key, "|", 2)
		if len(parts) != 2 {
			continue
		}
		groupPart, parseErr := strconv.ParseInt(parts[0], 10, 64)
		if parseErr != nil {
			continue
		}
		if groupID != nil && groupPart != targetGroup {
			continue
		}
		if normalizedPlatform != "" && parts[1] != normalizedPlatform {
			continue
		}
		s.modelsListCache.Delete(key)
	}
}

// invalidateCompositeModelOwnershipCache 删除 composite 归属缓存条目（键形如
// "composite-owner|<groupID>|<model>"）；groupID 为 nil 时清空全部分组。
func (s *GatewayService) invalidateCompositeModelOwnershipCache(groupID *int64) {
	for key := range s.modelsListCache.Items() {
		if !strings.HasPrefix(key, compositeModelOwnershipCachePrefix) {
			continue
		}
		if groupID == nil {
			s.modelsListCache.Delete(key)
			continue
		}
		parts := strings.SplitN(strings.TrimPrefix(key, compositeModelOwnershipCachePrefix), "|", 2)
		if len(parts) != 2 {
			continue
		}
		cachedGroupID, err := strconv.ParseInt(parts[0], 10, 64)
		if err == nil && cachedGroupID == *groupID {
			s.modelsListCache.Delete(key)
		}
	}
}

const debugGatewayBodyDefaultFilename = "gateway_debug.log"

// initDebugGatewayBodyFile 初始化网关调试日志文件。
//
//   - "1"/"true" 等布尔值 → 当前目录下 gateway_debug.log
//   - 已有目录路径        → 该目录下 gateway_debug.log
//   - 其他               → 视为完整文件路径
func (s *GatewayService) initDebugGatewayBodyFile(path string) {
	if parseDebugEnvBool(path) {
		path = debugGatewayBodyDefaultFilename
	}

	// 如果 path 指向一个已存在的目录，自动追加默认文件名
	if info, err := os.Stat(path); err == nil && info.IsDir() { //nolint:gosec // G703: path 仅来自启动环境变量 SUB2API_DEBUG_GATEWAY_BODY（运维配置），非请求输入
		path = filepath.Join(path, debugGatewayBodyDefaultFilename)
	}

	// 确保父目录存在
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil { //nolint:gosec // G703: 同上
			slog.Error("failed to create gateway debug log directory", "dir", dir, "error", err)
			return
		}
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644) //nolint:gosec // G703: 同上
	if err != nil {
		slog.Error("failed to open gateway debug log file", "path", path, "error", err)
		return
	}
	s.debugGatewayBodyFile.Store(f)
	slog.Info("gateway debug logging enabled", "path", path)
}

// debugLogGatewaySnapshot 将网关请求的完整快照（headers + body）写入独立的调试日志文件，
// 用于对比客户端原始请求和上游转发请求。
//
// 启用方式（环境变量）：
//
//	SUB2API_DEBUG_GATEWAY_BODY=1                          # 写入 gateway_debug.log
//	SUB2API_DEBUG_GATEWAY_BODY=/tmp/gateway_debug.log     # 写入指定路径
//
// tag: "CLIENT_ORIGINAL" 或 "UPSTREAM_FORWARD"
func (s *GatewayService) debugLogGatewaySnapshot(tag string, headers http.Header, body []byte, extra map[string]string) {
	f := s.debugGatewayBodyFile.Load()
	if f == nil {
		return
	}

	var buf strings.Builder
	ts := time.Now().Format("2006-01-02 15:04:05.000")
	fmt.Fprintf(&buf, "\n========== [%s] %s ==========\n", ts, tag)

	// 1. context
	if len(extra) > 0 {
		fmt.Fprint(&buf, "--- context ---\n")
		extraKeys := make([]string, 0, len(extra))
		for k := range extra {
			extraKeys = append(extraKeys, k)
		}
		sort.Strings(extraKeys)
		for _, k := range extraKeys {
			fmt.Fprintf(&buf, "  %s: %s\n", k, extra[k])
		}
	}

	// 2. headers（按真实 Claude CLI wire 顺序排列，便于与抓包对比；auth 脱敏）
	fmt.Fprint(&buf, "--- headers ---\n")
	for _, k := range sortHeadersByWireOrder(headers) {
		for _, v := range headers[k] {
			fmt.Fprintf(&buf, "  %s: %s\n", k, safeHeaderValueForLog(k, v))
		}
	}

	// 3. body（完整输出，格式化 JSON 便于 diff）
	fmt.Fprint(&buf, "--- body ---\n")
	if len(body) == 0 {
		fmt.Fprint(&buf, "  (empty)\n")
	} else {
		var pretty bytes.Buffer
		if json.Indent(&pretty, body, "  ", "  ") == nil {
			fmt.Fprintf(&buf, "  %s\n", pretty.Bytes())
		} else {
			// JSON 格式化失败时原样输出
			fmt.Fprintf(&buf, "  %s\n", body)
		}
	}

	// 写入文件（调试用，并发写入可能交错但不影响可读性）
	_, _ = f.WriteString(buf.String())
}
