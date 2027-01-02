package service

// Codex 文字额度（5h / 7d）用完时，不再连带停掉生图。
//
// OpenAI OAuth 账号在上游有两份独立额度：Codex 文字窗口（5h、7d），以及
// chatgpt.com/backend-api/codex/images/* 消耗的每日生图窗口。实测：5h 文字窗口
// 已到 100%（usage_limit_reached，allowed=false）时，同一账号直连
// codex/images/generations 仍然正常出图（HTTP 200，生图额度 0%）。原先任一文字
// 信号都会停掉整个账号，生图也跟着停：
//   - 5h/7d 配额自动暂停对所有请求生效；
//   - 文字请求的 429 会给整个账号设限流（并加内存运行时锁），直到文字窗口重置，
//     取号的 SQL 会直接排除这类账号。
// 这里改为：走 codex/images 的请求跳过文字额度的自动暂停；文字额度用完的 429
// 记在 "openai:codex_text" 范围上，除 codex/images 外的 OAuth 请求都检查它。

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const (
	openAICodexTextRateLimitKey    = "openai:codex_text"
	openAICodexTextRateLimitReason = "openai_codex_text_quota"
)

type openAIImagesRoutingModelContextKey struct{}

// WithOpenAIImagesRoutingModel 在 /v1/images/* 请求上记下调度所用的模型，
// 供配额自动暂停判断这次请求会不会走 codex/images。
func WithOpenAIImagesRoutingModel(ctx context.Context, model string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, openAIImagesRoutingModelContextKey{}, strings.TrimSpace(model))
}

func openAIImagesRoutingModelFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	model, _ := ctx.Value(openAIImagesRoutingModelContextKey{}).(string)
	return model
}

// isOpenAICodexDirectImageRequest 判断这次请求在这个账号上是否走 codex/images，
// 也就是只消耗生图额度。
func isOpenAICodexDirectImageRequest(ctx context.Context, account *Account, requestedModel string) bool {
	if !isOpenAIOAuthAccount(account) || !OpenAIImagesEndpointFromContext(ctx) || isOpenAIImagesForceResponses(ctx) {
		return false
	}
	model := strings.TrimSpace(requestedModel)
	if model == "" {
		model = openAIImagesRoutingModelFromContext(ctx)
	}
	if model == "" {
		return false
	}
	return usesCodexDirectImages(account.GetMappedModel(model))
}

// skipsOpenAICodexTextQuota：5h/7d 自动暂停衡量的是文字额度，codex/images 请求不消耗它。
func skipsOpenAICodexTextQuota(ctx context.Context, account *Account) bool {
	return isOpenAICodexDirectImageRequest(ctx, account, "")
}

// appendOpenAICodexTextScope 给 OpenAI OAuth 请求要检查的限流范围加上文字额度范围；
// 走 codex/images 的请求不加。
func appendOpenAICodexTextScope(ctx context.Context, account *Account, requestedModel string, keys []string) []string {
	if !isOpenAIOAuthAccount(account) || isOpenAICodexDirectImageRequest(ctx, account, requestedModel) {
		return keys
	}
	return append(keys, openAICodexTextRateLimitKey)
}

// openAICodexTextQuotaResetAt 返回「文字额度用完」这类 429 的结束时间。其他 429
// （生图窗口、短时限流、没有重置时间）返回 ok=false，照原逻辑处理。
func openAICodexTextQuotaResetAt(headers http.Header, responseBody []byte) (time.Time, bool) {
	if isCodexImagegenLimitHeaders(headers) {
		return time.Time{}, false
	}
	now := time.Now()
	disposition, resetAt := classifyOpenAIOAuth429(headers, responseBody)
	if (disposition == openAIOAuth429Quota5h || disposition == openAIOAuth429Quota7d) && resetAt != nil && resetAt.After(now) {
		return *resetAt, true
	}
	if gjson.GetBytes(responseBody, "error.type").String() != "usage_limit_reached" {
		return time.Time{}, false
	}
	if resetUnix := parseOpenAIRateLimitResetTime(responseBody); resetUnix != nil {
		if at := time.Unix(*resetUnix, 0); at.After(now) {
			return at, true
		}
	}
	return time.Time{}, false
}

