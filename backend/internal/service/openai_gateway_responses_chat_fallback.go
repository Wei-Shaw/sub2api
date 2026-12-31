package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const OpenAIResponsesToolsUnsupportedReason GatewayFailureReason = "openai_responses_tools_unsupported"

// forwardResponsesViaRawChatCompletions serves /v1/responses clients through an
// upstream that only supports /v1/chat/completions.
func (s *OpenAIGatewayService) forwardResponsesViaRawChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	if diagnosticRequestedReasoningEffortFromContext(ctx) == nil {
		ctx = WithRawRequestedReasoningEffort(ctx, body)
	}
	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(body, &responsesReq); err != nil {
		writeOpenAIResponsesFallbackError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return nil, fmt.Errorf("parse responses request: %w", err)
	}
	originalModel := strings.TrimSpace(responsesReq.Model)
	if originalModel == "" {
		writeOpenAIResponsesFallbackError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, fmt.Errorf("missing model in request")
	}

	clientStream := responsesReq.Stream
	// custom 工具（如 codex 的 exec）降级为 function 工具转发，回程需按名字还原为
	// custom_tool_call 项，先记下名字集合；tool_search 工具同理，回程还原为
	// tool_search_call 项；namespace 子工具（如 MCP 工具）摊平转发，回程按映射还原
	// 为带 namespace 字段的 function_call 项。
	effectiveTools, err := apicompat.EffectiveResponsesTools(&responsesReq)
	if err != nil {
		writeOpenAIResponsesFallbackError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, fmt.Errorf("resolve responses tools: %w", err)
	}
	billingModel := resolveOpenAIForwardModel(account, originalModel, "")
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	if cappedBody, changed, policyErr := enforceOpenAIGPT63PersistentCeilingFromContext(ctx, account, upstreamModel, body); policyErr != nil {
		if IsReasoningEffortPolicyDenied(policyErr) {
			writeOpenAIReasoningEffortPolicyDeniedResponse(c, policyErr)
		}
		return nil, policyErr
	} else if changed {
		body = cappedBody
		if responsesReq.Reasoning != nil {
			responsesReq.Reasoning.Effort = gjson.GetBytes(body, "reasoning.effort").String()
		}
	}
	if err := validateGPT61CompatRequest(body, upstreamModel); err != nil {
		writeOpenAIResponsesFallbackError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	if openai.RequiresResponsesForToolCalls(upstreamModel) && len(effectiveTools) > 0 {
		err := fmt.Errorf("%s requires Responses for tool calls; this account only supports Chat Completions", normalizeKnownOpenAICodexModel(upstreamModel))
		// A managed gateway can select another account. Do not commit an error or
		// attempt a lossy Chat conversion before the existing failover loop runs.
		// Direct/single-account callers have no selector and keep their JSON 400.
		if s.accountRepo != nil {
			return nil, &UpstreamFailoverError{
				StatusCode:        http.StatusBadRequest,
				Stage:             GatewayFailureStageRequestCompatibility,
				Scope:             GatewayFailureScopeRequest,
				Reason:            OpenAIResponsesToolsUnsupportedReason,
				NextAccountAction: NextAccountRetry,
				ClientStatusCode:  http.StatusBadRequest,
				ClientMessage:     err.Error(),
			}
		}
		writeOpenAIResponsesFallbackError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	customTools := apicompat.CustomToolNames(effectiveTools)
	functionTools := apicompat.FunctionToolNames(effectiveTools)
	toolSearch := apicompat.HasToolSearchTool(effectiveTools)
	namespaceTools := apicompat.NamespaceToolNames(effectiveTools)

	// 自愈回写：历史里带明文 summary 的 reasoning item 刷新进缓存，覆盖 Redis
	// 被 flush / 跨实例漂移后同 id 的 encrypted-only 副本无法再取明文的情况。
	s.recacheReasoningItemsFromInput(responsesReq.Input)

	chatReq, err := apicompat.ResponsesToChatCompletionsRequestWithOptions(&responsesReq, &apicompat.ResponsesToChatOptions{
		ReasoningContentByID: s.reasoningContentByID,
	})
	if err != nil {
		writeOpenAIResponsesFallbackError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, fmt.Errorf("convert responses to chat completions: %w", err)
	}

	chatReq.Model = upstreamModel
	if openai.GPT62ModelID(upstreamModel) != "" || openai.GPT63ModelID(upstreamModel) != "" {
		chatReq.Temperature = nil
		chatReq.TopP = nil
	}
	if clientStream {
		chatReq.StreamOptions = &apicompat.ChatStreamOptions{IncludeUsage: true}
	}

	chatBody, err := json.Marshal(chatReq)
	if err != nil {
		return nil, fmt.Errorf("marshal chat completions fallback request: %w", err)
	}
	if IsCNProvider(account.Platform) {
		if normalized, changed := NormalizeGLMOpenAIReasoningEffort(chatBody, upstreamModel); changed {
			chatBody = normalized
		}
		capped, _, policyErr := applyFinalOpenAIReasoningEffortCeiling(ctx, account, chatBody, upstreamModel)
		if policyErr != nil {
			if IsReasoningEffortPolicyDenied(policyErr) {
				MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
				writeOpenAIResponsesFallbackError(c, http.StatusForbidden, "permission_error", policyErr.Error())
			}
			return nil, policyErr
		}
		chatBody = capped
	}
	chatBody, err = s.applyOpenAIFastPolicyToBody(ctx, account, upstreamModel, chatBody)
	if err != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(err, &blocked) {
			writeOpenAIFastPolicyBlockedResponse(c, blocked)
		}
		return nil, err
	}
	// /v1/responses 降级到 raw CC 的出站与 forwardAsRawChatCompletions 共用同一个
	// 独立 Ollama Cloud token 钩子；chatReq.Model 已是模型映射后的 upstreamModel。
	// reasoning 归一化与 raw 路径同序：先归一化 request（历史 assistant 消息的
	// reasoning_content → reasoning）再 clamp max_tokens。
	chatBody = applyRawChatCompletionsReasoningCompatRequest(account, upstreamModel, chatBody)
	chatBody = clampOllamaCloudUpstreamMaxTokens(account, chatBody)
	// Responses configuration_update items do not survive the Chat conversion.
	// Read the serialized effort, retaining the original thinking hint for providers that use it.
	reasoningEffort := extractOpenAIReasoningEffortFromBody(chatBody, upstreamModel, billingModel, originalModel)
	reasoningEffort = ApplyThinkingEnabledFallback(reasoningEffort, body, billingModel)
	// Keep the final outbound tier for usage-time reconciliation. A policy
	// filter that removes the field therefore leaves this nil.
	serviceTier := extractOpenAIServiceTierFromBody(chatBody)

	logger.L().Debug("openai responses: forwarding via raw chat completions",
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", clientStream),
	)
	SetOpsUpstreamModel(c, upstreamModel)

	// Build and send upstream request via the shared CC pipeline
	apiKey, targetURL, err := s.resolveCCFallbackTarget(account)
	if err != nil {
		return nil, err
	}
	// GPT Responses served through raw CC: link cancellation like native Chat
	// (only OpenAI accounts are linked; other platforms keep the detach).
	resp, err := s.sendCCUpstreamRequest(withOpenAINativeChatLinked(ctx), c, account, targetURL, chatBody, clientStream, apiKey, account.GetOpenAIUserAgent(), "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		respBody, upstreamMsg := s.readOpenAIUpstreamError(resp)
		if foErr := s.failoverOpenAIUpstreamHTTPError(ctx, c, account, resp, respBody, upstreamMsg, upstreamModel); foErr != nil {
			return nil, foErr
		}
		return s.handleErrorResponse(ctx, resp, c, account, chatBody, billingModel)
	}

	var result *OpenAIForwardResult
	var forwardErr error
	if clientStream {
		result, forwardErr = s.streamChatCompletionsAsResponses(c, resp, account, originalModel, customTools, functionTools, toolSearch, namespaceTools, billingModel, upstreamModel, reasoningEffort, serviceTier, startTime)
	} else {
		result, forwardErr = s.bufferChatCompletionsAsResponses(c, resp, account, originalModel, customTools, functionTools, toolSearch, namespaceTools, billingModel, upstreamModel, reasoningEffort, serviceTier, startTime)
	}
	return classifyOpenAIHTTPPartialFailure(c, account, result, forwardErr)
}

