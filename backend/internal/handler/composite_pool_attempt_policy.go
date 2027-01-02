package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// composite 账号池 per-attempt 平台策略（审查修复增量4）。
//
// 设计C契约：7 兼容族池请求进入原 OpenAIGatewayHandler/selector；池请求的公开
// request context / 公开 body 保持 immutable（不把选中平台写回 c.Request）。账号
// 选定后，本文件为该 attempt 构造局部 ctx（WithResolvedTargetPlatform，仅作用于
// 该次渠道/计费/forward），并对实际平台补做 user×platform 配额预检与渠道限制检
// 查——准入 CheckBillingEligibility 时池没有 resolved 平台，这两个维度都被跳过，
// 不得只后扣不预检。
//
// 业务限制的平台级 deny 通过 compositePoolPlatformDenials 记录，再选时以「filtered
// candidate ctx」传 selector 做整平台 mask（不把兄弟账号逐个试穿 maxAccountSwitches，
// 不写 selector 的原 ctx）。所有候选被业务限制时按原 billingErrorDetails / 渠道
// 限制错误语义明确终止，不误报 model unsupported。本文件全部为纯读检查，不写任何
// 生产持久状态、不新增 RPM 计数。

// compositePoolAttemptPolicyApplies 报告当前请求是否按 composite 账号池做
// per-attempt 平台策略检查：composite 分组 + ctx 携带候选池 + 无 resolved 单目标。
// 显式 pin / single / 普通分组保持旧行为，不做 per-attempt 补检。
func compositePoolAttemptPolicyApplies(c *gin.Context, apiKey *service.APIKey) bool {
	if c == nil || c.Request == nil || apiKey == nil || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformComposite {
		return false
	}
	if _, resolved := service.ResolvedTargetPlatformFromContext(c.Request.Context()); resolved {
		return false
	}
	_, isPool := compositeAccountPoolCandidates(c)
	return isPool
}

// compositePoolAttemptContext 为选中账号派生 attempt 局部 ctx：在原请求 ctx 之上
// 携带 ResolvedTargetPlatform=account.Platform，仅供该 attempt 的渠道作用域、配额
// 预检、forward 与计费使用。base（c.Request.Context()）不被修改；下一次 selector
// 仍看原候选池。已带 resolved 目标的 ctx 原样返回（单目标请求不走池语义）。
func compositePoolAttemptContext(base context.Context, account *service.Account) context.Context {
	if base == nil || account == nil || account.Platform == "" {
		return base
	}
	if _, resolved := service.ResolvedTargetPlatformFromContext(base); resolved {
		return base
	}
	return service.WithResolvedTargetPlatform(base, account.Platform)
}

// syncSelectionEffectiveGroup 在选号发生 ClaudeCodeOnly 跨分组降级切换时，同步当前
// 调度分组、请求上下文、调度侧渠道映射、调度请求模型与池状态（不改写最终计费归属
// baseAPIKey 及其计费侧 channelMapping）。
func (h *GatewayHandler) syncSelectionEffectiveGroup(
	c *gin.Context,
	baseAPIKey *service.APIKey,
	schedAPIKey *service.APIKey,
	baseCtx context.Context,
	schedChannelMapping service.ChannelMappingResult,
	reqModel string,
	schedReqModel string,
	isPoolRequest bool,
	poolDenials *compositePoolPlatformDenials,
	selection *service.AccountSelectionResult,
) (*service.APIKey, context.Context, service.ChannelMappingResult, string, bool, *compositePoolPlatformDenials, bool) {
	if selection == nil || selection.EffectiveGroup == nil || schedAPIKey == nil ||
		selection.EffectiveGroup.ID == derefGroupID(schedAPIKey.GroupID) {
		return schedAPIKey, baseCtx, schedChannelMapping, schedReqModel, isPoolRequest, poolDenials, false
	}
	nextKey := cloneAPIKeyWithGroup(baseAPIKey, selection.EffectiveGroup)
	nextCtx := baseCtx
	if selection.SelectionCtx != nil {
		nextCtx = selection.SelectionCtx
	}
	if c != nil && c.Request != nil {
		c.Request = c.Request.WithContext(nextCtx)
	}
	nextPool := service.GenericCompositePoolActive(nextCtx)
	nextModel := reqModel
	if !nextPool {
		if upstreamModel, ok := service.ResolvedUpstreamModelFromContext(nextCtx); ok && upstreamModel != "" {
			nextModel = upstreamModel
		}
	}
	nextMapping := service.ChannelMappingResult{MappedModel: nextModel, Mapped: nextModel != reqModel}
	if !nextPool && h != nil && h.gatewayService != nil {
		resolvedMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(nextCtx, nextKey.GroupID, nextModel)
		if resolvedMapping.Mapped {
			nextMapping = resolvedMapping
		}
	}
	return nextKey, nextCtx, nextMapping, nextModel, nextPool, newCompositePoolPlatformDenials(), true
}

