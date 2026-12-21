package service

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

const (
	modelRateLimitsKey                 = "model_rate_limits"
	antigravityGeminiModelRateLimitKey = "antigravity:gemini"
	antigravityArgonModelRateLimitKey  = "antigravity:gemini:argon"
	openAIImageGenerationRateLimitKey  = "openai:image_generation"
	openAICodexSparkRateLimitReason    = "openai_codex_spark_rate_limit"
	// openAIModelDowngradeScopePrefix 是 OpenAI 高阶模型静默降智隔离的 scope 前缀，
	// 完整 key 形如 "openai:downgrade_above:gpt-5.6-luna"：只暂停高于该基线模型的请求，
	// 基线模型及更低阶模型继续正常调度。
	openAIModelDowngradeScopePrefix = "openai:downgrade_above:"
	openAIModelDowngradeReason      = "openai_model_downgrade_detected"
	// anthropicFableRateLimitKey 是 Anthropic 7d_oi（Fable 专属 7d 窗口）限流的
	// 家族级 scope：命中后所有 Fable 变体（含 [1m] 等后缀）都不再调度到该账号。
	anthropicFableRateLimitKey = "claude-fable-5"
)

// isRateLimitActiveForKey 检查指定 key 的限流是否生效
func (a *Account) isRateLimitActiveForKey(key string) bool {
	resetAt := a.modelRateLimitResetAt(key)
	return resetAt != nil && time.Now().Before(*resetAt)
}

// getRateLimitRemainingForKey 获取指定 key 的限流剩余时间，0 表示未限流或已过期
func (a *Account) getRateLimitRemainingForKey(key string) time.Duration {
	resetAt := a.modelRateLimitResetAt(key)
	if resetAt == nil {
		return 0
	}
	remaining := time.Until(*resetAt)
	if remaining > 0 {
		return remaining
	}
	return 0
}

func (a *Account) isModelRateLimitedWithContext(ctx context.Context, requestedModel string) bool {
	for _, key := range a.modelRateLimitKeysForRequest(ctx, requestedModel) {
		if a.isRateLimitActiveForKey(key) {
			return true
		}
	}
	return false
}

// GetModelRateLimitRemainingTime 获取模型限流剩余时间
// 返回 0 表示未限流或已过期
func (a *Account) GetModelRateLimitRemainingTime(requestedModel string) time.Duration {
	return a.GetModelRateLimitRemainingTimeWithContext(context.Background(), requestedModel)
}

func (a *Account) GetModelRateLimitRemainingTimeWithContext(ctx context.Context, requestedModel string) time.Duration {
	remaining := time.Duration(0)
	for _, key := range a.modelRateLimitKeysForRequest(ctx, requestedModel) {
		if keyRemaining := a.getRateLimitRemainingForKey(key); keyRemaining > remaining {
			remaining = keyRemaining
		}
	}
	return remaining
}

const (
	// modelRateLimitDiagnosticOtherReason 汇总历史空 reason 与无法识别的状态，
	// 保证诊断输出基数有界。
	modelRateLimitDiagnosticOtherReason = "other"
	// modelRateLimitDiagnosticTempUnschedReason 是模型级临时停调规则写入的结构化
	// reason；规则匹配到的上游文案不进入诊断。
	modelRateLimitDiagnosticTempUnschedReason = "temp_unschedulable"
	// modelRateLimitDiagnosticThresholdReason 是账号调度阈值自动暂停写入的 JSON reason。
	modelRateLimitDiagnosticThresholdReason = "account_scheduling_threshold"
)

// modelRateLimitDiagnostic 描述当前生效的模型级冷却来源，仅用于选号失败诊断，
// 不参与调度判定。
type modelRateLimitDiagnostic struct {
	Scope     string
	Reason    string
	Remaining time.Duration
}

// activeModelRateLimitDiagnostic 返回剩余时间最长的生效模型级冷却及其持久化
// reason。它只读取 model_rate_limits 快照，不改变 IsSchedulableForModelWithContext
// 的判定结果。
func (a *Account) activeModelRateLimitDiagnostic(ctx context.Context, requestedModel string) (modelRateLimitDiagnostic, bool) {
	if a == nil {
		return modelRateLimitDiagnostic{}, false
	}
	best := modelRateLimitDiagnostic{}
	found := false
	for _, key := range a.modelRateLimitKeysForRequest(ctx, requestedModel) {
		remaining := a.getRateLimitRemainingForKey(key)
		if remaining <= 0 {
			continue
		}
		if !found || remaining > best.Remaining {
			best = modelRateLimitDiagnostic{
				Scope:     key,
				Reason:    normalizeModelRateLimitDiagnosticReason(a.modelRateLimitReason(key)),
				Remaining: remaining,
			}
			found = true
		}
	}
	return best, found
}

