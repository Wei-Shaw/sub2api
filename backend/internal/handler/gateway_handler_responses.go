package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// Responses handles OpenAI Responses API endpoint for Anthropic platform groups.
// POST /v1/responses
// This converts Responses API requests to Anthropic format, forwards to Anthropic
// upstream, and converts responses back to Responses format.
func (h *GatewayHandler) Responses(c *gin.Context) {
	streamStarted := false

	requestStart := time.Now()

	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.responsesErrorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.responsesErrorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(
		c,
		"handler.gateway.responses",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)

	// Read request body
	body, err := readLenientJSONRequestBodyWithPrealloc(c.Request, h.cfg)
	if err != nil {
		if handleRequestBodyReadError(c, reqLog, err) {
			return
		}
		status, message := requestBodyReadFailure(reqLog, c.Request, err)
		h.responsesErrorResponse(c, status, "invalid_request_error", message)
		return
	}

	if len(body) == 0 {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	setOpsRequestContext(c, "", false)

	// Validate JSON
	if !gjson.ValidBytes(body) {
		logRequestBodyParseFailure(reqLog, body, nil)
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	if h.openAIGatewayService != nil && openaivideo.MayContainVideoReference(body) {
		if _, matched, _ := openaivideo.Reference(body); matched &&
			(h.openAIGatewayService.IsCodexVideoReadBridgeEnabled(c.Request.Context(), nil, apiKey) ||
				h.openAIGatewayService.IsCodexVideoReadBridgeEnabledForAPIKey(c.Request.Context(), apiKey)) {
			h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "video_read requires an OpenAI OAuth or video_read-enabled API key group")
			return
		}
	}

	// Extract model and stream using gjson (like OpenAI handler)
	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || modelResult.String() == "" {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := modelResult.String()
	bindRequestedReasoningEffort(c, body, reqModel)
	ensureCompositeTargetPlatform(c, apiKey, reqModel)
	if !compositeTargetPlatformResolved(c, apiKey, reqModel) {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Model is not supported by composite groups")
		return
	}
	if rejectSystemOneOnlyPlatform(c, apiKey, h.responsesErrorResponse) {
		return
	}
	if cappedBody, changed, err := applyOpenAIReasoningEffortPolicyForRequest(c, apiKey, body); err != nil {
		respondOpenAIReasoningEffortPolicyError(c, err, h.responsesErrorResponse)
		return
	} else if changed {
		body = cappedBody
	}
	reqStream, ok := parseOpenAICompatibleStream(body)
	if !ok {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", invalidStreamFieldTypeMessage)
		return
	}
	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))

	setOpsRequestContext(c, reqModel, reqStream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(reqStream, false)))
	requestCtx := c.Request.Context()
	// 定价上下文无条件装配：/v1/responses 是 token 计费端点，声明生图工具的
	// 混合请求同样按 token 计费（外加图片部分），其 token 利润保护不因请求体
	// 里的任何工具声明（含 Codex 被动 image_gen namespace）而关闭。生图意图
	// 仅用于能力路由与图片计费；独立图片/视频端点才在利润门范围之外。
	requestCtx, pricingAt := service.WithGatewayTokenRequestPricing(requestCtx)
	// body 已在本函数开头用 gjson.ValidBytes 校验过，之后只经过 sjson 改写
	// （applyOpenAIReasoningEffortPolicyForRequest），合法性保持，因此走跳过校验的
	// 变体，避免对同一份字节再全量校验一次。
	if service.IsImageGenerationIntentForPlatformValidated("/v1/responses", reqModel, body, openAICompatibleRequestPlatform(c.Request.Context(), apiKey)) {
		requestCtx = service.WithOpenAIImageGenerationIntent(requestCtx)
	}
	c.Request = c.Request.WithContext(requestCtx)

	// 解析渠道级模型映射
	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(requestCtx, apiKey.GroupID, reqModel)

	// Claude Code only restriction: /v1/responses is never a Claude Code
	// endpoint. With a fallback group the request continues and account selection
	// (checkClaudeCodeRestriction) schedules it in the fallback group; without one
	// it is rejected here.
	if apiKey.Group != nil && apiKey.Group.ClaudeCodeOnly && apiKey.Group.FallbackGroupID == nil {
		h.responsesErrorResponse(c, http.StatusForbidden, "permission_error",
			"This group is restricted to Claude Code clients (/v1/messages only)")
		return
	}
	if geminiImageGenerationRejected(c, apiKey, nil, reqModel, channelMapping.MappedModel) {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", service.ImageGenerationPermissionMessage())
		return
	}
	if apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite &&
		service.IsExplicitImageGenerationIntentValidated("/v1/responses", reqModel, body) &&
		!service.GroupAllowsImageGeneration(apiKey.Group) {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		h.responsesErrorResponse(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
		return
	}

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, reqModel, body); decision != nil && !decision.AllowNextStage {
		h.responsesSecurityAuditError(c, decision)
		return
	}

	// Error passthrough binding
	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)

	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())

	// 非流式：客户端断开后继续等上游跑完并计费，期间保持并发名额（见 prepareNonStreamDisconnectDrain）
	slotCtx, nonStreamDrain, cleanupNonStreamDrain := h.prepareNonStreamDisconnectDrain(c, reqLog, reqStream)
	defer cleanupNonStreamDrain()
	requestCtx = c.Request.Context() // 后续转发沿用 requestCtx，需带上续跑策略

	userReleaseFunc, err := h.concurrencyHelper.AcquireUserSlotWithWait(c, subject.UserID, subject.Concurrency, reqStream, &streamStarted)
	if err != nil {
		reqLog.Warn("gateway.responses.user_slot_acquire_failed", zap.Error(err))
		h.handleConcurrencyError(c, err, "user", streamStarted)
		return
	}
	userReleaseFunc = wrapReleaseOnDone(slotCtx, userReleaseFunc)
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	// 2. Re-check billing
	if err := h.billingCacheService.CheckBillingEligibility(requestCtx, apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(requestCtx, apiKey)); err != nil {
		reqLog.Info("gateway.responses.billing_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.responsesStreamingAwareError(c, status, code, message, streamStarted)
		return
	}

	// 余额模式在途预留：防止并发请求在预检时看到同一份余额而集体透支。
	inflightRelease, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, tokenInflightEstimate(reqModel, body))
	if err != nil {
		reqLog.Info("gateway.responses.inflight_reservation_rejected", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.responsesStreamingAwareError(c, status, code, message, streamStarted)
		return
	}
	defer inflightRelease()

	// Parse request for session hash
	// body 已在本函数开头用 gjson.ValidBytes 校验过，之后只经过 sjson 改写
	// （applyOpenAIReasoningEffortPolicyForRequest），合法性保持，因此跳过重复校验。
	bodyRef := service.NewRequestBodyRef(body)
	parsedReq, _ := service.ParseGatewayRequestValidated(bodyRef, "responses")
	if parsedReq == nil {
		parsedReq = &service.ParsedRequest{Model: reqModel, Stream: reqStream, Body: bodyRef}
	}
	parsedReq.SessionContext = &service.SessionContext{
		ClientIP:  ip.GetClientIP(c),
		UserAgent: c.GetHeader("User-Agent"),
		APIKeyID:  apiKey.ID,
	}
	sessionHash := h.gatewayService.GenerateSessionHash(parsedReq)
	groupPlatform := effectiveAPIKeyPlatform(c, apiKey)
	selectionSessionHash := sessionHash
	if groupPlatform == service.PlatformGemini && selectionSessionHash != "" {
		selectionSessionHash = "gemini:" + selectionSessionHash
	}
	stickyGuard := newStickySessionRollbackGuard(h.gatewayService, selectionSessionHash)
	defer func() {
		stickyGuard.RollbackIfUnserved(requestCtx, reqLog)
	}()
	// 记录下游归属，供 Gemini Responses previous_response_id 租户隔离及池委派 OpenAI 续链复用。
	service.SetOpenAIHTTPResponseOwner(c, subject.UserID, apiKey.ID)

	// composite 账号池请求状态（B2：generic Responses 循环池化）。池激活判定与
	// generic 调度器共用同一谓词（ctx 携带候选池且无 resolved 平台）；非池请求
	// poolDenials 恒为空、attempt 策略与委派分支不生效，整条路径零变化。
	isPoolRequest := service.GenericCompositePoolActive(requestCtx)
	if isPoolRequest {
		// 续链只能由 OpenAI 兼容族归属账号服务（路由层已把这类请求收窄后交 OpenAI
		// handler）；到达这里说明候选池无法承接，明确拒绝而不是静默丢弃上下文。
		if strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) != "" {
			h.responsesStreamingAwareError(c, http.StatusBadRequest, "invalid_request_error",
				"previous_response_id is not supported for this composite model; resend the full conversation without previous_response_id", streamStarted)
			return
		}
	}
	if h.rejectGatewayCyberSessionBlocked(c, apiKey, body, reqModel, cyberBlockFormatResponses) {
		return
	}
	poolDenials := newCompositePoolPlatformDenials()

	// 3. Account selection + failover loop
	fs := NewFailoverState(h.maxAccountSwitches, false)
	if groupPlatform == service.PlatformGemini {
		fs = NewFailoverState(h.maxAccountSwitchesGemini, false)
	}
	var lastPolicyFailure compositePoolAttemptPolicyFailure
	schedAPIKey := apiKey
	schedChannelMapping := channelMapping
	schedReqModel := reqModel

	for {
		if failoverClientGone(c) {
			return
		}
		// 池请求把业务限制 deny 过的平台按 deniedPlatforms 整平台 mask 后重选
		//（候选池 immutable，mask 只叠加在当前请求 ctx 之上）；无 deny 时
		// 返回原 ctx，非池请求不经此分支，选号 ctx 与原行为一致。
		selectCtx := requestCtx
		if isPoolRequest {
			if maskedCtx, ok := compositePoolSelectionRetryContext(selectCtx, poolDenials); ok {
				selectCtx = maskedCtx
			}
		}
		selection, err := h.gatewayService.SelectAccountWithLoadAwareness(selectCtx, schedAPIKey.GroupID, selectionSessionHash, schedReqModel, fs.FailedAccountIDs, "", int64(0))
		if err != nil {
			if failoverClientGone(c) {
				reqLog.Info("gateway.responses.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			if len(fs.FailedAccountIDs) == 0 {
				if isClaudeFiveHourSelectionFailure(err) {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
					if streamStarted {
						h.handleStreamingAwareError(c, http.StatusTooManyRequests, "rate_limit_error", claudeFiveHourLimitMessage, true)
					} else {
						setClaudeFiveHourLimitRetryHint(c)
						h.responsesErrorResponse(c, http.StatusTooManyRequests, "rate_limit_error", claudeFiveHourLimitMessage)
					}
					return
				}
				cls := classifyNoAccountSelectionErrorFromGin(c, h.gatewayService, apiKey, reqModel, reqModel, effectiveAPIKeyPlatform(c, apiKey), err)
				cls = classifySelectionFailureError(err, cls)
				if !cls.ModelNotFound {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				}
				if !cls.ModelNotFound && cls.Status != http.StatusTooManyRequests {
					cls.Message = "No available accounts: " + err.Error()
				}
				cls = customizeCompositeNoAccountResponse(c, schedAPIKey, err, cls)
				h.responsesStreamingAwareError(c, cls.Status, cls.ErrType, cls.Message, streamStarted)
				return
			}
			action := fs.HandleSelectionExhausted(requestCtx)
			switch action {
			case FailoverContinue:
				continue
			case FailoverCanceled:
				failoverClientGone(c)
				return
			default:
				if fs.LastFailoverErr != nil {
					h.handleResponsesFailoverExhausted(c, fs.LastFailoverErr, streamStarted)
				} else if shouldRespondCompositePoolPolicyFailureOnSelectionError(lastPolicyFailure, err) {
					streamAwareWrite := func(cc *gin.Context, status int, code, message string) {
						if streamStarted {
							h.handleStreamingAwareError(cc, status, code, message, true)
							return
						}
						h.responsesErrorResponse(cc, status, code, message)
					}
					respondCompositePoolAttemptPolicyFailure(c, lastPolicyFailure, streamAwareWrite)
				} else if lastPolicyFailure.isChannelRestrictionOnly() {
					cls := classifyNoAccountErrorWithContext(c, selectCtx, h.gatewayService, schedAPIKey, schedReqModel, reqModel, effectiveAPIKeyPlatform(c, schedAPIKey))
					cls = classifySelectionFailureError(err, cls)
					if !cls.ModelNotFound {
						markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
					}
					if !cls.ModelNotFound && cls.Status != http.StatusTooManyRequests {
						cls.Message = "No available accounts: " + err.Error()
					}
					cls = customizeCompositeNoAccountResponse(c, schedAPIKey, err, cls)
					h.responsesStreamingAwareError(c, cls.Status, cls.ErrType, cls.Message, streamStarted)
				} else if streamStarted {
					h.handleStreamingAwareError(c, http.StatusBadGateway, "server_error", "All available accounts exhausted", true)
				} else {
					h.responsesErrorResponse(c, http.StatusBadGateway, "server_error", "All available accounts exhausted")
				}
				return
			}
		}
		account := selection.Account
		stickyGuard.RecordSelection(schedAPIKey.GroupID, selection)
		if rejectSelectedAccountIfModerated(c, account.ID, selectionReleaseFunc(selection), h.responsesSecurityAuditError) {
			return
		}
		prevQuotaPlatform := service.QuotaPlatform(requestCtx, apiKey)
		var switchedGroup bool
		schedAPIKey, requestCtx, schedChannelMapping, schedReqModel, isPoolRequest, poolDenials, switchedGroup = h.syncSelectionEffectiveGroup(
			c, apiKey, schedAPIKey, requestCtx, schedChannelMapping, reqModel, schedReqModel, isPoolRequest, poolDenials, selection)
		if switchedGroup && compositeOrPoolDispatchActive(isPoolRequest, schedAPIKey) {
			// 跨组降级进入 composite 组（单目标或账号池）前从未做过 previous_response_id 租户校验，
			// 绝不允许把未校验的 previous_response_id 委派到共享 OpenAI 账号。
			if strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) != "" {
				releaseCompositePoolSelection(selection)
				h.gatewayService.ReleaseAccountSession(context.Background(), account, selectionSessionHash)
				if streamStarted {
					h.handleStreamingAwareError(c, http.StatusBadRequest, "invalid_request_error",
						"previous_response_id is not supported for this composite model; resend the full conversation without previous_response_id", true)
				} else {
					h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error",
						"previous_response_id is not supported for this composite model; resend the full conversation without previous_response_id")
				}
				return
			}
			service.SetOpenAIHTTPResponseOwner(c, subject.UserID, apiKey.ID)
		}
		if switchedGroup && !isPoolRequest {
			if nextQuotaPlatform := service.QuotaPlatform(requestCtx, apiKey); nextQuotaPlatform != "" && nextQuotaPlatform != prevQuotaPlatform {
				if quotaErr := compositePoolAttemptQuotaError(h.billingCacheService, requestCtx, apiKey, subscription, nextQuotaPlatform); quotaErr != nil {
					releaseCompositePoolSelection(selection)
					h.gatewayService.ReleaseAccountSession(context.Background(), account, selectionSessionHash)
					streamAwareWrite := func(cc *gin.Context, status int, code, message string) {
						if streamStarted {
							h.handleStreamingAwareError(cc, status, code, message, true)
							return
						}
						h.responsesErrorResponse(cc, status, code, message)
					}
					respondCompositePoolAttemptPolicyFailure(c, compositePoolAttemptPolicyFailure{QuotaErr: quotaErr}, streamAwareWrite)
					return
				}
			}
		}
		setOpsSelectedAccount(c, account.ID, account.Platform)

		// 未配置 Gemini 兼容服务时，池请求整平台屏蔽 gemini 后重选，候选只剩 gemini 时终止，
		// 避免 Gemini 凭据误入 generic Anthropic 链。
		if compositeOrPoolDispatchActive(isPoolRequest, schedAPIKey) && account.Platform == service.PlatformGemini && h.geminiCompatService == nil {
			releaseCompositePoolSelection(selection)
			h.gatewayService.ReleaseAccountSession(context.Background(), account, selectionSessionHash)
			if isPoolRequest {
				poolDenials.deny(account.Platform)
				fs.FailedAccountIDs[account.ID] = struct{}{}
				if _, ok := compositePoolSelectionRetryContext(requestCtx, poolDenials); ok {
					continue
				}
			}
			if streamStarted {
				h.handleStreamingAwareError(c, http.StatusBadRequest, "invalid_request_error",
					"Model is only available on Gemini accounts in this group, which do not support /v1/responses", true)
			} else {
				h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error",
					"Model is only available on Gemini accounts in this group, which do not support /v1/responses")
			}
			return
		}

		// composite 账号池 per-attempt 平台策略：对实际选中平台补做 user×platform
		// 配额预检与渠道映射/限制（准入 CheckBillingEligibility 时池没有 resolved
		// 平台、这两个维度被跳过；不得只后扣不预检）。检查为纯读，不写 RPM/计数，
		// 放在槽位获取前：deny 不占并发槽。generic Responses 循环无
		// previous_response_id，无 pinned 分支；deny 记入 poolDenials 后按 masked
		// 候选池整平台重选，候选全部被业务限制时按原语义终止，不误报 model
		// unsupported。
		attemptPolicy := compositePoolAttemptPolicy{AttemptCtx: requestCtx, Mapping: schedChannelMapping}
		isPoolAttempt := false
		if isPoolRequest && compositePoolAttemptPolicyApplies(c, schedAPIKey) {
			attemptPolicy = evaluateCompositePoolAttemptPolicyForBillingGroup(
				requestCtx, h.billingCacheService, h.openAIGatewayService, apiKey, schedAPIKey, subscription, account, reqModel, false)
			isPoolAttempt = true
			if attemptPolicy.Failure.denied() {
				releaseCompositePoolSelection(selection)
				// 选号链可能已为该账号注册会话槽：排除前释放（镜像 Messages 池分支）。
				h.gatewayService.ReleaseAccountSession(context.Background(), account, selectionSessionHash)
				if attemptPolicy.Failure.deniesPlatform() {
					poolDenials.deny(account.Platform)
				}
				lastPolicyFailure = mergeCompositePoolAttemptPolicyFailure(lastPolicyFailure, attemptPolicy.Failure)
				fs.FailedAccountIDs[account.ID] = struct{}{}
				// 候选全部被业务限制：按 deny 原因明确终止（后续重选不再尝试）。
				if _, ok := compositePoolSelectionRetryContext(requestCtx, poolDenials); !ok {
					if fs.LastFailoverErr != nil {
						h.handleResponsesFailoverExhausted(c, fs.LastFailoverErr, streamStarted)
					} else {
						streamAwareWrite := func(cc *gin.Context, status int, code, message string) {
							if streamStarted {
								h.handleStreamingAwareError(cc, status, code, message, true)
								return
							}
							h.responsesErrorResponse(cc, status, code, message)
						}
						respondCompositePoolAttemptPolicyFailure(c, lastPolicyFailure, streamAwareWrite)
					}
					return
				}
				continue
			}
		}

		// 4. Acquire account concurrency slot
		accountReleaseFunc := selection.ReleaseFunc
		if !selection.Acquired {
			if selection.WaitPlan == nil {
				markOpsRoutingCapacityLimited(c)
				h.responsesStreamingAwareError(c, http.StatusServiceUnavailable, "api_error", "No available accounts", streamStarted)
				return
			}
			accountReleaseFunc, err = h.concurrencyHelper.AcquireAccountSlotWithWaitTimeout(
				c,
				account.ID,
				selection.WaitPlan.MaxConcurrency,
				selection.WaitPlan.Timeout,
				reqStream,
				&streamStarted,
			)
			if err != nil {
				reqLog.Warn("gateway.responses.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
				h.handleConcurrencyError(c, err, "account", streamStarted)
				return
			}
		}
		// 终检与准入后绑定必须使用选号结果携带的门：门安装在调度栈的局部
		// ctx 上（composite/fallback 还可能解析出与入口分组不同的门），直接用
		// requestCtx 会退化为空操作。
		admissionCtx := service.ContextWithSelectionProfitGate(requestCtx, selection)
		latest, vetoed, reason := h.gatewayService.GatewayProfitControlVetoLatest(admissionCtx, account)
		if vetoed {
			if accountReleaseFunc != nil {
				accountReleaseFunc()
			}
			reqLog.Debug("gateway.responses.account_slot_profit_vetoed", zap.Int64("account_id", account.ID), zap.String("reason", reason))
			if fs.RecordProfitVeto(account.ID) == FailoverExhausted {
				reqLog.Warn("gateway.responses.profit_veto_attempts_exhausted", zap.Int("profit_veto_count", fs.ProfitVetoCount()))
				h.responsesStreamingAwareError(c, http.StatusServiceUnavailable, "api_error", profitVetoExhaustedMessage, streamStarted)
				return
			}
			continue
		}
		account = latest
		selection.Account = latest
		if selection.ProfitGateActive() {
			bound, err := h.gatewayService.BindStickySessionAfterProfitAdmissionStatus(admissionCtx, schedAPIKey.GroupID, selectionSessionHash, account.ID)
			if err != nil {
				reqLog.Warn("gateway.responses.bind_sticky_session_after_profit_admission_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			} else {
				stickyGuard.RecordPostAdmissionBind(schedAPIKey.GroupID, bound, account.ID)
			}
		}
		accountReleaseFunc = wrapReleaseOnDone(slotCtx, accountReleaseFunc)

		// 5. Forward request
		writerSizeBeforeForward := service.OpenAICompactKeepaliveAdjustedWrittenSize(c)
		// 渠道模型映射只作用于本次账号尝试：池请求按选中平台的渠道映射（attempt
		// 策略产出，platform-scoped）派生，非池保持请求级映射语义不变。
		attemptChannelMapping := schedChannelMapping
		if isPoolAttempt {
			attemptChannelMapping = attemptPolicy.Mapping
		}
		billingChannelMapping := resolveBillingChannelMappingForAttempt(apiKey, schedAPIKey, channelMapping, attemptChannelMapping)
		forwardBody := body
		if attemptChannelMapping.Mapped {
			forwardBody = h.gatewayService.ReplaceModelInBody(body, attemptChannelMapping.MappedModel)
		}
		// 账号池按选中账号应用分组推理强度策略（与单目标同语义，覆盖 openai / anthropic 账号）。
		if isPoolRequest {
			cappedBody, changed, policyErr := applyCompositePoolReasoningEffortPolicyForSelectedAccount(c, schedAPIKey, account, forwardBody)
			if policyErr != nil {
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				h.gatewayService.ReleaseAccountSession(context.Background(), account, selectionSessionHash)
				streamAwareWrite := func(cc *gin.Context, status int, code, message string) {
					if streamStarted {
						h.handleStreamingAwareError(cc, status, code, message, true)
						return
					}
					h.responsesErrorResponse(cc, status, code, message)
				}
				respondOpenAIReasoningEffortPolicyError(c, policyErr, streamAwareWrite)
				return
			}
			if changed {
				forwardBody = cappedBody
			}
		}
		var result *service.ForwardResult
		// 池委派 OpenAI 网关链时的原始结果：按 OpenAI 口径入账（见 submitDelegatedOpenAIUsage）。
		var delegatedResult *service.OpenAIForwardResult
		delegated := false
		setActualUpstreamEndpoint(c, "")
		// 池请求的 attempt 局部 ctx 携带选中平台（不写回 requestCtx，否则下一轮
		// 选号会被 resolved 平台截断池语义）：forward 内的渠道定价作用域与计费
		// QuotaPlatform 跟随实际平台，对齐 Messages 池 attempt 语义。
		attemptCtx := requestCtx
		if isPoolRequest {
			attemptCtx = compositePoolAttemptContext(attemptCtx, account)
		}
		attemptCtx = compositePoolReasoningEffortContext(attemptCtx, c, schedAPIKey, account, body, false)
		if account.Platform == service.PlatformGemini {
			if h.geminiCompatService == nil {
				h.responsesStreamingAwareError(c, http.StatusBadGateway, "upstream_error", "Gemini compatibility service is not configured", streamStarted)
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				return
			}
			result, err = h.geminiCompatService.ForwardAsResponses(attemptCtx, c, account, forwardBody)
		} else if shouldUseAntigravityCompat(account) {
			if h.antigravityGatewayService == nil {
				h.responsesStreamingAwareError(c, http.StatusBadGateway, "upstream_error", "Antigravity compatibility service is not configured", streamStarted)
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				return
			}
			setActualUpstreamEndpoint(c, EndpointAntigravityGenerateContent)
			result, err = h.antigravityGatewayService.ForwardAsResponses(attemptCtx, c, account, forwardBody, parsedReq)
		} else if compositeOrPoolDispatchActive(isPoolRequest, schedAPIKey) && compositePoolAccountDelegatesResponsesToOpenAI(account) {
			// 纯 OpenAI 族 / 原生 Responses 账号在池激活时委派 OpenAI 网关 Responses
			// 链：入站同族优先（零或近零转换），响应写回与 failover 错误信封都由该
			// 链完成，错误信封已是 OpenAI Responses 风格，不再二次包装。
			// promptCacheKey 由链内从 body 派生（与 OpenAI handler Responses 路径一致）。
			setOpenAIClientTransportHTTP(c)
			openAIResult, delegateErr := h.openAIGatewayService.Forward(attemptCtx, c, account, forwardBody)
			delegated = true
			delegatedResult = openAIResult
			result = adaptOpenAIForwardResultToForwardResult(openAIResult)
			err = delegateErr
		} else {
			result, err = h.gatewayService.ForwardAsResponses(attemptCtx, c, account, forwardBody, parsedReq)
		}
		nonStreamDrain.noteForward(account, result, err)

		if accountReleaseFunc != nil {
			accountReleaseFunc()
		}
		if delegated {
			h.recordDelegatedCyberPolicyIfMarked(c, apiKey, account, subscription, reqModel, err != nil && delegatedResult == nil, err, body, clientRequestedUsageFields(c, billingChannelMapping, reqModel, ""))
		} else if service.GetOpsCyberPolicy(c) != nil {
			quotaPlatformForCyber := service.QuotaPlatform(c.Request.Context(), apiKey)
			if isPoolAttempt {
				quotaPlatformForCyber = service.QuotaPlatform(attemptPolicy.AttemptCtx, apiKey)
			}
			h.recordGatewayCyberPolicyIfMarked(c, apiKey, account, subscription, reqModel, err != nil && result == nil, body, quotaPlatformForCyber, pricingAt, clientRequestedUsageFields(c, billingChannelMapping, reqModel, ""))
		} else if service.GetOpsOpenAISafety(c) != nil {
			if isUpstreamFailoverError(err) {
				service.ClearOpsOpenAISafety(c)
			} else {
				h.recordGatewayOpenAISafetyIfMarked(c, apiKey, account, reqModel, body)
			}
		}

		// 池委派 OpenAI 网关链的结果按 OpenAI 口径入账（见 submitDelegatedOpenAIUsage）。
		submitDelegatedUsage := func() {
			quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
			if isPoolAttempt {
				quotaPlatform = service.QuotaPlatform(attemptPolicy.AttemptCtx, apiKey)
			}
			h.submitDelegatedOpenAIUsage(c, delegatedOpenAIUsage{
				Result:             delegatedResult,
				APIKey:             apiKey,
				Account:            account,
				Subscription:       subscription,
				QuotaPlatform:      quotaPlatform,
				PricingAt:          pricingAt,
				RequestPayloadHash: service.HashUsageRequestPayload(body),
				ChannelUsageFields: clientRequestedUsageFields(c, billingChannelMapping, reqModel, delegatedResult.UpstreamModel),
				LogComponent:       "handler.gateway.responses",
			})
		}

		// 提交 usage 记录。成功路径与"流中断但 Forward 已观测到 usage 的部分结果"
		// 错误路径共用；failover 错误恒定 result=nil，不会重复计费。
		submitForwardUsage := func(result *service.ForwardResult) {
			logNonStreamDisconnectBilling(c, reqLog, nonStreamDrain, account, result)
			userAgent := c.GetHeader("User-Agent")
			clientIP := ip.GetClientIP(c)
			requestPayloadHash := service.HashUsageRequestPayload(body)
			inboundEndpoint := GetInboundEndpoint(c)
			upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)

			quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
			// 池请求按选中平台计量 user×platform 配额（attempt ctx 携带 resolved
			// 平台）；非池保持准入语义不变。
			if isPoolAttempt {
				quotaPlatform = service.QuotaPlatform(attemptPolicy.AttemptCtx, apiKey)
			}
			sessionID := service.ExtractClientSessionID(c)
			cyberBlocked := service.GetOpsCyberPolicy(c) != nil
			stampForwardRequestedReasoningEffort(
				result,
				service.RequestedReasoningEffortFromContextForModels(c.Request.Context(), result.UpstreamModel, result.Model),
			)
			channelUsageFields := clientRequestedUsageFields(c, billingChannelMapping, reqModel, result.UpstreamModel)
			h.submitUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
				if err := h.gatewayService.RecordUsage(ctx, &service.RecordUsageInput{
					Result:             result,
					QuotaPlatform:      quotaPlatform,
					APIKey:             apiKey,
					User:               apiKey.User,
					Account:            account,
					Subscription:       subscription,
					PricingAt:          pricingAt,
					InboundEndpoint:    inboundEndpoint,
					UpstreamEndpoint:   upstreamEndpoint,
					UserAgent:          userAgent,
					IPAddress:          clientIP,
					RequestPayloadHash: requestPayloadHash,
					CyberBlocked:       cyberBlocked,
					APIKeyService:      h.apiKeyService,
					SessionID:          sessionID,
					ChannelUsageFields: channelUsageFields,
				}); err != nil {
					reqLog.Error("gateway.responses.record_usage_failed",
						zap.Int64("account_id", account.ID),
						zap.Error(err),
					)
				}
			})
		}

		if err != nil {
			var failoverErr *service.UpstreamFailoverError
			if !delegated && service.IsReasoningEffortPolicyDenied(err) {
				respondOpenAIReasoningEffortPolicyError(c, err, func(cc *gin.Context, status int, code, message string) {
					if streamStarted {
						h.handleStreamingAwareError(cc, status, code, message, true)
					} else {
						h.responsesErrorResponse(cc, status, code, message)
					}
				})
				return
			}
			if errors.As(err, &failoverErr) {
				// Can't failover if streaming semantic content was already sent
				if !openAIForwardMayFailover(c, writerSizeBeforeForward, failoverErr) {
					h.handleResponsesFailoverExhausted(c, failoverErr, true)
					return
				}
				// 委派链仅写出过心跳时仍可换号，但响应头已按 SSE 提交，后续错误须走流内错误。
				if c.Writer.Written() {
					streamStarted = true
				}
				action := fs.HandleFailoverError(requestCtx, h.gatewayService, account.ID, account.Platform, account.GetPoolModeRetryCount(), failoverErr)
				switch action {
				case FailoverContinue:
					if h.gatewayService.ShouldClearStickyAccount(account, schedReqModel) {
						stickyGuard.MarkAccountCleared(schedAPIKey.GroupID, account.ID)
					}
					continue
				case FailoverExhausted:
					h.handleResponsesFailoverExhausted(c, fs.LastFailoverErr, streamStarted)
					return
				case FailoverCanceled:
					failoverClientGone(c)
					return
				}
			}
			upstreamErrorAlreadyCommunicated := compositePoolDelegatedForwardErrorAlreadyCommunicated(c, delegated, writerSizeBeforeForward, err)
			wroteFallback := false
			if !upstreamErrorAlreadyCommunicated {
				wroteFallback = h.ensureForwardErrorResponse(c, streamStarted)
			}
			reqLog.Error("gateway.responses.forward_failed",
				zap.Int64("account_id", account.ID),
				zap.Bool("fallback_error_response_written", wroteFallback),
				zap.Bool("upstream_error_response_already_written", upstreamErrorAlreadyCommunicated),
				zap.Error(err),
			)
			// The response is already committed, so the client retries; send that
			// retry through scheduling again instead of back to this account.
			h.gatewayService.ReleaseStickySessionAfterCommittedNoContent(context.WithoutCancel(requestCtx), apiKey.GroupID, selectionSessionHash, account.ID, err)
			// 委派链流中断与 OpenAI handler 同语义：上游已计量的部分 usage 照常入账（#5148）；
			// failover 错误恒定 result=nil，不会重复计费。
			if delegatedResult != nil {
				stickyGuard.MarkServed()
				submitDelegatedUsage()
			} else if result != nil {
				stickyGuard.MarkServed()
				submitForwardUsage(result)
			}
			return
		}

		stickyGuard.MarkServed()
		if stickyGuard.ShouldRefreshOnSuccess(schedAPIKey.GroupID, account.ID) {
			bindCtx, cancelBind := context.WithTimeout(context.WithoutCancel(requestCtx), 5*time.Second)
			replaceable := stickyGuard.ReplaceableAccountIDs(schedAPIKey.GroupID, account.ID, nil)
			if bindErr := h.gatewayService.BindStickySessionUnlessRebound(bindCtx, schedAPIKey.GroupID, selectionSessionHash, account.ID, replaceable); bindErr != nil {
				reqLog.Warn("gateway.responses.bind_sticky_session_failed", zap.Int64("account_id", account.ID), zap.Error(bindErr))
			}
			cancelBind()
		}

		// 6. Record usage
		if delegatedResult != nil {
			submitDelegatedUsage()
		} else {
			submitForwardUsage(result)
		}
		return
	}
}