// resolveBillingChannelMappingForAttempt 返回入账归因使用的渠道映射：
// 同分组请求沿用本次 attempt 的映射（含池平台作用域映射）；ClaudeCodeOnly 跨组降级请求
// 计费始终归属 billingAPIKey（原认证分组），保持原分组的 ChannelID 与 BillingModelSource，
// 避免降级分组无渠道或绑定其它渠道时抹掉/污染计费分组的渠道归因。
func resolveBillingChannelMappingForAttempt(
	billingAPIKey *service.APIKey,
	schedAPIKey *service.APIKey,
	billingMapping service.ChannelMappingResult,
	attemptMapping service.ChannelMappingResult,
) service.ChannelMappingResult {
	if billingAPIKey != nil && schedAPIKey != nil &&
		derefGroupID(billingAPIKey.GroupID) != derefGroupID(schedAPIKey.GroupID) {
		return billingMapping
	}
	return attemptMapping
}

func compositeOrPoolDispatchActive(isPoolRequest bool, schedAPIKey *service.APIKey) bool {
	return isPoolRequest || (schedAPIKey != nil && schedAPIKey.Group != nil && schedAPIKey.Group.Platform == service.PlatformComposite)
}

// compositePoolPlatformDenials 记录一次请求内被业务限制（配额/渠道限制）的平台，
// 供 failover 再选时做整平台 mask。每个请求一个实例，仅在 handler 的顺序 failover
// 循环里读写，无并发访问。
type compositePoolPlatformDenials struct {
	denied map[string]struct{}
}

func newCompositePoolPlatformDenials() *compositePoolPlatformDenials {
	return &compositePoolPlatformDenials{denied: make(map[string]struct{})}
}

func (d *compositePoolPlatformDenials) deny(platform string) {
	if d == nil || platform == "" {
		return
	}
	if d.denied == nil {
		d.denied = make(map[string]struct{})
	}
	d.denied[platform] = struct{}{}
}

// filterCandidates 返回剔除被 deny 平台后的候选副本；入参不被修改。
func (d *compositePoolPlatformDenials) filterCandidates(candidates []string) []string {
	if d == nil || len(d.denied) == 0 {
		return append([]string(nil), candidates...)
	}
	remaining := make([]string, 0, len(candidates))
	for _, platform := range candidates {
		if _, blocked := d.denied[platform]; blocked {
			continue
		}
		remaining = append(remaining, platform)
	}
	return remaining
}

// list 返回已 deny 平台的排序副本（写入 ctx 前归一化由 service 侧完成）。
func (d *compositePoolPlatformDenials) list() []string {
	if d == nil {
		return nil
	}
	platforms := make([]string, 0, len(d.denied))
	for platform := range d.denied {
		platforms = append(platforms, platform)
	}
	return platforms
}

// compositePoolSelectionRetryContext 返回下一次选号使用的 ctx：候选池保持
// immutable（原样保留，不收缩），只叠加请求局部的 deniedPlatforms 列表——
// selector 在 list/sticky 门按该列表过滤，sticky 账号因 denied 暂时排除时按
// excluded 语义提前返回、不清粘性绑定（改由后续成功请求的正常 Set 改绑）。
// 返回 false 表示候选已全部被业务限制，调用方应终止请求而非再选号。未 deny
// 任何平台时原样返回 base。
func compositePoolSelectionRetryContext(base context.Context, denials *compositePoolPlatformDenials) (context.Context, bool) {
	if base == nil {
		return nil, false
	}
	candidates := service.CompositeCandidatePlatformsFromContext(base)
	if len(candidates) == 0 {
		return base, true
	}
	if denials == nil || len(denials.denied) == 0 {
		return base, true
	}
	// 候选已全部被业务限制：终止而不是再选号。
	if len(denials.filterCandidates(candidates)) == 0 {
		return nil, false
	}
	return service.WithCompositePoolDeniedPlatforms(base, denials.list()), true
}