func (s *OpenAIGatewayService) bufferChatCompletionsAsResponses(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	originalModel string,
	customTools map[string]bool,
	functionTools map[string]bool,
	toolSearch bool,
	namespaceTools map[string]apicompat.NamespacedToolName,
	billingModel string,
	upstreamModel string,
	reasoningEffort *string,
	serviceTier *string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")
	ccResp, usage, err := s.readCCUpstreamJSONResponse(c, resp, account, upstreamModel, writeOpenAIResponsesFallbackError)
	if err != nil {
		if openAIDownstreamGone(c.Request.Context(), account) {
			return nil, newOpenAIDeliveryError(c.Request.Context(), OpenAIDeliveryPhaseBuffering, err)
		}
		return nil, err
	}
	responsesResp := apicompat.ChatCompletionsResponseToResponses(ccResp, originalModel, customTools, functionTools, toolSearch, namespaceTools)
	s.cacheReasoningItemsFromOutput(responsesResp.Output)

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	outcome := ResponseOutcome("")
	var deliveryErr error
	if account != nil && account.IsOpenAI() {
		payload, marshalErr := json.Marshal(responsesResp)
		if marshalErr != nil {
			return nil, fmt.Errorf("marshal responses fallback response: %w", marshalErr)
		}
		outcome, deliveryErr = deliverOpenAIBufferedResponse(c.Request.Context(), c, http.StatusOK, "application/json; charset=utf-8", payload)
	} else {
		c.JSON(http.StatusOK, responsesResp)
	}

	return &OpenAIForwardResult{
		ResponseOutcome:               outcome,
		ClientDisconnect:              deliveryErr != nil,
		RequestID:                     requestID,
		UpstreamHeaders:               resp.Header,
		Usage:                         usage,
		Model:                         originalModel,
		BillingModel:                  billingModel,
		UpstreamModel:                 upstreamModel,
		ReasoningEffort:               reasoningEffort,
		UpstreamResponseModel:         observedUpstreamResponseModel(c),
		UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
		UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
		ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, serviceTier),
		Stream:                        false,
		Duration:                      time.Since(startTime),
		ImageCountUnmeasured:          true,
	}, deliveryErr
}