// HandleOpenAICodexTextQuota429 把文字额度用完的 429 记在文字范围上，而不是给整个账号限流。
// 不是这类 429 时返回 false，调用方照原逻辑继续。
func (s *RateLimitService) HandleOpenAICodexTextQuota429(ctx context.Context, account *Account, headers http.Header, responseBody []byte) bool {
	if s == nil || s.accountRepo == nil || !isOpenAIOAuthAccount(account) || account.IsShadow() {
		return false
	}
	if !account.ShouldHandleErrorCode(http.StatusTooManyRequests) {
		return false
	}
	resetAt, ok := openAICodexTextQuotaResetAt(headers, responseBody)
	if !ok {
		return false
	}
	persistOpenAI429PlanType(ctx, s.accountRepo, account, responseBody)
	s.persistOpenAICodexSnapshot(ctx, account, headers)
	notifyOpenAIAutoReset(account.ID)
	if err := s.accountRepo.SetModelRateLimit(ctx, account.ID, openAICodexTextRateLimitKey, resetAt, openAICodexTextRateLimitReason); err != nil {
		slog.Warn("openai_codex_text_rate_limit_set_failed", "account_id", account.ID, "error", err)
		return false
	}
	slog.Info("openai_codex_text_rate_limited", "account_id", account.ID, "scope", openAICodexTextRateLimitKey, "reset_at", resetAt, "reset_in", time.Until(resetAt).Truncate(time.Second))
	return true
}

// scopeOpenAITest429 让账号测试收到的 429 只记在它对应的那份额度上：生图窗口记生图范围，
// Codex 文字窗口记文字范围。其他 429 返回 false。
func scopeOpenAITest429(ctx context.Context, repo AccountRepository, account *Account, headers http.Header, responseBody []byte) bool {
	if repo == nil || !isOpenAIOAuthAccount(account) || account.IsShadow() {
		return false
	}
	scope, reason := openAICodexTextRateLimitKey, openAICodexTextRateLimitReason
	var resetAt time.Time
	if isCodexImagegenLimitHeaders(headers) {
		scope, reason = openAIImageGenerationRateLimitKey, openAIImageRateLimitReason
		resetAt = openAIImageRateLimitResetAt(headers, responseBody)
		if updates := buildCodexImagegenExtraUpdates(headers, time.Now()); len(updates) > 0 {
			_ = repo.UpdateExtra(ctx, account.ID, updates)
		}
	} else {
		at, ok := openAICodexTextQuotaResetAt(headers, responseBody)
		if !ok {
			return false
		}
		resetAt = at
	}
	if err := repo.SetModelRateLimit(ctx, account.ID, scope, resetAt, reason); err != nil {
		slog.Warn("openai_test_scope_rate_limit_set_failed", "account_id", account.ID, "scope", scope, "error", err)
		return false
	}
	slog.Info("openai_test_scope_rate_limited", "account_id", account.ID, "scope", scope, "reset_at", resetAt)
	return true
}

// reconcileScopedOpenAI429 是 reconcileOpenAI429State 对「只属于一份额度」的 429 的处理：
// 限流记在对应范围上，并像原逻辑一样清掉过期的错误状态。
func (s *AccountTestService) reconcileScopedOpenAI429(ctx context.Context, account *Account, headers http.Header, body []byte) bool {
	if s == nil || !scopeOpenAITest429(ctx, s.accountRepo, account, headers, body) {
		return false
	}
	if account.Status == StatusError {
		if err := s.accountRepo.ClearError(ctx, account.ID); err == nil {
			account.Status = StatusActive
			account.ErrorMessage = ""
		}
	}
	return true
}
