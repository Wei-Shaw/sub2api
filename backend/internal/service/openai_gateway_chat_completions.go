package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// The Responses-shaped shortcut forwards a raw body. Strip fields that the
// typed Chat Completions → Responses conversion omits for this upstream.
var cursorResponsesUnsupportedFields = []string{
	"prompt_cache_retention",
	"safety_identifier",
	"metadata",
	"stream_options",
	"stop",
}

// Kimi Chat can append function declarations to the conversation in system
// messages. Responses and Anthropic use a request-level tool list for the
// current generation. Native Chat forwarding keeps the declarations in place.
func parseChatRequestForBridge(body []byte, platform string, req *apicompat.ChatCompletionsRequest) error {
	if err := json.Unmarshal(body, req); err != nil {
		return err
	}
	if platform != PlatformKimi {
		return nil
	}
	// Do not embed *apicompat.ChatCompletionsRequest here: its custom
	// UnmarshalJSON would be promoted onto wire and skip wire.Messages.
	var wire struct {
		Messages []struct {
			apicompat.ChatMessage
			Tools json.RawMessage `json:"tools"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return err
	}
	req.Messages = make([]apicompat.ChatMessage, 0, len(wire.Messages))
	for i, msg := range wire.Messages {
		if msg.Role != "system" || msg.Tools == nil {
			req.Messages = append(req.Messages, msg.ChatMessage)
			continue
		}
		if msg.Content != nil {
			return fmt.Errorf("messages[%d]: Kimi system tools cannot be used with content", i)
		}
		var tools []apicompat.ChatTool
		if err := json.Unmarshal(msg.Tools, &tools); err != nil {
			return fmt.Errorf("messages[%d].tools: %w", i, err)
		}
		for j, tool := range tools {
			if tool.Type != "function" || tool.Function == nil || strings.TrimSpace(tool.Function.Name) == "" {
				return fmt.Errorf("messages[%d].tools[%d]: expected a named function", i, j)
			}
		}
		req.Tools = append(req.Tools, tools...)
	}
	return nil
}

// ForwardAsChatCompletions accepts a Chat Completions request body, converts it
// to OpenAI Responses API format, forwards to the OpenAI upstream, and converts
// the response back to Chat Completions format.
//
// 历史背景：该函数原本对所有 OpenAI 账号无差别走 CC→Responses 转换 + /v1/responses
// 端点——这在 OAuth（ChatGPT 内部 API 仅支持 Responses）和官方 APIKey 账号上是
// 正确的，但 sub2api 接入 DeepSeek/Kimi/GLM 等第三方 OpenAI 兼容上游后假设破裂：
// 这些上游普遍只支持 /v1/chat/completions，无 /v1/responses 端点。
//
// 当前路由策略：
//   - CN 账号以 credentials.api_protocol 为权威；adaptive/chat_completions 入站 Chat
//     直转原生 CC，anthropic 走原生 Anthropic，responses 走 Responses
//   - 其他 APIKey 账号仍按覆盖模式/探测标记分流（详见
//     openai_compat.ShouldUseResponsesAPI）
func (s *OpenAIGatewayService) ForwardAsChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	promptCacheKey string,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	return s.forwardAsChatCompletions(ctx, c, account, body, promptCacheKey, defaultMappedModel, false)
}

func (s *OpenAIGatewayService) forwardAsChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	promptCacheKey string,
	defaultMappedModel string,
	compatPromptCacheTenantIsolated bool,
) (*OpenAIForwardResult, error) {
	rememberOpenCodeInboundBody(c, body)
	beginUpstreamResponseModelObservation(c)
	ClearActualOpenAIUpstreamEndpoint(c)
	if shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
		SetActualOpenAIUpstreamEndpoint(c, "/v1/chat/completions")
	}
	setCodexToolNameReverse(c, nil)
	if _, err := s.prepareCodexAccountIdentitySource(ctx, c, account); err != nil {
		return nil, err
	}

	restrictionResult := s.detectCodexClientRestriction(c, account, body)
	logCodexCLIOnlyDetection(ctx, c, account, getAPIKeyIDFromContext(c), restrictionResult, body)
	if restrictionResult.Enabled && !restrictionResult.Matched {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		MarkResponseCommitted(c)
		writeChatCompletionsError(c, http.StatusForbidden, "forbidden_error", "This account only allows Codex official clients")
		return nil, errors.New("codex_cli_only restriction: only codex official clients are allowed")
	}

	if account.Platform == PlatformGrok {
		if account.IsGrokOAuth() {
			if eligible, reason := grokChatResponsesBridgeEligibility(body); eligible {
				return s.forwardGrokChatCompletionsViaResponses(ctx, c, account, body, promptCacheKey, defaultMappedModel)
			} else {
				logger.L().Debug("grok chat_completions: using raw fallback",
					zap.Int64("account_id", account.ID),
					zap.String("reason", reason),
				)
			}
		}
		return s.forwardAsRawChatCompletions(ctx, c, account, body, defaultMappedModel)
	}

	// Cursor compatibility: some clients send a Responses-shaped body to the
	// /v1/chat/completions URL. Detect it before protocol routing so adaptive
	// accounts never forward the body unchanged to a Chat Completions endpoint.
	isResponsesShape := !gjson.GetBytes(body, "messages").Exists() && gjson.GetBytes(body, "input").Exists()
	inbound := APIProtocolChatCompletions
	if isResponsesShape {
		inbound = APIProtocolResponses
	}
	// 按模型分流与 adaptive 账号按请求体形状处理 Responses 形状入站；其余账号
	// 维持原样把请求体交给所选路径。
	convertResponsesShape := isResponsesShape && (account.routesByModel() || account.IsAdaptiveAPIProtocol())

	// 上游协议统一由 resolveUpstreamProtocol 判定（按模型分流时带上游模型目录）。Anthropic 分流必须先于
	// ShouldUseResponsesAPI：Anthropic 协议账号经 probe 落标
	// openai_responses_supported=false，否则会命中 CC 直转。
	routingModel := upstreamRoutingModel(account, body, defaultMappedModel)
	if account.IsOpenCodeGo() && IsOpenCodeUnsupportedModel(routingModel) {
		return nil, writeOpenCodeUnsupportedModelError(c, false, routingModel)
	}
	switch s.resolveUpstreamProtocolFor(ctx, account, inbound, routingModel) {
	case APIProtocolAnthropic:
		if convertResponsesShape {
			return s.forwardResponsesViaNativeAnthropic(ctx, c, account, body, "")
		}
		// CC 入站经 CC→Responses→Anthropic 转换链直通供应商原生 Anthropic 端点。
		return s.forwardChatCompletionsViaNativeAnthropic(ctx, c, account, body, defaultMappedModel)
	case APIProtocolChatCompletions:
		if convertResponsesShape {
			chatBody, err := s.convertResponsesShapedChatBody(body)
			if err != nil {
				return nil, err
			}
			return s.forwardAsRawChatCompletions(ctx, c, account, chatBody, defaultMappedModel)
		}
		return s.forwardAsRawChatCompletions(ctx, c, account, body, defaultMappedModel)
	}
	// 上游为 Responses（含 adaptive 下 Responses 形状入站且供应商有原生
	// Responses 端点）：走下方 Chat Completions ↔ Responses 转换链。
	SetActualOpenAIUpstreamEndpoint(c, openAIResponsesUpstreamEndpoint)

	startTime := time.Now()

	// 1. Parse Chat Completions request
	var chatReq apicompat.ChatCompletionsRequest
	if err := parseChatRequestForBridge(body, account.Platform, &chatReq); err != nil {
		if account.Platform == PlatformKimi {
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		}
		return nil, fmt.Errorf("parse chat completions request: %w", err)
	}
	originalModel := chatReq.Model
	clientStream := chatReq.Stream

	// 2. Resolve model mapping early so compat prompt_cache_key injection can
	// derive a stable seed from the final upstream model family.
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	if err := validateGPT61CompatRequest(body, upstreamModel); err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}

	promptCacheKey = strings.TrimSpace(promptCacheKey)
	compatPromptCacheInjected := false
	if promptCacheKey == "" && !isResponsesShape && (account.UsesOpenAICodexProtocol() || account.IsOpenAIApiKey()) && shouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
		promptCacheKey = deriveCompatPromptCacheKey(&chatReq, upstreamModel)
		compatPromptCacheInjected = promptCacheKey != ""
		if compatPromptCacheInjected && account.IsOpenAIApiKey() {
			promptCacheKey = isolateOpenAISessionID(getAPIKeyIDFromContext(c), promptCacheKey)
			compatPromptCacheTenantIsolated = true
		}
	}

	// 3. Build the upstream (Responses API) body.
	//
	// Cursor compatibility: some clients (notably Cursor cloud) send Responses
	// API shaped bodies — `input: [...]` with no `messages` field — to the
	// /v1/chat/completions URL. Running those through ChatCompletionsToResponses
	// would silently drop Cursor's `input` array (the struct has no Input field)
	// and produce `input: null`, which Codex upstreams reject with
	// "Invalid type for 'input': expected a string, but got an object".
	//
	// Forward that shape as-is, only rewriting `model`
	// to the resolved upstream model. The downstream codex OAuth transform will
	// still normalize store/stream/instructions/etc.
	var (
		responsesReq  *apicompat.ResponsesRequest
		responsesBody []byte
		err           error
	)
	if isResponsesShape {
		responsesBody, err = sjson.SetBytes(body, "model", upstreamModel)
		if err != nil {
			return nil, fmt.Errorf("rewrite model in responses-shape body: %w", err)
		}
		// Strip Responses API parameters that no Codex upstream accepts.
		// Because this branch forwards the raw body (the normal path rebuilds
		// it from ChatCompletionsRequest and drops unknown fields naturally),
		// we must filter these fields explicitly here — otherwise the upstream
		// rejects the request with "Unsupported parameter: ...".
		for _, field := range cursorResponsesUnsupportedFields {
			if stripped, derr := sjson.DeleteBytes(responsesBody, field); derr == nil {
				responsesBody = stripped
			}
		}
		var normalizedServiceTier string
		responsesBody, normalizedServiceTier, err = normalizeResponsesBodyServiceTier(responsesBody)
		if err != nil {
			return nil, fmt.Errorf("normalize service_tier in responses-shape body: %w", err)
		}
		// Minimal stub populated from the raw body so downstream billing
		// propagation (ServiceTier, ReasoningEffort) keeps working.
		responsesReq = &apicompat.ResponsesRequest{
			Model:       upstreamModel,
			ServiceTier: normalizedServiceTier,
		}
		if effort := gjson.GetBytes(responsesBody, "reasoning.effort").String(); effort != "" {
			responsesReq.Reasoning = &apicompat.ResponsesReasoning{Effort: effort}
		}
	} else {
		// Normal path: convert Chat Completions → Responses.
		// ChatCompletionsToResponses always sets Stream=true (upstream always streams).
		chatReq.Model = upstreamModel
		responsesReq, err = chatCompletionsToResponses(s.cfg, &chatReq)
		if err != nil {
			writeChatInputAudioValidationError(c, err)
			return nil, fmt.Errorf("convert chat completions to responses: %w", err)
		}
		responsesReq.Model = upstreamModel
		normalizeResponsesRequestServiceTier(responsesReq)
		responsesBody, err = json.Marshal(responsesReq)
		if err != nil {
			return nil, fmt.Errorf("marshal responses request: %w", err)
		}
		// responsesReq lives until billing after the stream; only its scalar
		// fields are read from here on, so drop the body-sized input.
		responsesReq.Input = nil
	}

	logFields := []zap.Field{
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", clientStream),
		zap.Bool("responses_shape", isResponsesShape),
	}
	if compatPromptCacheInjected {
		logFields = append(logFields,
			zap.Bool("compat_prompt_cache_key_injected", true),
			zap.String("compat_prompt_cache_key_sha256", hashSensitiveValueForLog(promptCacheKey)),
		)
	}
	logger.L().Debug("openai chat_completions: model mapping applied", logFields...)

	responsesLite := account.IsOpenAI() && c != nil && c.Request != nil && isOpenAIResponsesLiteHeader(c.GetHeader(responsesLiteHeader))
	if responsesLite {
		liteBody, changed, liteErr := normalizeOpenAIResponsesLitePayloadForAccount(responsesBody, account)
		if liteErr != nil {
			param := "tools"
			var validationErr *openAIResponsesLiteValidationError
			if errors.As(liteErr, &validationErr) {
				param = validationErr.param
			}
			setOpsUpstreamError(c, http.StatusBadRequest, liteErr.Error(), "")
			if gatewaySSEStarted(c) {
				writeGatewayCCError(c, http.StatusBadRequest, "invalid_request_error", liteErr.Error())
			} else {
				MarkResponseCommitted(c)
				c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{
					"type": "invalid_request_error", "message": liteErr.Error(), "param": param,
				}})
			}
			return nil, liteErr
		}
		if changed {
			responsesBody = liteBody
		}
	}

	if account.UsesOpenAICodexProtocol() {
		var reqBody map[string]any
		if err := json.Unmarshal(responsesBody, &reqBody); err != nil {
			return nil, fmt.Errorf("unmarshal for codex transform: %w", err)
		}
		isJSONObjectFormat := strings.EqualFold(strings.TrimSpace(gjson.GetBytes(responsesBody, "text.format.type").String()), "json_object")
		codexResult := applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{
			SkipDefaultInstructions:             !isResponsesShape,
			OmitPromotedSystemMessagesFromInput: !isResponsesShape && !isJSONObjectFormat,
			ResponsesLite:                       responsesLite,
		})
		if codexResult.Error != nil {
			MarkResponseCommitted(c)
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", codexResult.Error.Error())
			return nil, codexResult.Error
		}
		setCodexToolNameReverse(c, codexResult.ToolNameReverse)
		if !isResponsesShape {
			ensureCodexOAuthInstructionsField(reqBody)
		}
		if codexResult.NormalizedModel != "" {
			upstreamModel = codexResult.NormalizedModel
		}
		if codexResult.PromptCacheKey != "" {
			promptCacheKey = codexResult.PromptCacheKey
		} else if promptCacheKey != "" {
			reqBody["prompt_cache_key"] = promptCacheKey
		}
		applyCodexAccountIdentityClientMetadataMap(reqBody, codexAccountIdentitySource(c, account), getAPIKeyIDFromContext(c), codexClientSessionID(c))
		responsesBody, err = json.Marshal(reqBody)
		if err != nil {
			return nil, fmt.Errorf("remarshal after codex transform: %w", err)
		}
	}
	// Codex transforms may normalize the model after the initial mapping pass;
	// record the final slug immediately before policy/auth/upstream dispatch.
	SetOpsUpstreamModel(c, upstreamModel)

	if account.Type == AccountTypeAPIKey {
		if trimmedKey := strings.TrimSpace(promptCacheKey); trimmedKey != "" {
			var reqBody map[string]any
			if err := json.Unmarshal(responsesBody, &reqBody); err != nil {
				return nil, fmt.Errorf("unmarshal for prompt cache key injection: %w", err)
			}
			if existing, ok := reqBody["prompt_cache_key"].(string); !ok || strings.TrimSpace(existing) == "" {
				reqBody["prompt_cache_key"] = trimmedKey
				responsesBody, err = json.Marshal(reqBody)
				if err != nil {
					return nil, fmt.Errorf("remarshal after prompt cache key injection: %w", err)
				}
			}
		}
	}

	// 4b. Apply post-mapping GPT-6.3 Persistent ceiling, sampling cleanup, and OpenAI fast policy.
	if cappedBody, changed, policyErr := enforceOpenAIGPT63PersistentCeilingFromContext(ctx, account, upstreamModel, responsesBody); policyErr != nil {
		if IsReasoningEffortPolicyDenied(policyErr) {
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
			writeChatCompletionsError(c, http.StatusForbidden, "permission_error", policyErr.Error())
		}
		return nil, policyErr
	} else if changed {
		responsesBody = cappedBody
		if responsesReq != nil && responsesReq.Reasoning != nil {
			responsesReq.Reasoning.Effort = gjson.GetBytes(responsesBody, "reasoning.effort").String()
		}
	}
	responsesBody, _, err = normalizeGPT6ResponsesSampling(responsesBody, upstreamModel)
	if err != nil {
		return nil, err
	}
	updatedBody, policyErr := s.applyOpenAIFastPolicyToBody(ctx, account, upstreamModel, responsesBody)
	if policyErr != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(policyErr, &blocked) {
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
			writeChatCompletionsError(c, http.StatusForbidden, "permission_error", blocked.Message)
		}
		return nil, policyErr
	}
	responsesBody = updatedBody
	responsesReq.ServiceTier = normalizedOpenAIServiceTierValue(gjson.GetBytes(responsesBody, "service_tier").String())

	// Ollama Cloud 原生 Responses 出站 clamp：与 /v1/responses 入站路径（Forward）同一
	// 判据（实际 Responses 上游为 ollama.com + 映射后的出站模型为 DeepSeek 系），在此
	// 转换路径（Chat Completions 入站 → Responses 出站）独立补齐，模型映射与服务层
	// 改写全部完成后、构建上游请求前最后一次改写 body。
	responsesBody = ollamaCloudClampResponsesMaxOutputTokensBody(account, upstreamModel, responsesBody)

	// 5. Get access token
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	// 6 & 7. Build and send upstream request, retrying boundedly if the upstream
	// explicitly rejects a Responses-level field (e.g. max_output_tokens on a
	// legacy Codex/OpenAI upstream).
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	rejectedFieldRetryState := openAIResponsesRejectedFieldRetryStateForRequest(c, responsesBody)
	var (
		resp              *http.Response
		cancelUpstream    = func() {}
		respBody          []byte
		upstreamMsg       string
		completeErrorBody bool
		errBodyRead       bool
	)
	defer func() {
		cancelUpstream()
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()
	for {
		upstreamCtx, releaseUpstreamCtx, linked := openAIHTTPUpstreamContext(ctx, account)
		attemptCancel := func() {}
		if linked {
			attemptCancel = releaseUpstreamCtx
		} else if clientStream {
			upstreamCtx, attemptCancel = context.WithCancel(upstreamCtx)
		}
		upstreamReq, buildErr := s.buildUpstreamRequest(upstreamCtx, c, account, responsesBody, token, true, promptCacheKey, false)
		if !linked {
			releaseUpstreamCtx()
		}
		if buildErr != nil {
			attemptCancel()
			return nil, fmt.Errorf("build upstream request: %w", buildErr)
		}

		if promptCacheKey != "" {
			apiKeyID := getAPIKeyIDFromContext(c)
			sessionKey := promptCacheKey
			if !compatPromptCacheTenantIsolated {
				sessionKey = isolateOpenAIUpstreamSessionID(apiKeyID, codexAccountIdentitySource(c, account), promptCacheKey)
			}
			upstreamReq.Header.Set("session_id", generateSessionUUID(sessionKey))
		}

		attemptResp, doErr := s.doOpenAIUpstream(upstreamReq, proxyURL, account)
		if doErr != nil {
			attemptCancel()
			if attemptResp != nil && attemptResp.Body != nil {
				_ = attemptResp.Body.Close()
			}
			if openAIDownstreamGone(ctx, account) {
				return nil, newOpenAIDeliveryError(ctx, OpenAIDeliveryPhaseBeforeHeaders, doErr)
			}
			return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, doErr, false)
		}
		if attemptResp.StatusCode == http.StatusBadRequest {
			errBody, errMsg, complete := s.readOpenAIUpstreamErrorWithCompleteness(attemptResp)
			retryBody, reason, changed, retryErr := normalizeOpenAIResponsesRejectedFieldRetryBody(attemptResp.StatusCode, responsesBody, errBody)
			if retryErr != nil {
				attemptCancel()
				_ = attemptResp.Body.Close()
				return nil, fmt.Errorf("normalize chat completions rejected Responses field retry body: %w", retryErr)
			}
			if changed && rejectedFieldRetryState.Allow(retryBody) {
				attemptCancel()
				_ = attemptResp.Body.Close()
				responsesBody = retryBody
				logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying chat completions Responses request after %s (account: %s)", reason, account.Name)
				continue
			}
			respBody = errBody
			upstreamMsg = errMsg
			completeErrorBody = complete
			errBodyRead = true
		}
		resp = attemptResp
		cancelUpstream = attemptCancel
		break
	}

	// 8. Handle error response with failover
	if resp.StatusCode >= 400 {
		if !errBodyRead {
			respBody, upstreamMsg, completeErrorBody = s.readOpenAIUpstreamErrorWithCompleteness(resp)
		}
		if !agentIdentityTaskRecoveryWasTried(ctx) && s.isAgentIdentityAccount(ctx, account) && isAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, respBody) {
			expectedTaskID := account.GetCredential("task_id")
			if err := s.recoverAgentIdentityTask(ctx, account, expectedTaskID); err != nil {
				return nil, fmt.Errorf("agent identity task recovery failed: %w", err)
			}
			return s.forwardAsChatCompletions(markAgentIdentityTaskRecoveryTried(ctx), c, account, body, promptCacheKey, defaultMappedModel, compatPromptCacheTenantIsolated)
		}
		if account.Type == AccountTypeAPIKey &&
			!account.routesByModel() &&
			openai_compat.ResolveResponsesSupport(account.Extra) == openai_compat.ResponsesSupportUnknown &&
			!isResponsesEndpointSupportedByStatus(resp.StatusCode) {
			logger.L().Info("openai chat_completions: /responses unsupported, falling back to raw chat completions",
				zap.Int64("account_id", account.ID),
				zap.Int("upstream_status", resp.StatusCode),
				zap.String("upstream_message", upstreamMsg),
			)
			return s.forwardAsRawChatCompletionsWithStartTime(ctx, c, account, body, defaultMappedModel, startTime)
		}
		responsesMode, _ := account.Extra[openai_compat.ExtraKeyResponsesMode].(string)
		if account.IsOpenAIApiKey() &&
			openai_compat.NormalizeResponsesSupportMode(responsesMode) == openai_compat.ResponsesSupportModeAuto &&
			openai_compat.ResolveResponsesSupport(account.Extra) == openai_compat.ResponsesSupportYes &&
			!isResponsesShape &&
			(ctx == nil || ctx.Err() == nil) &&
			(c.Request == nil || c.Request.Context().Err() == nil) &&
			!IsResponseCommitted(c) &&
			!openAIStreamClientOutputStarted(c, false) &&
			completeErrorBody &&
			isConvertedResponsesInputStringRejection(resp.StatusCode, respBody) {
			logger.L().Info("openai chat_completions: structured Responses input rejected, falling back to raw chat completions",
				zap.Int64("account_id", account.ID),
				zap.Int("upstream_status", resp.StatusCode),
			)
			return s.forwardAsRawChatCompletionsWithStartTime(ctx, c, account, body, defaultMappedModel, startTime)
		}
		if foErr := s.failoverOpenAIUpstreamHTTPError(ctx, c, account, resp, respBody, upstreamMsg, upstreamModel); foErr != nil {
			return nil, foErr
		}
		return s.handleChatCompletionsErrorResponse(resp, c, account, billingModel)
	}

	// 9. Handle normal response
	var result *OpenAIForwardResult
	var handleErr error
	if clientStream {
		result, handleErr = s.handleChatStreamingResponse(resp, c, account, originalModel, billingModel, upstreamModel, startTime, len(body))
	} else {
		result, handleErr = s.handleChatBufferedStreamingResponse(resp, c, account, originalModel, billingModel, upstreamModel, startTime)
	}
	stampOpenAIResponsesUpstreamEndpoint(c, result)

	// cyber_policy：标记已设、error 已按 Chat Completions 格式发给客户端。丢弃 result、
	// 返回哨兵，使 handler 落入 tokens=0 免费用量行（对齐 /v1/responses），不计费、不 failover。
	if GetOpsCyberPolicy(c) != nil {
		if handleErr == nil {
			handleErr = errOpenAICyberPolicyForwarded
		}
		return nil, handleErr
	}

	// Propagate ServiceTier and ReasoningEffort to result for billing.
	// 计费 tier 优先采用上游回显值；上游未回显时回退到最终出站 body（经过
	// fast policy filter/force 之后）里的 tier，policy filter 删掉字段后不再
	// 按原请求 Fast 计费。
	if result != nil && account.IsOpenAI() {
		if handleErr == nil {
			result.ResponseOutcome = ResponseOutcomeWritten
		} else if outcome, outErr, ok := openAIHTTPErrorOutcome(c, account, handleErr, &result.Usage); ok {
			result.ResponseOutcome = outcome
			result.ClientDisconnect = outcome == ResponseOutcomeClientCancelled || outcome == ResponseOutcomeWriteFailed
			handleErr = outErr
		}
	}
	if handleErr == nil && result != nil {
		if tier := resolvedOpenAIUpstreamServiceTier(c, extractOpenAIServiceTierFromBody(responsesBody)); tier != nil {
			result.ServiceTier = tier
		}
		if responsesReq.Reasoning != nil && responsesReq.Reasoning.Effort != "" {
			re := responsesReq.Reasoning.Effort
			result.ReasoningEffort = &re
		}
	}

	// Extract and save Codex usage snapshot from response headers (for OAuth accounts).
	// 排除 spark 影子:其 codex_* 仅由 QueryUsage(/wham/usage bengalfox)更新(外审第7轮 P1)。
	if handleErr == nil && account.Type == AccountTypeOAuth && !account.IsShadow() {
		if snapshot := ParseCodexRateLimitHeaders(resp.Header); snapshot != nil {
			s.updateCodexUsageSnapshot(ctx, account.ID, snapshot)
		}
	} else if handleErr == nil && account.IsShadow() && account.ParentAccountID != nil {
		notifyOpenAIAutoReset(*account.ParentAccountID)
	}

	return result, handleErr
}

var responsesInputStringValidationError = regexp.MustCompile(`^['"]loc['"]\s*:\s*\(\s*['"]body['"]\s*,\s*['"]input['"]\s*,\s*['"]str['"]\s*\)$`)
var responsesStringValidationMessage = regexp.MustCompile(`^['"]msg['"]\s*:\s*['"]Input should be a valid string['"]$`)
var responsesStringValidationType = regexp.MustCompile(`^['"]type['"]\s*:\s*['"]string_type['"]$`)
var responsesValidationErrors = regexp.MustCompile(`(?s)^([1-9][0-9]*) validation errors?(?: for [^\r\n:]+)?:\s*(\[.*\])$`)
var responsesInvalidInputTypeMessage = regexp.MustCompile(`(?i)^(?:Invalid type for ['"]input['"]:\s*)?Expected a string(?: for input)?, but got an (?:array|object) instead\.?$`)

func isResponsesInputStringValidationMessage(message string) bool {
	match := responsesValidationErrors.FindStringSubmatch(strings.TrimSpace(message))
	if match == nil {
		return false
	}
	entries, ok := splitResponsesValidationFields(match[2][1 : len(match[2])-1])
	count, err := strconv.Atoi(match[1])
	if !ok || err != nil || count != len(entries) {
		return false
	}
	matched := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry, "{") || !strings.HasSuffix(entry, "}") {
			return false
		}
		fields, ok := splitResponsesValidationFields(entry[1 : len(entry)-1])
		if !ok {
			return false
		}
		location, message, stringType := false, false, false
		keys := make(map[string]bool, len(fields))
		for _, field := range fields {
			key, value, found := strings.Cut(field, ":")
			key = strings.TrimSpace(key)
			if !found || len(key) < 3 || (key[0] != '\'' && key[0] != '"') || key[len(key)-1] != key[0] || strings.TrimSpace(value) == "" || keys[key[1:len(key)-1]] {
				return false
			}
			keys[key[1:len(key)-1]] = true
			location = location || responsesInputStringValidationError.MatchString(field)
			message = message || responsesStringValidationMessage.MatchString(field)
			stringType = stringType || responsesStringValidationType.MatchString(field)
		}
		matched = matched || (location && message && stringType)
	}
	return matched
}

func splitResponsesValidationFields(value string) ([]string, bool) {
	var fields []string
	var brackets []byte
	var quote byte
	escaped := false
	start := 0
	for index := 0; index < len(value); index++ {
		character := value[index]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if character == '\\' {
				escaped = true
			} else if character == quote {
				quote = 0
			}
			continue
		}
		switch character {
		case '\'', '"':
			quote = character
		case '{', '[', '(':
			brackets = append(brackets, character)
		case '}', ']', ')':
			if len(brackets) == 0 {
				return nil, false
			}
			opening := brackets[len(brackets)-1]
			if (character == '}' && opening != '{') || (character == ']' && opening != '[') || (character == ')' && opening != '(') {
				return nil, false
			}
			brackets = brackets[:len(brackets)-1]
		case ',':
			if len(brackets) == 0 {
				field := strings.TrimSpace(value[start:index])
				if field == "" {
					return nil, false
				}
				fields = append(fields, field)
				start = index + 1
			}
		}
	}
	if quote != 0 || len(brackets) != 0 {
		return nil, false
	}
	if field := strings.TrimSpace(value[start:]); field != "" {
		fields = append(fields, field)
	}
	return fields, len(fields) > 0
}

func isConvertedResponsesInputStringRejection(status int, responseBody []byte) bool {
	if status != http.StatusBadRequest || !json.Valid(responseBody) {
		return false
	}
	envelope := gjson.ParseBytes(responseBody)
	for _, object := range []gjson.Result{envelope, envelope.Get("error")} {
		if !object.IsObject() {
			return false
		}
		keys := make(map[string]bool)
		unambiguous := true
		object.ForEach(func(key, value gjson.Result) bool {
			name := key.String()
			if keys[name] {
				unambiguous = false
				return false
			}
			keys[name] = true
			switch name {
			case "usage", "output", "output_text", "choices", "tool_calls", "response", "status", "incomplete_details":
				unambiguous = false
			case "code":
				code := strings.ToLower(strings.TrimSpace(value.String()))
				unambiguous = code == "" || code == "invalid_type" || code == "invalid_request_error"
			case "param":
				param := strings.ToLower(strings.TrimSpace(value.String()))
				unambiguous = param == "" || param == "input"
			case "type":
				errorType := strings.ToLower(strings.TrimSpace(value.String()))
				unambiguous = errorType == "" || errorType == "invalid_type" || errorType == "invalid_request_error"
			}
			return unambiguous
		})
		if !unambiguous {
			return false
		}
	}
	message := gjson.GetBytes(responseBody, "error.message").String()
	if isResponsesInputStringValidationMessage(message) {
		return true
	}
	code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(responseBody, "error.code").String()))
	typ := strings.ToLower(strings.TrimSpace(gjson.GetBytes(responseBody, "error.type").String()))
	if code != "invalid_type" && typ != "invalid_type" {
		return false
	}
	param := strings.ToLower(strings.TrimSpace(gjson.GetBytes(responseBody, "error.param").String()))
	if param != "input" {
		return false
	}
	message = strings.ToLower(strings.TrimSpace(message))
	return responsesInvalidInputTypeMessage.MatchString(message)
}