func (s *OpenAIGatewayService) streamChatCompletionsAsResponses(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	originalModel string,
	customTools map[string]bool,
	functionTools map[string]bool,
	toolSearch bool,
	namespaceTools map[string]apicompat.NamespacedToolName,
	billingModel string,
	upstreamModel string,
	reasoningEffort *string,
	serviceTier *string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")
	writeStreamHeaders := s.newStreamHeaderWriter(c, resp.Header)

	state := apicompat.NewChatCompletionsToResponsesStreamState(originalModel)
	state.CustomTools = customTools
	state.FunctionTools = functionTools
	state.ToolSearchDeclared = toolSearch
	state.NamespaceTools = namespaceTools
	clientDisconnected := false
	clientOutputStarted := false
	// GPT accounts stop generation on the first downstream failure (write
	// error, short write, flush error, cancellation); others keep the drain.
	abortOnDelivery := account != nil && account.IsOpenAI()
	var deliveryErr *OpenAIDeliveryError
	markClientGone := func(cause error) {
		clientDisconnected = true
		logger.L().Debug("openai responses chat fallback: client disconnected, continuing to drain upstream for billing",
			zap.Error(cause),
			zap.String("request_id", requestID),
		)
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
	writeSSE := func(value string) error {
		n, err := fmt.Fprint(c.Writer, value)
		if err == nil && abortOnDelivery && n < len(value) {
			err = io.ErrShortWrite
		}
		return err
	}
	flushSSE := func() error {
		if abortOnDelivery {
			return FlushOpenAIDownstream(c)
		}
		c.Writer.Flush()
		return nil
	}

	writeEvents := func(events []apicompat.ResponsesStreamEvent) {
		if clientDisconnected || len(events) == 0 {
			return
		}
		writeStreamHeaders()
		for _, event := range events {
			sse, err := apicompat.ResponsesEventToSSE(event)
			if err != nil {
				logger.L().Warn("openai responses chat fallback: failed to marshal stream event",
					zap.Error(err),
					zap.String("request_id", requestID),
				)
				continue
			}
			if err := writeSSE(sse); err != nil {
				markClientGone(err)
				return
			}
			clientOutputStarted = true
		}
		if err := flushSSE(); err != nil {
			markClientGone(err)
		}
	}
	streamResult := func() *OpenAIForwardResult {
		return &OpenAIForwardResult{
			RequestID:                     requestID,
			UpstreamHeaders:               resp.Header,
			Model:                         originalModel,
			BillingModel:                  billingModel,
			UpstreamModel:                 upstreamModel,
			ReasoningEffort:               reasoningEffort,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, serviceTier),
			Stream:                        true,
			Duration:                      time.Since(startTime),
		}
	}
	deliveryFailure := func(scan ccStreamScanState) (*OpenAIForwardResult, error) {
		result := streamResult()
		result.Usage = scan.Usage
		result.FirstTokenMs = scan.FirstTokenMs
		result.ResponseOutcome = deliveryErr.Outcome
		result.ClientDisconnect = true
		return result, deliveryErr
	}

	scan := s.scanCCStream(c, resp, account, upstreamModel, "openai responses chat fallback", requestID, startTime, func(chunk *apicompat.ChatCompletionsChunk) {
		events := apicompat.ChatCompletionsChunkToResponsesEvents(chunk, state)
		s.cacheReasoningItemsFromEvents(events)
		writeEvents(events)
	})

	if deliveryErr == nil && openAIDownstreamGone(c.Request.Context(), account) {
		markClientGone(c.Request.Context().Err())
	}
	if deliveryErr != nil {
		return deliveryFailure(scan)
	}
	if scan.Err != nil {
		return &OpenAIForwardResult{
			RequestID:                     requestID,
			UpstreamHeaders:               resp.Header,
			Usage:                         scan.Usage,
			Model:                         originalModel,
			BillingModel:                  billingModel,
			UpstreamModel:                 upstreamModel,
			ReasoningEffort:               reasoningEffort,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, serviceTier),
			Stream:                        true,
			Duration:                      time.Since(startTime),
			FirstTokenMs:                  scan.FirstTokenMs,
			ImageCountUnmeasured:          true,
		}, fmt.Errorf("stream usage incomplete: %w", scan.Err)
	}
	if err := state.ValidateToolCallArguments(); err != nil {
		return &OpenAIForwardResult{
			RequestID:                     requestID,
			UpstreamHeaders:               resp.Header,
			Usage:                         scan.Usage,
			Model:                         originalModel,
			BillingModel:                  billingModel,
			UpstreamModel:                 upstreamModel,
			ReasoningEffort:               reasoningEffort,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, serviceTier),
			Stream:                        true,
			Duration:                      time.Since(startTime),
			FirstTokenMs:                  scan.FirstTokenMs,
			ImageCountUnmeasured:          true,
		}, fmt.Errorf("invalid tool call arguments from upstream: %w", err)
	}

	finalEvents := apicompat.FinalizeChatCompletionsResponsesStream(state)
	s.cacheReasoningItemsFromEvents(finalEvents)
	writeEvents(finalEvents)
	if !clientDisconnected {
		writeStreamHeaders()
		if err := writeSSE("data: [DONE]\n\n"); err != nil {
			markClientGone(err)
		}
		if !clientDisconnected {
			if err := flushSSE(); err != nil {
				markClientGone(err)
			}
		}
	}
	if abortOnDelivery && deliveryErr == nil && c.Request.Context().Err() != nil {
		// A cancellation during the final native flush is not a delivered response.
		markClientGone(c.Request.Context().Err())
	}
	if deliveryErr != nil {
		return deliveryFailure(scan)
	}
	if !scan.SawDone {
		logCCStreamMissingDoneSentinel("openai responses chat fallback", requestID)
	}

	outcome := ResponseOutcome("")
	if abortOnDelivery {
		outcome = ResponseOutcomeWritten
	}
	return &OpenAIForwardResult{
		ResponseOutcome:               outcome,
		RequestID:                     requestID,
		UpstreamHeaders:               resp.Header,
		Usage:                         scan.Usage,
		Model:                         originalModel,
		BillingModel:                  billingModel,
		UpstreamModel:                 upstreamModel,
		ReasoningEffort:               reasoningEffort,
		UpstreamResponseModel:         observedUpstreamResponseModel(c),
		UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
		UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
		ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, serviceTier),
		Stream:                        true,
		Duration:                      time.Since(startTime),
		FirstTokenMs:                  scan.FirstTokenMs,
		ImageCountUnmeasured:          true,
	}, nil
}