// responsesErrorResponse writes an error in OpenAI Responses API format.
func (h *GatewayHandler) responsesErrorResponse(c *gin.Context, status int, code, message string) {
	if securityAuditStreamCommitted(c) {
		h.handleStreamingAwareError(c, status, code, message, true)
		return
	}
	c.JSON(status, gin.H{
		"error": gin.H{
			"code":    code,
			"message": message,
		},
	})
}

func (h *GatewayHandler) responsesStreamingAwareError(c *gin.Context, status int, code, message string, streamStarted bool) {
	if streamStarted {
		h.handleStreamingAwareError(c, status, code, message, true)
		return
	}
	h.responsesErrorResponse(c, status, code, message)
}

// handleResponsesFailoverExhausted writes a failover-exhausted error in Responses format.
func (h *GatewayHandler) handleResponsesFailoverExhausted(c *gin.Context, lastErr *service.UpstreamFailoverError, streamStarted bool) {
	if lastErr != nil {
		applyRateLimitRetryAfter(c, lastErr, h.cfg)
	}
	statusCode := http.StatusBadGateway
	if lastErr != nil && lastErr.StatusCode > 0 {
		statusCode = lastErr.StatusCode
	}
	status, code, message := statusCode, "server_error", "All available accounts exhausted"
	if lastErr != nil && lastErr.IsCredentialFailure() {
		status, message = credentialFailoverClientResponse(lastErr)
	} else if lastErr != nil && lastErr.IsOpenAICapacityShed() && strings.TrimSpace(lastErr.ClientMessage) != "" {
		status = lastErr.ClientStatusCode
		if status <= 0 {
			status = http.StatusServiceUnavailable
		}
		message = lastErr.ClientMessage
	} else if lastErr != nil && service.IsOpenAISilentRefusalErrorBody(lastErr.ResponseBody) {
		service.SetOpsUpstreamError(c, statusCode, service.OpenAISilentRefusalClientMessage(), "")
		status, code, message = http.StatusBadGateway, "upstream_error", service.OpenAISilentRefusalClientMessage()
	} else if isClaudeFiveHourFailover(lastErr) {
		setClaudeFiveHourLimitRetryHint(c)
		status, code, message = http.StatusTooManyRequests, "rate_limit_error", claudeFiveHourLimitMessage
	} else if lastErr != nil && statusCode == http.StatusTooManyRequests {
		status, code, message = http.StatusTooManyRequests, "rate_limit_error", "All available accounts are currently rate-limited. Please retry later."
	}
	if streamStarted {
		// A slot-wait heartbeat commits HTTP 200 before any upstream response.
		// In that case a terminal frame is still required; once any semantic or
		// official terminal bytes exist, preserve them without appending a second
		// generic response.failed.
		service.MarkOpsStreamError(c, code, message, status)
		if c != nil && c.Writer != nil && (c.Writer.Size() <= 0 || gatewayStreamHasOnlyHeartbeats(c)) {
			writeResponsesFailedSSE(c, code, "", message)
		}
		return
	}
	h.responsesErrorResponse(c, status, code, message)
}