// compositePoolAttemptPolicyFailure 描述选中账号未通过 per-attempt 平台策略的
// 原因。两者互斥评估，但结构上可同时存在（先 quota 后渠道都拒绝时以 quota 为准）。
type compositePoolAttemptPolicyFailure struct {
	// QuotaErr 非 nil 表示 user×platform 日/周/月配额耗尽
	//（ErrUserPlatform{Daily,Weekly,Monthly}QuotaExhausted，带 window_resets_at
	// metadata），按 billingErrorDetails 语义终止。
	QuotaErr error
	// ChannelRestricted 表示该模型在选中平台作用域下被渠道定价限制拒绝，按调度
	// 阶段渠道限制同语义终止（账号存在且模型受支持，仅当前平台被限制）。
	ChannelRestricted bool
	// AccountChannelRestricted 表示限制仅来自当前账号映射后的 upstream 模型，
	// 重选时只排除该账号，不整平台屏蔽同平台其它账号。
	AccountChannelRestricted bool
	// MessagesDispatchForbidden 表示分组关闭了 AllowMessagesDispatch，禁止 openai 账号
	// 承接 /v1/messages（终止时须返回 403 permission_error，不能误报 503）。
	MessagesDispatchForbidden bool
}

func (f compositePoolAttemptPolicyFailure) denied() bool {
	return f.QuotaErr != nil || f.ChannelRestricted || f.MessagesDispatchForbidden
}

func (f compositePoolAttemptPolicyFailure) isChannelRestrictionOnly() bool {
	return f.ChannelRestricted && f.QuotaErr == nil && !f.MessagesDispatchForbidden
}

func compositePoolAttemptPolicyFailureRank(f compositePoolAttemptPolicyFailure) int {
	switch {
	case f.QuotaErr != nil:
		return 3
	case f.MessagesDispatchForbidden:
		return 2
	case f.ChannelRestricted:
		return 1
	default:
		return 0
	}
}

// mergeCompositePoolAttemptPolicyFailure retains the highest-precedence policy
// denial across composite pool attempts (QuotaErr 429 > MessagesDispatchForbidden
// 403 > ChannelRestricted 404) so an earlier quota/dispatch denial is never
// overwritten by a later channel restriction on another platform.
func mergeCompositePoolAttemptPolicyFailure(prev, next compositePoolAttemptPolicyFailure) compositePoolAttemptPolicyFailure {
	if compositePoolAttemptPolicyFailureRank(next) > compositePoolAttemptPolicyFailureRank(prev) {
		return next
	}
	return prev
}

// shouldRespondCompositePoolPolicyFailureOnSelectionError reports whether a
// subsequent selection error after prior policy denials should terminate with
// the merged policy failure. When the only recorded denial was ChannelRestricted
// and selection on the remaining un-denied platforms failed with a non-channel
// error (e.g., transient rate limit / overload), callers must NOT return 404.
func shouldRespondCompositePoolPolicyFailureOnSelectionError(failure compositePoolAttemptPolicyFailure, selectionErr error) bool {
	if !failure.denied() {
		return false
	}
	if failure.isChannelRestrictionOnly() && !errors.Is(selectionErr, service.ErrChannelModelRestricted) {
		return false
	}
	return true
}

func (f compositePoolAttemptPolicyFailure) deniesPlatform() bool {
	return f.QuotaErr != nil || f.MessagesDispatchForbidden || (f.ChannelRestricted && !f.AccountChannelRestricted)
}