func chatChunkStartsResponsesOutput(chunk *apicompat.ChatCompletionsChunk) bool {
	if chunk == nil {
		return false
	}
	for _, choice := range chunk.Choices {
		if choice.Delta.Content != nil || choice.Delta.ReasoningContent != nil || len(choice.Delta.ToolCalls) > 0 {
			return true
		}
	}
	return false
}

// responsesReasoningCacheTTL 是 reasoning 缓存（按 reasoning item id）的过期时间。
// Codex 会话可能跨多天恢复历史，取 7 天。
const responsesReasoningCacheTTL = 7 * 24 * time.Hour

// reasoningContentByID 按 reasoning item id 回查缓存的 reasoning 全文，供
// Responses→CC 桥接在客户端不回传明文 summary（encrypted-only reasoning
// item）时回注 reasoning_content。任何失败都 fail-open 返回 ""（维持桥接原
// 行为），因为缓存只是优化而非正确性前提。
func (s *OpenAIGatewayService) reasoningContentByID(itemID string) string {
	if s == nil || s.cache == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	content, err := s.cache.GetReasoningContent(ctx, itemID)
	if err != nil {
		return ""
	}
	return content
}

// recacheReasoningItemsFromInput 把请求历史里带明文 summary 的 reasoning item
// 重新写入缓存（best-effort）。Codex 多数时候会原样回传明文 summary，借机
// 刷新 TTL 并自愈 Redis 被 flush / 跨实例漂移造成的缓存缺失。
func (s *OpenAIGatewayService) recacheReasoningItemsFromInput(inputRaw json.RawMessage) {
	if s == nil || s.cache == nil {
		return
	}
	inputRaw = bytes.TrimSpace(inputRaw)
	if len(inputRaw) == 0 || inputRaw[0] != '[' {
		return
	}
	var items []json.RawMessage
	if err := json.Unmarshal(inputRaw, &items); err != nil {
		return
	}
	for _, raw := range items {
		id, text, ok := apicompat.ExtractResponsesReasoningItem(raw)
		if !ok || id == "" || text == "" {
			continue
		}
		s.setReasoningContent(id, text)
	}
}