// modelRateLimitDiagnosticReasonPrefixes 列出会写入模型级冷却的既有 reason。
// 诊断只透传这些受控值（必要时截掉后缀），避免把上游响应文案带进日志。
var modelRateLimitDiagnosticReasonPrefixes = []string{
	upstreamModelNotFoundReason,
	upstreamModelNotFound401Reason,
	upstreamCodexPlanGatedModelReason,
	openAICodexSparkRateLimitReason,
	openAIImageRateLimitReason,
	openAIImageCapabilityLossReason,
	openAIImagesBalanceRateLimitReason,
	anthropicFableWindowReason,
	anthropicFableCreditsRequiredReason,
	clinePassLimitReason,
	clinePassUnavailableReason,
	clineSpendLimitReason,
	clineInferenceCapReason,
	clineFreeModelLimitReason,
	clineCreditsReason,
	commandCodeSpendLimitReason,
	bedrockThrottlingReason,
}

// normalizeModelRateLimitDiagnosticReason 把持久化 reason 收敛到受控集合：
// 已知 reason 原样保留，结构化规则原因归类，其余（含历史空值）归为 other。
func normalizeModelRateLimitDiagnosticReason(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return modelRateLimitDiagnosticOtherReason
	}
	for _, known := range modelRateLimitDiagnosticReasonPrefixes {
		if raw == known || strings.HasPrefix(raw, known+":") || strings.HasPrefix(raw, known+" ") {
			return known
		}
	}
	if strings.HasPrefix(raw, "{") {
		if IsAccountSchedulingThresholdReason(raw) {
			return modelRateLimitDiagnosticThresholdReason
		}
		return modelRateLimitDiagnosticTempUnschedReason
	}
	return modelRateLimitDiagnosticOtherReason
}

func (a *Account) modelRateLimitKeysForRequest(ctx context.Context, requestedModel string) []string {
	if a == nil {
		return nil
	}

	modelKey := a.GetMappedModel(requestedModel)
	if a.Platform == PlatformAntigravity {
		modelKey = resolveFinalAntigravityModelKey(ctx, a, requestedModel)
	}
	modelKey = strings.TrimSpace(modelKey)
	if modelKey == "" {
		return nil
	}

	keys := []string{modelKey}
	switch a.Platform {
	case PlatformAntigravity:
		return antigravityModelRateLimitKeys(a, modelKey)
	case PlatformOpenAI:
		// Cooldowns written by Responses forwarding use the model sent upstream.
		// Keep the mapped key for cooldowns already stored under that name.
		if limits, _ := a.Extra[modelRateLimitsKey].(map[string]any); len(limits) > 0 {
			upstreamModel := canonicalOpenAIAccountSchedulingModel(a, requestedModel)
			if upstreamModel != "" && upstreamModel != modelKey {
				keys = append(keys, upstreamModel)
			}
		}
		if openAIImageGenerationRateLimitApplies(ctx, requestedModel, modelKey) && modelKey != openAIImageGenerationRateLimitKey {
			keys = append(keys, openAIImageGenerationRateLimitKey)
		}
		if !openAIImageGenerationRateLimitApplies(ctx, requestedModel, modelKey) {
			for _, scope := range a.activeOpenAIModelDowngradeScopesForRequest(requestedModel, modelKey) {
				if scope != modelKey {
					keys = append(keys, scope)
				}
			}
		}
	case PlatformAnthropic:
		if isAnthropicFableModel(modelKey) && modelKey != anthropicFableRateLimitKey {
			keys = append(keys, anthropicFableRateLimitKey)
		}
	case PlatformCline:
		if walletKey := clineWalletRateLimitKey(modelKey); walletKey != "" {
			keys = append(keys, walletKey)
		}
	}
	return keys
}

// isAnthropicFableModel 判断是否为 Fable 模型家族（claude-fable-5、claude-fable-5[1m] 等变体）
func isAnthropicFableModel(model string) bool {
	return strings.Contains(strings.ToLower(model), "fable")
}

func openAIImageGenerationRateLimitApplies(ctx context.Context, requestedModel, modelKey string) bool {
	if isOpenAIImageGenerationModel(requestedModel) || isOpenAIImageGenerationModel(modelKey) {
		return true
	}
	return OpenAIImageGenerationIntentFromContext(ctx)
}

func WithOpenAIImageGenerationIntent(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxkey.OpenAIImageGenerationIntent, true)
}

func OpenAIImageGenerationIntentFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	enabled, ok := ctx.Value(ctxkey.OpenAIImageGenerationIntent).(bool)
	return ok && enabled
}

// WithOpenAIImagesEndpoint 标记请求从 /v1/images/* 专用生图端点入站。
func WithOpenAIImagesEndpoint(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxkey.OpenAIImagesEndpoint, true)
}

// OpenAIImagesEndpointFromContext 报告请求是否来自 /v1/images/*。
func OpenAIImagesEndpointFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	enabled, ok := ctx.Value(ctxkey.OpenAIImagesEndpoint).(bool)
	return ok && enabled
}