// compositePoolAttemptPolicy 汇总一次 attempt 的策略检查结果。
type compositePoolAttemptPolicy struct {
	// AttemptCtx 仅供该 attempt 的渠道/计费/forward 使用；不写回 c.Request。
	AttemptCtx context.Context
	// Mapping 是选中平台作用域的渠道映射；公开 body immutable，channel-mapped
	// body 由调用方从 canonical body 派生。
	Mapping service.ChannelMappingResult
	// Failure 非 denied 时才允许 forward。
	Failure compositePoolAttemptPolicyFailure
}

// evaluateCompositePoolAttemptPolicy 对选中账号做 attempt 级平台策略检查：
//  1. user×platform 配额预检（纯检查 + cache 回填，不写 RPM、不扣费、不再调用
//     CheckBillingEligibility——那会二次计数）；
//  2. 平台作用域渠道限制（requested/channel_mapped/response 计费基准 + upstream
//     基准的逐账号检查，与调度阶段同语义、仅作用域为选中平台）。
//
// requireCompact 须与本次选号调用一致（/responses/compact 路径为 true）。
func evaluateCompositePoolAttemptPolicy(
	baseCtx context.Context,
	billing *service.BillingCacheService,
	gateway *service.OpenAIGatewayService,
	apiKey *service.APIKey,
	subscription *service.UserSubscription,
	account *service.Account,
	requestedModel string,
	requireCompact bool,
) compositePoolAttemptPolicy {
	return evaluateCompositePoolAttemptPolicyForBillingGroup(
		baseCtx, billing, gateway, apiKey, apiKey, subscription, account, requestedModel, requireCompact,
	)
}

func evaluateCompositePoolAttemptPolicyForBillingGroup(
	baseCtx context.Context,
	billing *service.BillingCacheService,
	gateway *service.OpenAIGatewayService,
	billingAPIKey *service.APIKey,
	schedAPIKey *service.APIKey,
	subscription *service.UserSubscription,
	account *service.Account,
	requestedModel string,
	requireCompact bool,
) compositePoolAttemptPolicy {
	if schedAPIKey == nil {
		schedAPIKey = billingAPIKey
	}
	result := compositePoolAttemptPolicy{AttemptCtx: baseCtx}
	if baseCtx == nil || account == nil || account.Platform == "" {
		return result
	}
	result.AttemptCtx = compositePoolAttemptContext(baseCtx, account)
	result.Failure.QuotaErr = compositePoolAttemptQuotaError(billing, result.AttemptCtx, billingAPIKey, subscription, account.Platform)
	if result.Failure.QuotaErr != nil {
		// 平台配额已耗尽：渠道映射仍按平台作用域解析，但请求不再外发。
		if gateway != nil && schedAPIKey != nil && schedAPIKey.GroupID != nil {
			result.Mapping = gateway.CompositePoolAttemptChannelMapping(result.AttemptCtx, schedAPIKey.GroupID, requestedModel)
		}
		return result
	}
	if gateway != nil && schedAPIKey != nil && schedAPIKey.GroupID != nil {
		result.Mapping = gateway.CompositePoolAttemptChannelMapping(result.AttemptCtx, schedAPIKey.GroupID, requestedModel)
		platformRestricted, accountRestricted := gateway.CompositePoolAttemptChannelRestriction(result.AttemptCtx, schedAPIKey.GroupID, account, requestedModel, requireCompact)
		result.Failure.ChannelRestricted = platformRestricted || accountRestricted
		result.Failure.AccountChannelRestricted = accountRestricted && !platformRestricted
	}
	return result
}

// compositePoolAttemptQuotaError 是 service 纯配额预检的 handler 侧薄入口。
func compositePoolAttemptQuotaError(billing *service.BillingCacheService, attemptCtx context.Context, apiKey *service.APIKey, subscription *service.UserSubscription, platform string) error {
	if billing == nil || apiKey == nil || platform == "" {
		return nil
	}
	return billing.CheckUserPlatformQuotaEligibilityForRequest(attemptCtx, apiKey.User, apiKey.Group, subscription, platform)
}