// cacheReasoningItemsFromEvents 从 Responses 流事件里提取完成的 reasoning
// item 写入缓存（覆盖一个流中的多个 reasoning item）。
func (s *OpenAIGatewayService) cacheReasoningItemsFromEvents(events []apicompat.ResponsesStreamEvent) {
	for _, event := range events {
		if event.Type != "response.output_item.done" || event.Item == nil {
			continue
		}
		s.cacheReasoningItem(event.Item)
	}
}

// cacheReasoningItemsFromOutput 从非流式 Responses 响应的 output 里提取
// reasoning item 写入缓存。
func (s *OpenAIGatewayService) cacheReasoningItemsFromOutput(output []apicompat.ResponsesOutput) {
	for i := range output {
		s.cacheReasoningItem(&output[i])
	}
}

func (s *OpenAIGatewayService) cacheReasoningItem(item *apicompat.ResponsesOutput) {
	if item == nil || item.Type != "reasoning" || item.ID == "" {
		return
	}
	var parts []string
	for _, sum := range item.Summary {
		if t := strings.TrimSpace(sum.Text); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) == 0 {
		return
	}
	s.setReasoningContent(item.ID, strings.Join(parts, "\n"))
}

// setReasoningContent 写入缓存，使用 detached ctx：客户端断连后仍在 drain
// 上游流（计费需要），此时的 reasoning 也是后续轮次回注所依赖的，不能随
// 请求 ctx 一起取消。失败仅记日志，不影响转发。
func (s *OpenAIGatewayService) setReasoningContent(itemID, content string) {
	if s == nil || s.cache == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.cache.SetReasoningContent(ctx, itemID, content, responsesReasoningCacheTTL); err != nil {
		logger.L().Warn("openai responses chat fallback: cache reasoning content failed",
			zap.Error(err),
			zap.String("item_id", itemID),
		)
	}
}