func normalizeResponsesRequestServiceTier(req *apicompat.ResponsesRequest) {
	if req == nil {
		return
	}
	req.ServiceTier = normalizedOpenAIServiceTierValue(req.ServiceTier)
}

func normalizeResponsesBodyServiceTier(body []byte) ([]byte, string, error) {
	if len(body) == 0 {
		return body, "", nil
	}
	rawServiceTier := gjson.GetBytes(body, "service_tier").String()
	if rawServiceTier == "" {
		return body, "", nil
	}
	normalizedServiceTier := normalizedOpenAIServiceTierValue(rawServiceTier)
	if normalizedServiceTier == "" {
		trimmed, err := sjson.DeleteBytes(body, "service_tier")
		return trimmed, "", err
	}
	if normalizedServiceTier == rawServiceTier {
		return body, normalizedServiceTier, nil
	}
	trimmed, err := sjson.SetBytes(body, "service_tier", normalizedServiceTier)
	return trimmed, normalizedServiceTier, err
}

func normalizedOpenAIServiceTierValue(raw string) string {
	normalized := normalizeOpenAIServiceTier(raw)
	if normalized == nil {
		return ""
	}
	return *normalized
}

func openAICompatFailedResponseMessage(resp *apicompat.ResponsesResponse) string {
	if resp == nil || resp.Error == nil {
		return ""
	}
	return strings.TrimSpace(resp.Error.Message)
}