func resolveFinalAntigravityModelKey(ctx context.Context, account *Account, requestedModel string) string {
	modelKey := mapAntigravityModel(account, requestedModel)
	if modelKey == "" {
		return ""
	}
	// thinking 会影响 Antigravity 最终模型名（例如 claude-sonnet-4-5 -> claude-sonnet-4-5-thinking）
	if enabled, ok := ThinkingEnabledFromContext(ctx); ok {
		modelKey = applyThinkingModelSuffix(modelKey, enabled)
	}
	return modelKey
}

func isAntigravityGeminiModel(model string) bool {
	return strings.HasPrefix(normalizeAntigravityModelName(model), "gemini-")
}

func antigravityModelRateLimitKeys(account *Account, model string) []string {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	keys := []string{model}
	if isAntigravityGeminiModel(model) && !isAntigravityGeminiImageModel(model) && model != antigravityGeminiModelRateLimitKey {
		familyKey := antigravityGeminiModelRateLimitKey
		// Pro has a separate Argon quota pool. Ultra and unknown plans retain
		// the shared Gemini scope; Argon variants still cool down together.
		if account != nil && strings.EqualFold(strings.TrimSpace(antigravity.TierIDToPlanType(account.GetCredential("plan_type"))), "Pro") {
			normalized := normalizeAntigravityModelName(model)
			if normalized == "gemini-4-argon" || strings.HasPrefix(normalized, "gemini-4-argon-") {
				familyKey = antigravityArgonModelRateLimitKey
			}
		}
		keys = append(keys, familyKey)
	}
	return keys
}

func isAntigravityGeminiImageModel(model string) bool {
	normalized := normalizeAntigravityModelName(model)
	return strings.HasPrefix(normalized, "gemini-") && strings.Contains(normalized, "-image")
}

func (a *Account) modelRateLimitResetAt(scope string) *time.Time {
	if a == nil || a.Extra == nil || scope == "" {
		return nil
	}
	rawLimits, ok := a.Extra[modelRateLimitsKey].(map[string]any)
	if !ok {
		return nil
	}
	rawLimit, ok := rawLimits[scope].(map[string]any)
	if !ok {
		return nil
	}
	resetAtRaw, ok := rawLimit["rate_limit_reset_at"].(string)
	if !ok || strings.TrimSpace(resetAtRaw) == "" {
		return nil
	}
	resetAt, err := time.Parse(time.RFC3339, resetAtRaw)
	if err != nil {
		return nil
	}
	return &resetAt
}

// modelRateLimitReason 返回指定 scope 冷却记录中的原因；没有记录时为空。
func (a *Account) modelRateLimitReason(scope string) string {
	if a == nil || a.Extra == nil {
		return ""
	}
	rawLimits, _ := a.Extra[modelRateLimitsKey].(map[string]any)
	rawLimit, _ := rawLimits[scope].(map[string]any)
	reason, _ := rawLimit["reason"].(string)
	return reason
}

// setAccountModelRateLimitSnapshot 把模型级限流写进本账号对象的 Extra 快照。
// 写时复制：Extra 与其中的 model_rate_limits 可能与调度快照母本及其它副本共享，
// 这里只读取旧 map，写入新复制的 map 后替换 account.Extra，不修改任何已有 map。
func setAccountModelRateLimitSnapshot(account *Account, scope string, resetAt time.Time, reason string, now time.Time) {
	if account == nil || strings.TrimSpace(scope) == "" {
		return
	}
	payload := map[string]any{
		"rate_limited_at":     now.UTC().Format(time.RFC3339),
		"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339),
	}
	if reason = strings.TrimSpace(reason); reason != "" {
		payload["reason"] = reason
	}

	oldLimits, _ := account.Extra[modelRateLimitsKey].(map[string]any)
	limits := make(map[string]any, len(oldLimits)+1)
	maps.Copy(limits, oldLimits)
	limits[scope] = payload

	extra := make(map[string]any, len(account.Extra)+1)
	maps.Copy(extra, account.Extra)
	extra[modelRateLimitsKey] = limits
	account.Extra = extra
}

// clearAccountModelRateLimitSnapshot 从本账号对象的 Extra 快照中删除指定 scope，
// 让当前实例立刻停止跳过该模型，而不必等下一次快照重建。
// 与 setAccountModelRateLimitSnapshot 一样写时复制，不修改可能共享的旧 map。
func clearAccountModelRateLimitSnapshot(account *Account, scope string) {
	if account == nil || strings.TrimSpace(scope) == "" {
		return
	}
	oldLimits, ok := account.Extra[modelRateLimitsKey].(map[string]any)
	if !ok {
		return
	}
	if _, exists := oldLimits[scope]; !exists {
		return
	}
	limits := make(map[string]any, len(oldLimits))
	maps.Copy(limits, oldLimits)
	delete(limits, scope)

	extra := make(map[string]any, len(account.Extra))
	maps.Copy(extra, account.Extra)
	extra[modelRateLimitsKey] = limits
	account.Extra = extra
}