// deepSeekChatReasoningPlaceholderText 是 Chat Completions 侧 thinking-mode
// 占位明文。必须是单个空格：DeepSeek 拒绝空串，非空即可通过；LiteLLM 同样注入
// 单个空格。
const deepSeekChatReasoningPlaceholderText = " "

// deepSeekChatTemperatureMax 是 DeepSeek 系上游 temperature 的出站钳制上限。
// DeepSeek 官方 API 接受 [0, 2]，但百炼（dashscope）对 ≥ 2 的值回 400
// "'temperature' must be Float"（文案误导，实为越界而非类型），负值同样被拒。
// 钳到 1.99：与 2 的采样行为差异可忽略，换来百炼承载账号不再吃 400。
const deepSeekChatTemperatureMax = 1.99

// clampDeepSeekChatTemperature 把 temperature 钳进 DeepSeek 系上游接受的范围
// [0, deepSeekChatTemperatureMax]。判定与 requiresDeepSeekChatReasoning 同源
// （官方 DeepSeek API / platform=deepseek / OpenCode Zen 的 deepseek-* 模型），
// 不命中的上游原样返回（字节不变）；temperature 缺省或非数字时同样不动。
func clampDeepSeekChatTemperature(account *Account, body []byte) []byte {
	if !requiresDeepSeekChatReasoning(account, body) {
		return body
	}
	temperature := gjson.GetBytes(body, "temperature")
	if temperature.Type != gjson.Number {
		return body
	}
	value := temperature.Float()
	clamped := value
	if value < 0 {
		clamped = 0
	} else if value >= 2 {
		clamped = deepSeekChatTemperatureMax
	}
	if clamped == value {
		return body
	}
	if updated, err := sjson.SetBytes(body, "temperature", clamped); err == nil {
		return updated
	}
	return body
}

// targetsDeepSeekAPIHost 报告该账号实际上游是否是 DeepSeek 官方 API。
// platform=deepseek 直接命中；platform=openai 但 base_url 指向
// api.deepseek.com 的映射账号同样命中（Codex 把 GPT 模型名映射到 DeepSeek
// 时的典型接入方式）。
func targetsDeepSeekAPIHost(account *Account) bool {
	if account == nil {
		return false
	}
	if account.Platform == PlatformDeepseek {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(account.GetOpenAIBaseURL()))
	if err != nil {
		return false
	}
	ds, err := url.Parse(DefaultDeepseekBaseURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), ds.Hostname())
}