// handleChatCompletionsErrorResponse reads an upstream error and returns it in
// OpenAI Chat Completions error format.
func (s *OpenAIGatewayService) handleChatCompletionsErrorResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	requestedModel ...string,
) (*OpenAIForwardResult, error) {
	return s.handleCompatErrorResponse(resp, c, account, writeChatCompletionsError, requestedModel...)
}

// handleChatBufferedStreamingResponse reads all Responses SSE events from the
// upstream, finds the terminal event, converts to a Chat Completions JSON
// response, and writes it to the client.
func (s *OpenAIGatewayService) handleChatBufferedStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	var downstreamCtx context.Context
	var firstOutput *openAIFirstOutputObserver
	if account != nil && account.IsOpenAI() && c != nil && c.Request != nil {
		downstreamCtx = c.Request.Context()
		firstOutput = newOpenAIFirstOutputObserver(resp.Body, startTime)
		resp.Body = firstOutput
	}
	finalResponse, usage, acc, priorModels, terminalEventType, terminalRawPayload, imageCounter, err := s.readOpenAICompatBufferedTerminalWithImages(resp, c, account, "openai chat_completions buffered", requestID, downstreamCtx)
	failedWithUsage := func(failure error) (*OpenAIForwardResult, error) {
		if account == nil || !account.IsOpenAI() || !openAIUsageHasTokens(&usage) {
			return nil, failure
		}
		partial := &OpenAIForwardResult{
			RequestID: requestID, UpstreamHeaders: resp.Header, Usage: usage,
			Model: originalModel, BillingModel: billingModel, UpstreamModel: upstreamModel,
			Duration: time.Since(startTime), FirstTokenMs: firstOutput.FirstOutputMs(),
			ResponseOutcome:               ResponseOutcomeUpstreamFailed,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
		}
		applyOpenAIImageOutputsToResult(partial, imageCounter)
		return classifyOpenAIHTTPPartialFailure(c, account, partial, failure)
	}
	if err != nil {
		if openAIDownstreamGone(downstreamCtx, account) {
			deliveryErr := newOpenAIDeliveryError(downstreamCtx, OpenAIDeliveryPhaseBuffering, err)
			if !openAIUsageHasTokens(&usage) {
				return nil, deliveryErr
			}
			return &OpenAIForwardResult{
				RequestID: requestID, UpstreamHeaders: resp.Header, Usage: usage,
				Model: originalModel, BillingModel: billingModel, UpstreamModel: upstreamModel,
				Duration: time.Since(startTime), FirstTokenMs: firstOutput.FirstOutputMs(),
				ResponseOutcome: deliveryErr.Outcome, ClientDisconnect: true,
				UpstreamResponseModel:         observedUpstreamResponseModel(c),
				UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
				UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			}, deliveryErr
		}
		return failedWithUsage(s.newOpenAICompatBufferedReadFailoverError(c, account, resp, requestID, err, upstreamModel))
	}

	if finalResponse == nil {
		writeChatCompletionsError(c, http.StatusBadGateway, "api_error", "Upstream stream ended without a terminal response event")
		return failedWithUsage(fmt.Errorf("upstream stream ended without terminal event"))
	}
	observer := upstreamResponseModelObserverFromContext(c)
	if observer == nil {
		observer = beginUpstreamResponseModelObservation(c)
	}
	priorModels.apply(observer)
	observer.Observe(finalResponse.Model, true)
	observer.ObserveServiceTier(finalResponse.ServiceTier, true)
	if strings.TrimSpace(finalResponse.Status) == "failed" {
		payload := terminalRawPayload
		if len(payload) == 0 {
			payload, _ = json.Marshal(gin.H{"type": "response.failed", "response": finalResponse})
		}
		// cyber_policy 致命不可重试：不 failover，以 Chat Completions 错误格式回写（F4），
		// 标记供 handler 事后写风控/邮件/tokens=0 用量行。
		if hit, code, msg := detectOpenAICyberPolicy(payload); hit {
			MarkOpsCyberPolicy(c, CyberPolicyMark{
				Code:           code,
				Message:        msg,
				Body:           truncateString(string(payload), 4096),
				UpstreamStatus: http.StatusOK,
				UpstreamInTok:  usage.InputTokens,
				UpstreamOutTok: usage.OutputTokens,
			})
			clientMsg := msg
			if clientMsg == "" {
				clientMsg = "Request blocked by upstream cyber-security policy"
			}
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", clientMsg)
			return nil, fmt.Errorf("openai cyber_policy: %s", msg)
		}
		message := openAICompatFailedResponseMessage(finalResponse)
		safeguardHit := isClaudeSafeguardForAccount(account, http.StatusOK, payload, originalModel, billingModel, upstreamModel)
		shouldFailover := false
		if !safeguardHit {
			shouldFailover = openAIStreamFailedEventShouldFailover(payload, message)
			if strings.TrimSpace(terminalEventType) == "error" {
				shouldFailover = openAIStreamErrorEventShouldFailover(payload, message)
			}
		}
		if shouldFailover {
			failoverErr := s.newOpenAIStreamFailoverErrorWithModel(c, account, false, requestID, payload, message, upstreamModel, resp.Header)
			if account != nil && account.IsOpenAI() && openAIUsageHasTokens(&usage) {
				return &OpenAIForwardResult{
					RequestID: requestID, UpstreamHeaders: resp.Header, Usage: usage,
					Model: originalModel, BillingModel: billingModel, UpstreamModel: upstreamModel,
					Duration: time.Since(startTime),
				}, failoverErr
			}
			return nil, failoverErr
		}
		if !MarkClaudeSafeguardErrorForAccount(c, account, http.StatusOK, payload, nil, originalModel, billingModel, upstreamModel) {
			MarkOpenAIUpstreamSafetyEvent(c, http.StatusOK, payload, resp.Header.Get("x-request-id"))
		}
		// response.failed 到达在 HTTP 200 SSE 流上，无真实 HTTP 错误码；统一走语义
		// 状态推断 + body 归一化（与 /v1/responses 路径一致），使按错误码配置的规则可命中。
		if status, errType, errMsg, matched := applyOpenAIStreamFailedErrorPassthroughRule(
			c, account.Platform, payload, message,
		); matched {
			message = s.recordOpenAIStreamUpstreamError(c, account, false, requestID, "http_error", payload, message)
			if errMsg == "" {
				errMsg = message
			}
			MarkResponseCommitted(c)
			writeChatCompletionsError(c, status, errType, errMsg)
			return failedWithUsage(fmt.Errorf("upstream response failed (passthrough): %s", errMsg))
		}
		if isOpenAIStreamDeterministicClientError(payload, message) {
			clientMsg := s.sanitizeOpenAICompatClientErrorMessage(c, account, message)
			MarkOpsRequestScopedError(c, openAIUpstreamClientErrorFallbackType)
			setOpsUpstreamError(c, http.StatusBadRequest, clientMsg, "")
			MarkResponseCommitted(c)
			writeChatCompletionsError(c, http.StatusBadRequest, openAIUpstreamClientErrorFallbackType, clientMsg)
			return nil, fmt.Errorf("upstream response failed: %s", clientMsg)
		}
		message = s.recordOpenAIStreamUpstreamError(c, account, false, requestID, "http_error", payload, message)
		writeChatCompletionsError(c, http.StatusBadGateway, "upstream_error", message)
		return failedWithUsage(fmt.Errorf("upstream response failed: %s", message))
	}
	if strings.TrimSpace(finalResponse.Status) == "completed" {
		logOpenAISuccessMissingUsage(c.Request.Context(), c, account, resp, &usage, "response.completed", false)
	}

	if requiresBillableGrokChatUsage(account, billingModel, upstreamModel, finalResponse.Model) && !hasBillableGrokChatUsage(usage) {
		upstreamRequestID := firstNonEmpty(requestID, resp.Header.Get("xai-request-id"))
		return nil, newGrokMissingUsageFailoverError(c, account, upstreamRequestID)
	}

	// When the terminal event has an empty output array, reconstruct from
	// accumulated delta events so the client receives the full content.
	acc.SupplementResponseOutput(finalResponse)
	MarkOpenAIResponsesStructRefusal(c, finalResponse, resp.Header.Get("x-request-id"))

	chatResp := apicompat.ResponsesToChatCompletions(finalResponse, originalModel)

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	// 非流式响应必须为标准 JSON。上游被强制流式，其响应头 Content-Type 为
	// text/event-stream，会经 WriteFilteredHeaders 透传进来；而 c.JSON 走 Gin 的
	// writeContentType 仅在头不存在时才设置，无法覆盖。这里显式 Set 强制改回 JSON，
	// 否则下游"看头判流式"的中间层（如 new-api）会把本应聚合的 JSON 当成 SSE 处理。
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	var deliveryErr error
	if account != nil && account.IsOpenAI() {
		payload, marshalErr := json.Marshal(chatResp)
		if marshalErr != nil {
			return nil, fmt.Errorf("marshal chat completions response: %w", marshalErr)
		}
		_, deliveryErr = deliverOpenAIBufferedResponse(c.Request.Context(), c, http.StatusOK, "application/json; charset=utf-8", payload)
	} else {
		c.JSON(http.StatusOK, chatResp)
	}

	result := &OpenAIForwardResult{
		RequestID:                     requestID,
		UpstreamHeaders:               resp.Header,
		Usage:                         usage,
		Model:                         originalModel,
		BillingModel:                  billingModel,
		UpstreamModel:                 upstreamModel,
		UpstreamResponseModel:         observedUpstreamResponseModel(c),
		UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
		UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
		Stream:                        false,
		Duration:                      time.Since(startTime),
		FirstTokenMs:                  firstOutput.FirstOutputMs(),
	}
	applyOpenAIImageOutputsToResult(result, imageCounter)
	// Grok chat bridge: bill native search tools found in the terminal Responses body.
	if account != nil && account.IsGrok() && finalResponse != nil {
		if body, err := json.Marshal(finalResponse); err == nil {
			if n := countGrokNativeSearchCallsFromJSONBytes(body); n > 0 {
				result.SearchCount = n
			}
		}
	}
	return result, deliveryErr
}