// respondCompositePoolAttemptPolicyFailure 按 deny 原因以既有错误语义明确终止请求：
//   - 配额耗尽 → billingErrorDetails（429 rate_limit_exceeded + Retry-After）；
//   - 渠道限制 → 404 model_not_found（与调度阶段渠道限制的分类一致，标记本地配置受限）。
//
// write 由调用方按入站端点选择（OpenAI 信封 handleStreamingAwareError / Anthropic
// 信封 anthropicStreamingAwareError），并自行闭包 streamStarted。
func respondCompositePoolAttemptPolicyFailure(c *gin.Context, failure compositePoolAttemptPolicyFailure, write func(*gin.Context, int, string, string)) {
	if write == nil || !failure.denied() {
		return
	}
	if failure.QuotaErr != nil {
		status, code, message, retryAfter := billingErrorDetails(failure.QuotaErr)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		write(c, status, code, message)
		return
	}
	if failure.MessagesDispatchForbidden {
		write(c, http.StatusForbidden, "permission_error", "This group does not allow /v1/messages dispatch")
		return
	}
	if failure.ChannelRestricted {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalModelConfiguration)
		write(c, http.StatusNotFound, "model_not_found", "Requested model is not enabled in this channel (channel pricing restriction)")
		return
	}
	write(c, http.StatusServiceUnavailable, "api_error", "Service temporarily unavailable")
}

// compositePoolAccountDelegatesToOpenAI 报告池请求选中的账号是否需要委派 OpenAI
// 网关的 /v1/messages 兼容链转发。generic（Anthropic 原生）转发路径覆盖：
// anthropic 原生、gemini / antigravity 既有调度平台，以及能解析出 Anthropic 协议
// 上游 base 的 anthropic-协议 / adaptive 多协议账号（service 层已按账号协议化
// 上游 base）；其余纯 OpenAI 族账号（openai/grok/国产供应商/OpenCode Go，无
// Anthropic 协议能力）由委派链完成协议转换。仅池激活时调用。
func compositePoolAccountDelegatesToOpenAI(account *service.Account) bool {
	if account == nil {
		return false
	}
	switch account.Platform {
	case service.PlatformAnthropic, service.PlatformGemini, service.PlatformAntigravity:
		return false
	}
	if account.RequiresOpenAIProtocolChain() {
		// 按模型分流的聚合平台与无 Anthropic 原生端点的供应商：只有 OpenAI 网关链
		// 能按模型选协议或完成协议转换。
		return true
	}
	if account.IsAnthropicProtocol() || account.IsAdaptiveAPIProtocol() {
		// 多协议账号走既有 generic Forward（servable 门已保证 Anthropic 协议
		// base 非空）；不应停留在 Chat Completions 协议上被误委派。
		return false
	}
	return true
}

// compositePoolAccountDelegatesResponsesToOpenAI 报告池请求选中的账号在入站
// /v1/responses 时是否委派 OpenAI 网关 Responses 链（OpenAIGatewayService.Forward）
// 转发。入站同族优先（零或近零转换）：纯 OpenAI 族账号（openai/grok/国产 CC 固定/
// OpenCode Go）与具备原生 Responses 端点的国产账号（UsesNativeCNResponses，含
// fixed responses 与 adaptive）交该链按账号协议直连或轻量转换；anthropic 原生 /
// gemini / antigravity / anthropic-协议 / 无原生 Responses 的 adaptive 账号走
// 既有 generic Responses→Anthropic 转换。仅池激活时调用。
func compositePoolAccountDelegatesResponsesToOpenAI(account *service.Account) bool {
	if account == nil {
		return false
	}
	return compositePoolAccountDelegatesToOpenAI(account) || account.UsesNativeCNResponses()
}

// compositePoolAccountDelegatesChatCompletionsToOpenAI 报告池请求选中的账号在入站
// /v1/chat/completions 时是否委派 OpenAI 网关 CC 链（OpenAIGatewayService.
// ForwardAsChatCompletions）转发。入站同族优先（零转换）：OpenAI 兼容族账号交该链，
// 其中 adaptive 国产账号由该链直转供应商原生 CC 端点（forwardAsChatCompletions 的
// adaptive 分支，与其在纯 OpenAI 族池中的行为一致）；anthropic-协议 / gemini /
// antigravity 走既有 generic CC→Anthropic 转换。仅池激活时调用。
func compositePoolAccountDelegatesChatCompletionsToOpenAI(account *service.Account) bool {
	if account == nil {
		return false
	}
	return account.IsOpenAICompatible() && !account.IsAnthropicProtocol()
}

