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

// isModelRateLimitedForFinalKeyWithContext 直接按「实际会发往上游的最终模型名」查
// model_rate_limits，不再做任何账号级映射。
//
// 为什么要有这条不映射的路径：调用方（WS 每轮账号资格复核）拿到的已经是最终上游
// 模型名，再走一次 modelRateLimitKeysForRequest 会被 GetMappedModel 二次映射——
// 账号配了 `*` 通配或链式映射时，最终模型名会被映回别的名字，记在最终模型名上的
// 限流直接漏检，反过来也可能误拦正常模型。
//
// HTTP 调度路径拿到的是「客户端请求模型」，必须保留那一次映射，所以
// modelRateLimitKeysForRequest 的行为不动，这里只补一条平行入口。
func (a *Account) isModelRateLimitedForFinalKeyWithContext(ctx context.Context, finalKey string) bool {
	for _, key := range a.modelRateLimitKeysForFinalKey(ctx, finalKey) {
		if a.isRateLimitActiveForKey(key) {
			return true
		}
	}
	return false
}

// modelRateLimitKeysForFinalKey 返回「最终模型键本身 + 平台家族级 key」。
// 家族 key 的判定规则与 modelRateLimitKeysForRequest 共用 modelRateLimitFamilyKeys，
// 唯一的差别是这里不做 GetMappedModel / Antigravity thinking 后缀等任何映射。
func (a *Account) modelRateLimitKeysForFinalKey(ctx context.Context, finalKey string) []string {
	if a == nil {
		return nil
	}
	finalKey = strings.TrimSpace(finalKey)
	if finalKey == "" {
		return nil
	}
	// requestedModel 传最终键本身：家族判定只看这一个键，不引入映射前的模型名。
	return a.modelRateLimitFamilyKeys(ctx, finalKey, finalKey)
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

	return a.modelRateLimitFamilyKeys(ctx, requestedModel, modelKey)
}

// modelRateLimitFamilyKeys 在已经定好的 modelKey 之上补平台家族级 scope。
// requestedModel 只参与 OpenAI 生图家族的入站意图判定，不影响 modelKey 本身。
func (a *Account) modelRateLimitFamilyKeys(ctx context.Context, requestedModel, modelKey string) []string {
	keys := []string{modelKey}
	switch a.Platform {
	case PlatformAntigravity:
		return antigravityModelRateLimitKeys(a, modelKey)
	case PlatformOpenAI:
		if openAIImageGenerationRateLimitApplies(ctx, requestedModel, modelKey) && modelKey != openAIImageGenerationRateLimitKey {
			keys = append(keys, openAIImageGenerationRateLimitKey)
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