func (s *OpenAIGatewayService) newOpenAICompatBufferedReadFailoverError(
	c *gin.Context,
	account *Account,
	resp *http.Response,
	requestID string,
	err error,
	upstreamModel string,
) error {
	var readErr *openAICompatBufferedReadError
	if !errors.As(err, &readErr) || readErr == nil {
		return err
	}
	var requestContext context.Context
	if c != nil && c.Request != nil {
		requestContext = c.Request.Context()
	}
	if !isOpenAIUpstreamStreamReadFailure(readErr.cause, requestContext) {
		return err
	}
	var responseHeaders http.Header
	if resp != nil {
		responseHeaders = resp.Header
	}
	return s.newOpenAIStreamReadFailoverError(c, account, responseHeaders, requestID, readErr.cause, upstreamModel)
}

// newOpenAIStreamReadFailoverError converts a pre-output upstream read failure
// into a failover error that keeps the stable client code for exhaustion.
func (s *OpenAIGatewayService) newOpenAIStreamReadFailoverError(
	c *gin.Context,
	account *Account,
	responseHeaders http.Header,
	requestID string,
	cause error,
	upstreamModel string,
) *UpstreamFailoverError {
	code, message := classifyOpenAIUpstreamStreamReadError(cause)
	payload, _ := json.Marshal(gin.H{
		"error": gin.H{
			"type":    "upstream_error",
			"code":    code,
			"message": message,
		},
	})
	failoverErr := s.newOpenAIStreamFailoverErrorWithModel(c, account, false, requestID, payload, message, upstreamModel, responseHeaders)
	// 保留稳定错误码，确保重试耗尽后客户端和错误透传规则仍能识别传输故障。
	failoverErr.ResponseBody = payload
	failoverErr.StreamReadErrorCode = code
	failoverErr.ClientMessage = message
	return failoverErr
}