// adaptOpenAIForwardResultToForwardResult 把委派链（OpenAIGatewayService 转发方法）
// 的结果转成 generic handler 的 ForwardResult，仅供 failover / ops 指标等非计费用途。
// 两者的 usage 口径不同（OpenAI input_tokens 含缓存读取，Anthropic 口径不含），且
// ForwardResult 不携带 BillingModel 等 OpenAI 计费字段：委派结果必须经
// submitDelegatedOpenAIUsage 走 OpenAI 计费链，不得用本函数的结果入账。
func adaptOpenAIForwardResultToForwardResult(src *service.OpenAIForwardResult) *service.ForwardResult {
	if src == nil {
		return nil
	}
	return &service.ForwardResult{
		RequestID:       src.RequestID,
		UpstreamHeaders: src.UpstreamHeaders,
		Usage: service.ClaudeUsage{
			InputTokens:              src.Usage.InputTokens,
			OutputTokens:             src.Usage.OutputTokens,
			CacheCreationInputTokens: src.Usage.CacheCreationInputTokens,
			CacheReadInputTokens:     src.Usage.CacheReadInputTokens,
			ImageOutputTokens:        src.Usage.ImageOutputTokens,
		},
		Model:                         src.Model,
		UpstreamModel:                 src.UpstreamModel,
		UpstreamResponseModel:         src.UpstreamResponseModel,
		UpstreamResponseModelConflict: src.UpstreamResponseModelConflict,
		UpstreamResponseServiceTier:   src.UpstreamResponseServiceTier,
		Stream:                        src.Stream,
		Duration:                      src.Duration,
		FirstTokenMs:                  src.FirstTokenMs,
		ClientDisconnect:              src.ClientDisconnect,
		ReasoningEffort:               src.ReasoningEffort,
		RequestedReasoningEffort:      src.RequestedReasoningEffort,
		ServiceTier:                   src.ServiceTier,
		SearchCount:                   src.SearchCount,
		AudioUsage:                    src.AudioUsage,
		// 生图计费字段：/v1/responses 是 token+图片混合计费端点，委派链产出的
		// 图片尺寸/数量必须随 usage 进入 generic 计费链（B2 扩展）。
		ImageCount:         src.ImageCount,
		ImageSize:          src.ImageSize,
		ImageInputSize:     src.ImageInputSize,
		ImageOutputSize:    src.ImageOutputSize,
		ImageOutputSizes:   src.ImageOutputSizes,
		ImageSizeSource:    src.ImageSizeSource,
		ImageSizeBreakdown: src.ImageSizeBreakdown,
	}
}

// delegatedOpenAIUsage 是池委派结果入账所需的请求级信息（handler 在请求 ctx 内算定）。
type delegatedOpenAIUsage struct {
	Result             *service.OpenAIForwardResult
	ForwardErrored     bool
	APIKey             *service.APIKey
	Account            *service.Account
	Subscription       *service.UserSubscription
	QuotaPlatform      string
	PricingAt          time.Time
	RequestPayloadHash string
	ChannelUsageFields service.ChannelUsageFields
	LogComponent       string
}

func isUpstreamFailoverError(err error) bool {
	var failoverErr *service.UpstreamFailoverError
	return errors.As(err, &failoverErr)
}