// targetsOpenCodeZenUpstream 报告该账号上游是否是官方 OpenCode Zen / Go 网关。
// platform=opencode_go 直接命中；其他平台按 base_url 主机判定，覆盖用 API Key
// 直接把 openai 平台账号指向 opencode.ai 的接入方式。
func targetsOpenCodeZenUpstream(account *Account) bool {
	if account == nil {
		return false
	}
	if account.IsOpenCodeGo() {
		return true
	}
	return isOfficialOpenCodeHost(account.GetOpenAIBaseURL())
}

// isDeepSeekCatalogModel 判定（剥掉 opencode 前缀后的）模型 ID 是否属于
// DeepSeek 系列，例如 deepseek-v4-flash / deepseek-v4.1-flash / deepseek-chat。
func isDeepSeekCatalogModel(model string) bool {
	return strings.HasPrefix(normalizeOpenCodeGoModelID(model), "deepseek")
}

// requiresDeepSeekChatReasoning 报告该 Chat Completions 请求的上游是否按
// DeepSeek thinking mode 语义校验 reasoning_content。
//
// DeepSeek 官方 API 直接命中。OpenCode Zen / Go 是转发型订阅网关：deepseek-*
// 模型由 DeepSeek 实际承载，同一条 400 原文会被一字不差地回吐，所以按
// 「官方 OpenCode 上游 + deepseek-* 模型」补一条判定。
//
// 不放宽成「任意上游的 deepseek-* 模型名」：占位符是写进请求体的额外字段，
// 对没有这条约束的上游属于无谓改写，且可能触发未知字段校验。
func requiresDeepSeekChatReasoning(account *Account, body []byte) bool {
	if targetsDeepSeekAPIHost(account) {
		return true
	}
	if !targetsOpenCodeZenUpstream(account) {
		return false
	}
	return isDeepSeekCatalogModel(gjson.GetBytes(body, "model").String())
}

// ensureDeepSeekChatReasoningPlaceholders 给缺 reasoning_content 的 assistant
// 消息补单个空格占位。DeepSeek thinking mode 要求历史里每条产生过思维的
// assistant 消息都回传该字段，否则 400
// "The `reasoning_content` in the thinking mode must be passed back to the API"。
//
// 桥接会从 summary / 缓存回注真实明文；这里只填仍为空的缺口，不覆盖已有内容。
// 判定见 requiresDeepSeekChatReasoning，不命中的上游原样返回（字节不变）。
func ensureDeepSeekChatReasoningPlaceholders(account *Account, body []byte) []byte {
	if len(body) == 0 || !requiresDeepSeekChatReasoning(account, body) || !gjson.ValidBytes(body) {
		return body
	}
	messages := parseRawJSONView(body).Get("messages")
	if !messages.IsArray() {
		return body
	}
	var edits []jsonObjectStringFieldEdit
	var indexes []int
	idx := 0
	messages.ForEach(func(_, msg gjson.Result) bool {
		i := idx
		idx++
		if strings.TrimSpace(msg.Get("role").String()) != "assistant" {
			return true
		}
		if msg.Get("reasoning_content").String() != "" {
			return true
		}
		edits = append(edits, jsonObjectStringFieldEdit{object: msg, value: deepSeekChatReasoningPlaceholderText})
		indexes = append(indexes, i)
		return true
	})
	if len(edits) == 0 {
		return body
	}
	if updated, ok := setStringFieldInJSONObjects(body, "reasoning_content", edits); ok {
		return updated
	}
	// 无法可靠定位时逐条改写（输出相同，只是每条都复制一次请求体）。
	updated := body
	for _, i := range indexes {
		next, err := sjson.SetBytes(updated, "messages."+strconv.Itoa(i)+".reasoning_content", deepSeekChatReasoningPlaceholderText)
		if err != nil {
			return body
		}
		updated = next
	}
	return updated
}