// handleChatStreamingResponse reads Responses SSE events from upstream,
// converts each to Chat Completions SSE chunks, and writes them to the client.
func (s *OpenAIGatewayService) handleChatStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	startTime time.Time,
	requestBodyLen int,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")
	writeStreamHeaders := s.newStreamHeaderWriter(c, resp.Header)

	state := apicompat.NewResponsesEventToChatState()
	state.Model = originalModel
	state.XAIServerSideSearch = account != nil && account.IsGrok()
	// 网关作为计费链路的一环，不能把下游 usage 输出绑定到客户端是否显式请求。
	// raw Chat Completions 直转路径已经强制透出 usage，这里保持同样行为，避免级联代理计费为 0。
	state.IncludeUsage = true

	var usage OpenAIUsage
	var firstTokenMs *int
	firstChunk := true
	clientDisconnected := false
	clientOutputStarted := false
	pendingSSE := make([]string, 0, 4)
	refusalDetector := newOpenAIChatSilentRefusalDetector(requestBodyLen)
	var streamFailoverErr *UpstreamFailoverError
	var streamNonFailoverErr error
	// GPT streams stop generation on the first downstream failure instead of
	// draining for billing; other vendors keep the legacy drain.
	abortOnDelivery := account != nil && account.IsOpenAI()
	var deliveryErr *OpenAIDeliveryError
	markClientGone := func(cause error) {
		clientDisconnected = true
		if !abortOnDelivery || deliveryErr != nil {
			return
		}
		phase := OpenAIDeliveryPhaseBuffering
		if clientOutputStarted {
			phase = OpenAIDeliveryPhaseStreaming
		}
		deliveryErr = newOpenAIDeliveryError(c.Request.Context(), phase, cause)
		_ = resp.Body.Close()
	}
	flushChat := func() error {
		if abortOnDelivery {
			return FlushOpenAIDownstream(c)
		}
		c.Writer.Flush()
		return nil
	}
	terminalEventType := ""
	// Grok chat bridge reuses Responses SSE; count native search tools for surcharge.
	searchCount := 0
	streamSearchSeen := make(map[string]struct{})
	countSearch := account != nil && account.IsGrok()
	observer := upstreamResponseModelObserverFromContext(c)
	if observer == nil {
		observer = beginUpstreamResponseModelObservation(c)
	}
	imageCounter := newOpenAIImageOutputCounter()

	scanner := s.newUpstreamSSEScanner(resp.Body)

	streamInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamDataIntervalTimeout > 0 {
		streamInterval = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	var intervalTicker *time.Ticker
	if streamInterval > 0 {
		intervalTicker = time.NewTicker(streamInterval)
		defer intervalTicker.Stop()
	}
	var intervalCh <-chan time.Time
	if intervalTicker != nil {
		intervalCh = intervalTicker.C
	}

	resultWithUsage := func() *OpenAIForwardResult {
		out := &OpenAIForwardResult{
			RequestID:                     requestID,
			UpstreamHeaders:               resp.Header,
			Usage:                         usage,
			Model:                         originalModel,
			BillingModel:                  billingModel,
			UpstreamModel:                 upstreamModel,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			Stream:                        true,
			Duration:                      time.Since(startTime),
			FirstTokenMs:                  firstTokenMs,
		}
		if searchCount > 0 {
			out.SearchCount = searchCount
		}
		applyOpenAIImageOutputsToResult(out, imageCounter)
		return out
	}

	processDataLine := func(payload string) bool {
		payload = string(restoreCodexToolNamesFromContext(c, []byte(payload)))
		if firstChunk {
			firstChunk = false
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}
		if countSearch {
			searchCount += countGrokNativeSearchCallsInSSEDataDedup([]byte(payload), streamSearchSeen)
			searchCount = grokSearchCountWithTerminalUsage(searchCount, []byte(payload))
		}

		var event apicompat.ResponsesStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			logger.L().Warn("openai chat_completions stream: failed to parse event",
				zap.Error(err),
				zap.String("request_id", requestID),
			)
			return false
		}
		observer.ObserveOpenAI([]byte(payload), event.Type)
		imageCounter.AddSSEData([]byte(payload))
		refusalDetector.ObservePayload([]byte(payload))
		s.parseSSEUsageBytesWithType([]byte(payload), event.Type, &usage)

		isTerminalEvent := isOpenAICompatResponsesTerminalEvent(event.Type)
		if isTerminalEvent {
			terminalEventType = strings.TrimSpace(event.Type)
			if event.Usage != nil {
				applyOpenAITerminalUsage(&usage, copyOpenAIUsageFromResponsesUsage(event.Usage))
			}
			if event.Response != nil && event.Response.Usage != nil {
				applyOpenAITerminalUsage(&usage, copyOpenAIUsageFromResponsesUsage(event.Response.Usage))
			}
		}
		if strings.TrimSpace(event.Type) == "response.incomplete" || IsOpenAIRefusalStreamEvent(event.Type, []byte(payload)) {
			MarkOpenAIUpstreamSafetyEvent(c, http.StatusOK, []byte(payload), resp.Header.Get("x-request-id"))
		}
		if strings.TrimSpace(event.Type) == "response.failed" || strings.TrimSpace(event.Type) == "error" {
			payloadBytes := []byte(payload)
			message := extractOpenAISSEErrorMessage(payloadBytes)
			if hit, code, msg := detectOpenAICyberPolicy(payloadBytes); hit {
				// cyber_policy 致命且不可重试：不 failover。下发标准 error chunk +
				// [DONE]，让程序化客户端可感知并停止重试（F4）；标记供 handler 事后
				// 写风控/邮件。
				MarkOpsCyberPolicy(c, CyberPolicyMark{
					Code:           code,
					Message:        msg,
					Body:           truncateString(string(payloadBytes), 4096),
					UpstreamStatus: http.StatusOK,
					UpstreamInTok:  usage.InputTokens,
					UpstreamOutTok: usage.OutputTokens,
				})
				if !clientDisconnected {
					// 被 refusal 检测扣留的 pendingSSE 有意丢弃——cyber 拦截优先于部分内容下发。
					writeStreamHeaders()
					clientMsg := msg
					if clientMsg == "" {
						clientMsg = "Request blocked by upstream cyber-security policy"
					}
					if _, err := fmt.Fprint(c.Writer, buildChatStreamErrorSSE(code, clientMsg)); err == nil {
						_, _ = fmt.Fprint(c.Writer, "data: [DONE]\n\n")
						if fl, ok := c.Writer.(http.Flusher); ok {
							fl.Flush()
						}
					}
					// 无条件置位：成功路径防 finalizeStream 重复 [DONE]；写失败意味着连接已不可写，
					// finalizeStream 的 [DONE] 同样发不出去，统一抑制。
					clientDisconnected = true
				}
				return true
			}
			safeguardHit := isClaudeSafeguardForAccount(account, http.StatusOK, payloadBytes, originalModel, billingModel, upstreamModel)
			shouldFailover := false
			if !safeguardHit {
				shouldFailover = openAIStreamFailedEventShouldFailover(payloadBytes, message)
				if strings.TrimSpace(event.Type) == "error" {
					shouldFailover = openAIStreamErrorEventShouldFailover(payloadBytes, message)
				}
			}
			if !clientOutputStarted && shouldFailover {
				streamFailoverErr = s.newOpenAIStreamFailoverErrorWithModel(c, account, false, requestID, payloadBytes, message, upstreamModel, resp.Header)
				return true
			}
			if !MarkClaudeSafeguardErrorForAccount(c, account, http.StatusOK, payloadBytes, nil, originalModel, billingModel, upstreamModel) {
				MarkOpenAIUpstreamSafetyEvent(c, http.StatusOK, payloadBytes, requestID)
			}
			s.handleOpenAIStreamTerminalAccountSideEffects(c, account, payloadBytes, message, resp.Header, upstreamModel)
			defaultStatus, defaultErrType := http.StatusBadGateway, "upstream_error"
			var defaultMsg string
			// 统一走语义状态推断 + body 归一化（与 /v1/responses 路径一致），
			// 使按错误码配置的透传规则可命中。
			if status, errType, errMsg, matched := applyOpenAIStreamFailedErrorPassthroughRule(
				c, account.Platform, payloadBytes, message,
			); matched {
				defaultMsg = s.recordOpenAIStreamUpstreamError(c, account, false, requestID, "http_error", payloadBytes, message)
				if errMsg != "" {
					defaultMsg = errMsg
				}
				defaultStatus, defaultErrType = status, errType
				MarkResponseCommitted(c)
			} else if isOpenAIStreamDeterministicClientError(payloadBytes, message) {
				defaultMsg = s.sanitizeOpenAICompatClientErrorMessage(c, account, message)
				defaultStatus, defaultErrType = http.StatusBadRequest, openAIUpstreamClientErrorFallbackType
				MarkOpsRequestScopedError(c, defaultErrType)
				setOpsUpstreamError(c, http.StatusBadRequest, defaultMsg, "")
			} else {
				defaultMsg = s.recordOpenAIStreamUpstreamError(c, account, false, requestID, "http_error", payloadBytes, message)
			}
			errorPayload, _ := json.Marshal(gin.H{
				"error": gin.H{
					"type":    defaultErrType,
					"message": defaultMsg,
				},
			})
			if c != nil && c.Writer != nil && !c.Writer.Written() {
				writeChatCompletionsError(c, defaultStatus, defaultErrType, defaultMsg)
				clientOutputStarted = true
			} else if c != nil && c.Writer != nil && !clientDisconnected {
				if _, err := fmt.Fprintf(c.Writer, "data: %s\n\n", errorPayload); err != nil {
					markClientGone(err)
					logger.L().Info("openai chat_completions stream: client disconnected while writing upstream error",
						zap.String("request_id", requestID),
					)
				}
			}
			if !clientDisconnected {
				c.Writer.Flush()
			}
			streamNonFailoverErr = fmt.Errorf("upstream response failed: %s", defaultMsg)
			return true
		}

		chunks := apicompat.ResponsesEventToChatChunks(&event, state)
		if !clientDisconnected {
			for _, chunk := range chunks {
				refusalDetector.ObserveChatChunk(chunk)
				sse, err := apicompat.ChatChunkToSSE(chunk)
				if err != nil {
					logger.L().Warn("openai chat_completions stream: failed to marshal chunk",
						zap.Error(err),
						zap.String("request_id", requestID),
					)
					continue
				}
				if !clientOutputStarted && !refusalDetector.ShouldReleaseClientOutput() {
					pendingSSE = append(pendingSSE, sse)
					continue
				}
				if !clientOutputStarted {
					writeStreamHeaders()
					for _, pending := range pendingSSE {
						if _, err := fmt.Fprint(c.Writer, pending); err != nil {
							markClientGone(err)
							logger.L().Info("openai chat_completions stream: client disconnected while flushing pending chunks",
								zap.String("request_id", requestID),
							)
							break
						}
					}
					pendingSSE = pendingSSE[:0]
					clientOutputStarted = !clientDisconnected
					if clientDisconnected {
						break
					}
				}
				if _, err := fmt.Fprint(c.Writer, sse); err != nil {
					markClientGone(err)
					logger.L().Info("openai chat_completions stream: client disconnected, continuing to drain upstream for billing",
						zap.String("request_id", requestID),
					)
					break
				}
			}
		}
		if len(chunks) > 0 && !clientDisconnected && clientOutputStarted {
			if err := flushChat(); err != nil {
				markClientGone(err)
			}
		}
		// A delivery failure ends the stream; finalizeStream reports it.
		return isTerminalEvent || deliveryErr != nil
	}

	finalizeStream := func() (*OpenAIForwardResult, error) {
		if deliveryErr != nil {
			return resultWithUsage(), deliveryErr
		}
		if streamFailoverErr != nil {
			if c == nil || c.Writer == nil || !c.Writer.Written() {
				if abortOnDelivery && openAIUsageHasTokens(&usage) {
					// Supplier-reported usage: keep it so failover stops and it is billed once.
					return resultWithUsage(), streamFailoverErr
				}
				return nil, streamFailoverErr
			}
			return resultWithUsage(), streamFailoverErr
		}
		if streamNonFailoverErr != nil {
			return resultWithUsage(), streamNonFailoverErr
		}
		if finalChunks := apicompat.FinalizeResponsesChatStream(state); len(finalChunks) > 0 && !clientDisconnected {
			for _, chunk := range finalChunks {
				refusalDetector.ObserveChatChunk(chunk)
				sse, err := apicompat.ChatChunkToSSE(chunk)
				if err != nil {
					continue
				}
				if !clientOutputStarted && !refusalDetector.ShouldReleaseClientOutput() {
					pendingSSE = append(pendingSSE, sse)
					continue
				}
				if !clientOutputStarted {
					writeStreamHeaders()
					for _, pending := range pendingSSE {
						if _, err := fmt.Fprint(c.Writer, pending); err != nil {
							markClientGone(err)
							logger.L().Info("openai chat_completions stream: client disconnected during pending final flush",
								zap.String("request_id", requestID),
							)
							break
						}
					}
					pendingSSE = pendingSSE[:0]
					clientOutputStarted = !clientDisconnected
					if clientDisconnected {
						break
					}
				}
				if _, err := fmt.Fprint(c.Writer, sse); err != nil {
					markClientGone(err)
					logger.L().Info("openai chat_completions stream: client disconnected during final flush",
						zap.String("request_id", requestID),
					)
					break
				}
			}
		}
		if !clientDisconnected && !clientOutputStarted {
			if refusalDetector.IsSilentRefusal() {
				return nil, newOpenAISilentRefusalFailoverError(c, account, requestID)
			}
			if len(pendingSSE) > 0 {
				writeStreamHeaders()
				for _, pending := range pendingSSE {
					if _, err := fmt.Fprint(c.Writer, pending); err != nil {
						markClientGone(err)
						logger.L().Info("openai chat_completions stream: client disconnected during final pending flush",
							zap.String("request_id", requestID),
						)
						break
					}
				}
				pendingSSE = pendingSSE[:0]
				clientOutputStarted = !clientDisconnected
			}
		}
		// Send [DONE] sentinel
		if !clientDisconnected {
			writeStreamHeaders()
			if _, err := fmt.Fprint(c.Writer, "data: [DONE]\n\n"); err != nil {
				markClientGone(err)
				logger.L().Info("openai chat_completions stream: client disconnected during done flush",
					zap.String("request_id", requestID),
				)
			}
			clientOutputStarted = !clientDisconnected
		}
		if !clientDisconnected {
			if err := flushChat(); err != nil {
				markClientGone(err)
			}
		}
		if abortOnDelivery && deliveryErr == nil && c.Request.Context().Err() != nil {
			// A cancellation during the final native flush is not a delivered response.
			markClientGone(c.Request.Context().Err())
		}
		if deliveryErr != nil {
			return resultWithUsage(), deliveryErr
		}
		logOpenAISuccessMissingUsage(c.Request.Context(), c, account, resp, &usage, terminalEventType, clientDisconnected)
		return resultWithUsage(), nil
	}

	handleScanErr := func(err error) {
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logger.FromContext(c.Request.Context()).Warn("openai chat_completions stream: read error",
				zap.Error(err),
				zap.String("upstream_request_id", requestID),
			)
		}
	}
	finishReadErr := func(err error) (*OpenAIForwardResult, error) {
		handleScanErr(err)
		if deliveryErr != nil {
			return resultWithUsage(), deliveryErr
		}
		if openAIDownstreamGone(c.Request.Context(), account) {
			markClientGone(err)
			return resultWithUsage(), deliveryErr
		}
		if clientDisconnected || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return resultWithUsage(), fmt.Errorf("stream usage incomplete: %w", err)
		}
		if isOpenAIUpstreamStreamReadFailure(err, c.Request.Context()) {
			// Keepalive comments are not output: the request can still fail over
			// to another account. Unlike native /v1/responses, a connection reset
			// gets no same-account replay first.
			if !openAIStreamClientOutputStarted(c, clientOutputStarted) {
				readErr := s.newOpenAIStreamReadFailoverError(c, account, resp.Header, requestID, err, upstreamModel)
				if account != nil && account.IsOpenAI() && openAIUsageHasTokens(&usage) {
					return resultWithUsage(), readErr
				}
				return nil, readErr
			}
			s.recordOpenAIStreamReadErrorAfterOutput(c, account, false, requestID, err)
		}
		return resultWithUsage(), newOpenAIUpstreamStreamReadError(err)
	}
	missingTerminalErr := func() (*OpenAIForwardResult, error) {
		return resultWithUsage(), fmt.Errorf("stream usage incomplete: missing terminal event")
	}
	processFrame := func(frame openAICompatSSEFrame) bool {
		payload := openAICompatPayloadWithEventType(frame.Data, frame.EventType)
		if strings.TrimSpace(payload) == "[DONE]" {
			return false
		}
		return processDataLine(payload)
	}

	// Determine keepalive interval
	keepaliveInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamKeepaliveInterval > 0 {
		keepaliveInterval = time.Duration(s.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}

	// No keepalive: fast synchronous path
	if streamInterval <= 0 && keepaliveInterval <= 0 {
		var parser openAICompatSSEFrameParser
		for scanner.Scan() {
			line := scanner.Text()
			frame, ok := parser.AddLine(line)
			if !ok {
				continue
			}
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}
		}
		if err := scanner.Err(); err != nil {
			return finishReadErr(err)
		}
		if frame, ok := parser.Finish(); ok {
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}
		}
		return missingTerminalErr()
	}

	// With keepalive: goroutine + channel + select
	type scanEvent struct {
		line string
		err  error
	}
	events := make(chan scanEvent, 16)
	done := make(chan struct{})
	var lastReadAt int64
	atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
	queueBudget := newSSEQueueBudget(s.cfg)
	sendEvent := func(ev scanEvent) bool {
		if !queueBudget.acquire(len(ev.line), done) {
			return false
		}
		select {
		case events <- ev:
			return true
		case <-done:
			queueBudget.release(len(ev.line))
			return false
		}
	}
	go func() {
		defer close(events)
		for scanner.Scan() {
			atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
			if !sendEvent(scanEvent{line: scanner.Text()}) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			_ = sendEvent(scanEvent{err: err})
		}
	}()
	defer close(done)

	var keepaliveTicker *time.Ticker
	if keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		defer keepaliveTicker.Stop()
	}
	var keepaliveCh <-chan time.Time
	if keepaliveTicker != nil {
		keepaliveCh = keepaliveTicker.C
	}
	lastDataAt := time.Now()
	var parser openAICompatSSEFrameParser

	for {
		select {
		case ev, ok := <-events:
			if ok {
				queueBudget.release(len(ev.line))
			}
			if !ok {
				if frame, ok := parser.Finish(); ok {
					if strings.TrimSpace(frame.Data) == "[DONE]" {
						return missingTerminalErr()
					}
					if processFrame(frame) {
						return finalizeStream()
					}
				}
				return missingTerminalErr()
			}
			if ev.err != nil {
				return finishReadErr(ev.err)
			}
			lastDataAt = time.Now()
			line := ev.line
			frame, ok := parser.AddLine(line)
			if !ok {
				continue
			}
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}

		case <-intervalCh:
			lastRead := time.Unix(0, atomic.LoadInt64(&lastReadAt))
			if time.Since(lastRead) < streamInterval {
				continue
			}
			if clientDisconnected {
				return resultWithUsage(), fmt.Errorf("stream usage incomplete after timeout")
			}
			logger.L().Warn("openai chat_completions stream: data interval timeout",
				zap.String("request_id", requestID),
				zap.String("model", originalModel),
				zap.Duration("interval", streamInterval),
			)
			return resultWithUsage(), fmt.Errorf("stream data interval timeout")

		case <-keepaliveCh:
			if clientDisconnected {
				continue
			}
			if time.Since(lastDataAt) < keepaliveInterval {
				continue
			}
			// Send SSE comment as keepalive
			writeStreamHeaders()
			n, err := fmt.Fprint(c.Writer, ":\n\n")
			recordOpenAIStreamKeepaliveBytes(c, n)
			if err != nil {
				logger.L().Info("openai chat_completions stream: client disconnected during keepalive",
					zap.String("request_id", requestID),
				)
				markClientGone(err)
				if deliveryErr != nil {
					return resultWithUsage(), deliveryErr
				}
				continue
			}
			if err := flushChat(); err != nil {
				markClientGone(err)
				if deliveryErr != nil {
					return resultWithUsage(), deliveryErr
				}
			}
		}
	}
}

// writeChatCompletionsError writes an error response in OpenAI Chat Completions format.
func writeChatCompletionsError(c *gin.Context, statusCode int, errType, message string) {
	// 心跳或部分输出已按 SSE 提交响应头时，错误须以 SSE 帧回传，不能拼接裸 JSON。
	if gatewaySSEStarted(c) {
		writeGatewayCCError(c, statusCode, errType, message)
		return
	}
	MarkResponseCommitted(c)
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

// buildChatStreamErrorSSE builds one SSE data frame carrying an OpenAI chat
// streaming error object. Used when the stream must terminate with a visible
// error (e.g. upstream cyber_policy), so programmatic clients stop retrying.
// Marshal 失败的兜底会丢弃 message 原文，仅保留 code 与固定提示。
func buildChatStreamErrorSSE(code, message string) string {
	payload, err := json.Marshal(gin.H{
		"error": gin.H{
			"type":    "invalid_request_error",
			"code":    code,
			"message": message,
		},
	})
	if err != nil {
		return "data: {\"error\":{\"type\":\"invalid_request_error\",\"code\":\"" + code + "\",\"message\":\"upstream error\"}}\n\n"
	}
	return "data: " + string(payload) + "\n\n"
}