// recordDelegatedCyberPolicyIfMarked 在池委派 OpenAI 网关链的 attempt 返回后做 cyber
// 事后记录（会话封禁、风控事件、forward 出错时的用量行），与 OpenAI handler 各入口
// forward 之后的 recordCyberPolicyIfMarked 同口径。无 cyber 标记时为空操作。
func (h *GatewayHandler) recordDelegatedCyberPolicyIfMarked(c *gin.Context, apiKey *service.APIKey, account *service.Account, subscription *service.UserSubscription, model string, forwardErrored bool, forwardErr error, body []byte, channelFields service.ChannelUsageFields, partialResults ...*service.OpenAIForwardResult) {
	if h == nil || h.openAIHandler == nil {
		return
	}
	if service.GetOpsCyberPolicy(c) != nil {
		h.openAIHandler.recordCyberPolicyIfMarked(c, apiKey, account, subscription, model, forwardErrored, body, channelFields, service.HashUsageRequestPayload(body), partialResults...)
		return
	}
	if service.GetOpsOpenAISafety(c) != nil {
		hasNativeSearch := len(partialResults) > 0 && partialResults[0] != nil && partialResults[0].NativeWebSearchCalls > 0
		if isUpstreamFailoverError(forwardErr) && !hasNativeSearch {
			service.ClearOpsOpenAISafety(c)
			return
		}
		h.openAIHandler.recordOpenAISafetyIfMarked(c, apiKey, account, model, body)
	}
}

// compositePoolDelegatedForwardErrorAlreadyCommunicated 按 attempt 实际走的转发链判定
// 错误是否已告知客户端：委派 OpenAI 网关链时用该链的判定（上游 response.failed /
// cyber 原始错误体已透传），避免 generic 判定把流式响应当作未告知再追加错误帧。
func compositePoolDelegatedForwardErrorAlreadyCommunicated(c *gin.Context, delegated bool, writerSizeBeforeForward int, err error) bool {
	if delegated {
		return openAIForwardErrorAlreadyCommunicated(c, writerSizeBeforeForward, err)
	}
	return gatewayForwardErrorAlreadyCommunicated(c, writerSizeBeforeForward, err)
}

// submitDelegatedOpenAIUsage 用 OpenAI 网关计费链记录池委派结果：委派链产出的是
// OpenAI 口径 usage（input_tokens 含缓存读取、BillingModel、生图/搜索附加计费等），
// 必须与该账号在 OpenAI 网关上被直接服务时同一口径入账。转成 ForwardResult 走
// generic 计费会把缓存 token 重复计费并按公开别名计价。
func (h *GatewayHandler) submitDelegatedOpenAIUsage(c *gin.Context, in delegatedOpenAIUsage) {
	res := in.Result
	if res == nil || in.APIKey == nil || in.Account == nil || h.openAIGatewayService == nil {
		return
	}
	if in.ForwardErrored && c.GetBool(cyberPolicyUsageRecordedKey) {
		return
	}
	stampOpenAIRequestedReasoningEffort(res, c)
	input := &service.OpenAIRecordUsageInput{
		Result:             res,
		APIKey:             in.APIKey,
		User:               in.APIKey.User,
		Account:            in.Account,
		Subscription:       in.Subscription,
		InboundEndpoint:    GetInboundEndpoint(c),
		UpstreamEndpoint:   resolveOpenAIUpstreamEndpoint(c, in.Account, res),
		UserAgent:          c.GetHeader("User-Agent"),
		IPAddress:          ip.GetClientIP(c),
		SessionID:          service.ExtractClientSessionID(c),
		RequestPayloadHash: in.RequestPayloadHash,
		APIKeyService:      h.apiKeyService,
		QuotaPlatform:      in.QuotaPlatform,
		PricingAt:          in.PricingAt,
		ChannelUsageFields: in.ChannelUsageFields,
		CyberBlocked:       service.GetOpsCyberPolicy(c) != nil,
	}
	task := func(ctx context.Context) {
		if err := h.openAIGatewayService.RecordUsage(ctx, input); err != nil {
			logger.L().With(
				zap.String("component", in.LogComponent),
				zap.Int64("api_key_id", in.APIKey.ID),
				zap.Any("group_id", in.APIKey.GroupID),
				zap.Int64("account_id", in.Account.ID),
			).Error("gateway.composite_pool.delegated_record_usage_failed", zap.Error(err))
		}
	}
	// 与 OpenAI handler 同口径：生图、搜索附加费、语音等不可在溢出时丢弃。
	if res.ImageCount > 0 || res.VideoCount > 0 || res.SearchCount > 0 || res.WebSearchCalls > 0 || res.NativeWebSearchCalls > 0 || res.AudioUsage != nil {
		h.submitMandatoryUsageRecordTask(c.Request.Context(), task)
		return
	}
	h.submitUsageRecordTask(c.Request.Context(), task)
}
