package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// ForwardAsChatCompletions serves OpenAI Chat Completions clients through
// Gemini accounts. It keeps the client-facing response in Chat Completions
// format while routing the upstream call through Gemini native endpoints.
func (s *GeminiMessagesCompatService) ForwardAsChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
) (*ForwardResult, error) {
	startTime := time.Now()

	var ccReq apicompat.ChatCompletionsRequest
	if err := json.Unmarshal(body, &ccReq); err != nil {
		return nil, s.writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
	}
	if strings.TrimSpace(ccReq.Model) == "" {
		return nil, s.writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
	}

	originalModel := ccReq.Model
	clientStream := ccReq.Stream
	includeUsage := ccReq.StreamOptions != nil && ccReq.StreamOptions.IncludeUsage

	// 历史里的思考回放不能变成正文里的 <thinking> 喂给 Gemini（见 gemini_chat_reasoning_replay.go）。
	stripChatReasoningReplayForGemini(&ccReq)

	client := &geminiOpenAICompatClient{originalBody: body, includeUsage: includeUsage}
	// 按号灰度：开了直转的号，chat 请求一步转成 Gemini，不再借道 Responses、Claude（见 gemini_chat_direct_request.go）。
	if geminiDirectChatConversionEnabled(account) {
		return s.forwardClaudeBodyAsOpenAICompat(ctx, c, account, &chatGeminiCompatSource{req: &ccReq}, originalModel, clientStream, startTime, client)
	}

	responsesReq, err := apicompat.ChatCompletionsToResponses(&ccReq)
	if err != nil {
		return nil, s.writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
	}

	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(responsesReq)
	if err != nil {
		return nil, s.writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
	}
	anthropicReq.Stream = clientStream

	claudeBody, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal chat completions compat request: %w", err)
	}

	return s.forwardClaudeBodyAsOpenAICompat(ctx, c, account, &claudeGeminiCompatSource{body: claudeBody}, originalModel, clientStream, startTime, client)
}

// geminiOpenAICompatClient 描述 OpenAI 兼容客户端（Chat Completions 或 Responses）。
// 两者经 Gemini 号转发时共用同一条链路：客户端请求 → Claude 格式 → Gemini generateContent，
// 上游回包 → Claude 事件 → Responses 事件 →（Chat 再多转一步）客户端格式。只有错误格式、
// 回包格式和 Responses 专有的 namespace / thoughtSignature 往返在这里区分。
type geminiOpenAICompatClient struct {
	// responses 为 true 表示客户端走 /v1/responses，否则走 /v1/chat/completions。
	responses bool
	// originalBody 是客户端原始请求体：读思考强度、缺用量时估算输入 token。
	originalBody []byte
	// includeUsage 是 Chat 的 stream_options.include_usage。
	includeUsage bool
	// toolMapping 记录 Responses 请求里被降级的客户端工具（namespace / custom / tool_search），回包时还原。
	toolMapping apicompat.ResponsesClientToolMapping
	// signToolCall 把 Gemini 回给某个工具调用的 thoughtSignature 编进 reasoning.encrypted_content，
	// 只在 Responses 客户端时非空（见 gemini_responses_compat_service.go）。
	signToolCall func(toolID, thoughtSignature string) string
	// images 非空表示客户端走 OpenAI Images API（见 gemini_images.go）：只出非流式，
	// 回包里的图片收进 images，由 ForwardAsImages 统一写给客户端。
	images *geminiImagesCollector
}

func (cl *geminiOpenAICompatClient) label() string {
	if cl != nil && cl.responses {
		return "responses"
	}
	if cl != nil && cl.images != nil {
		return "images"
	}
	return "chat_completions"
}

// writeOpenAICompatError 按客户端协议写错误体。
func (s *GeminiMessagesCompatService) writeOpenAICompatError(c *gin.Context, client *geminiOpenAICompatClient, status int, errType, message string) error {
	if client != nil && client.responses {
		return s.writeResponsesCompatError(c, status, errType, message)
	}
	return s.writeChatCompletionsError(c, status, errType, message)
}

func (s *GeminiMessagesCompatService) forwardClaudeBodyAsOpenAICompat(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	src geminiCompatRequestSource,
	originalModel string,
	clientStream bool,
	startTime time.Time,
	client *geminiOpenAICompatClient,
) (*ForwardResult, error) {
	originalChatBody := client.originalBody
	writeErr := func(status int, errType, message string) error {
		return s.writeOpenAICompatError(c, client, status, errType, message)
	}
	if strings.TrimSpace(originalModel) == "" {
		return nil, writeErr(http.StatusBadRequest, "invalid_request_error", "model is required")
	}

	mappedModel := originalModel
	if account.Type == AccountTypeAPIKey || account.Type == AccountTypeServiceAccount {
		mappedModel = account.GetMappedModel(originalModel)
	}

	// 有的上游收下 fileData 链接却不去拉（返回 200、模型看不到图），这类账号先下载成 base64。
	if accountRequiresInlineImageURLs(account) && src.hasImageURL() {
		if inlineErr := src.inlineImageURLs(ctx, c); inlineErr != nil {
			return nil, writeErr(http.StatusBadRequest, "invalid_request_error", inlineErr.Error())
		}
	}

	geminiReq, err := src.toGemini()
	if err != nil {
		return nil, writeErr(http.StatusBadRequest, "invalid_request_error", err.Error())
	}
	// 客户要的思考强度（reasoning_effort / extra_body.google.thinking_config）经 Responses、Claude 两次转换后
	// 到不了 Gemini 请求，这里从原始 Chat Completions 请求体读出来，按上游模型补成 thinkingConfig。
	var thinkingConfig map[string]any
	addedIncludeThoughts := false
	if geminiThinkingPassthroughEnabled(account) {
		thinkingConfig = geminiThinkingConfigFor(mappedModel, geminiThinkingIntentFromChatBody(originalChatBody))
		// Responses 客户端要思考摘要（Codex 默认 reasoning.summary=auto）：请上游回 thought 片段，
		// 转成 reasoning 项的 summary。思考摘要只往客户端下发，下一轮回放时整项丢弃，不会进模型输入。
		if client.responses && geminiModelSupportsThinking(mappedModel) && geminiResponsesWantsThoughtSummary(originalChatBody) {
			if thinkingConfig == nil {
				thinkingConfig = map[string]any{}
			}
			thinkingConfig["includeThoughts"] = true
			addedIncludeThoughts = true
		}
	}
	geminiReq = applyGeminiThinkingConfig(ensureGeminiFunctionCallThoughtSignatures(geminiReq), thinkingConfig)
	geminiReq = applyGeminiCompatResponseFormat(geminiReq, originalChatBody, client.responses, mappedModel)
	// 已知要求显式开启「内置工具 + 函数调用」的号，搜索和函数同时出现时直接带上开关，省一次 400 重试。
	mixedToolsMode := geminiMixedToolsModeFor(account)
	if adjusted, changed := applyGeminiMixedToolsMode(geminiReq, mixedToolsMode); changed {
		geminiReq = adjusted
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	useUpstreamStream := clientStream
	if account.Type == AccountTypeOAuth && !clientStream && strings.TrimSpace(account.GetCredential("project_id")) != "" {
		useUpstreamStream = true
	}

	buildReq, requestIDHeader := s.buildGeminiChatCompletionsUpstreamRequestFunc(
		account,
		mappedModel,
		geminiReq,
		clientStream,
		useUpstreamStream,
		GeminiRequestSessionID(c),
	)

	imageURLFallbackPending := src.hasImageURL()
	// 流式响应期间不再引用请求来源 / geminiReq（见 ForwardNative 的说明）：图片尺寸先读好，
	// 缺用量时的估算从 handler 持有的原始 Chat Completions 请求体重新转换。
	imageInputSize := src.imageInputSize(s)

	var resp *http.Response
	var watchdog *geminiUpstreamWatchdog
	defer func() { watchdog.release() }()
	transientRetries := 0
	for attempt := 1; attempt <= geminiMaxRetries; attempt++ {
		watchdog.release()
		watchdog = nil
		// 构建请求（含 OAuth/Service Account 取 token）用请求 ctx，不计入首字超时。
		upstreamReq, idHeader, err := buildReq(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return nil, writeErr(http.StatusBadGateway, "upstream_error", err.Error())
		}
		requestIDHeader = idHeader

		// 首字/空闲计时从请求构建完成、即将发给上游时开始，只量上游的耗时。
		var attemptCtx context.Context
		attemptCtx, watchdog = newGeminiUpstreamWatchdog(upstreamReq.Context(), s.geminiStreamFirstByteTimeout(useUpstreamStream), s.geminiStreamIdleTimeout(useUpstreamStream))
		upstreamReq = upstreamReq.WithContext(attemptCtx)

		resp, err = s.doGeminiUpstream(upstreamReq, proxyURL, account)
		// 收到响应头（或出错）之后 Transport 不会再重放这个请求，放掉请求体，流式期间不再占内存。
		releaseGeminiUpstreamRequestBody(upstreamReq)
		if err != nil {
			reason, ok := geminiTransportFailureReason(ctx, watchdog, GeminiUpstreamRequestErrorReason)
			if !ok {
				return nil, ctx.Err()
			}
			safeErr := sanitizeUpstreamErrorMessage(err.Error())
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: 0,
				Kind:               "request_error",
				Message:            safeErr,
			})
			if reason == GeminiUpstreamRequestErrorReason && transientRetries < geminiMaxTransientRetries && attempt < geminiMaxRetries {
				transientRetries++
				logger.LegacyPrintf("service.gemini_chat_completions", "Gemini account %d: upstream request failed, retry %d/%d: %v", account.ID, transientRetries, geminiMaxTransientRetries, err)
				if sleepErr := sleepGeminiBackoffCtx(ctx, transientRetries); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			// 连接失败 / 首字超时：换下一个账号，而不是把 502 直接交给客户端。
			return nil, geminiTransportFailover(c, account, reason, safeErr)
		}
		resp.Body = watchdog.wrapBody(resp.Body)
		// 非 2xx：先把错误体完整读出来，读失败（超时、断连）按传输层失败换号，再做分类和冷却。
		if err := s.bufferGeminiErrorBody(ctx, c, account, resp, watchdog); err != nil {
			return nil, err
		}
		// 上游内容审核拦截：请求层结论，不重试、不换号、不冷却，直接按客户端协议回内容拦截。
		contentBlockedFormat := geminiContentBlockedChatCompletions
		if client.responses {
			contentBlockedFormat = geminiContentBlockedResponses
		}
		if err := s.handleGeminiUpstreamContentBlock(c, account, resp, requestIDHeader, contentBlockedFormat); err != nil {
			return nil, err
		}

		// 上游拉不到 fileData 里的图片链接：由我们下载成 base64 重试一次。
		if resp.StatusCode == http.StatusBadRequest && imageURLFallbackPending {
			respBody := s.readUpstreamErrorBody(resp)
			_ = resp.Body.Close()
			resp = &http.Response{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(respBody))}
			if isGeminiImageURLFetchError(respBody) {
				imageURLFallbackPending = false
				if inlineErr := src.inlineImageURLs(ctx, c); inlineErr != nil {
					return nil, writeErr(http.StatusBadRequest, "invalid_request_error", inlineErr.Error())
				}
				if retryGeminiReq, txErr := src.toGemini(); txErr == nil {
					logger.LegacyPrintf("service.gemini_chat_completions", "Gemini account %d: upstream could not fetch image url, retrying with inlined images", account.ID)
					geminiReq = applyGeminiThinkingConfig(ensureGeminiFunctionCallThoughtSignatures(retryGeminiReq), thinkingConfig)
					geminiReq = applyGeminiCompatResponseFormat(geminiReq, originalChatBody, client.responses, mappedModel)
					buildReq, requestIDHeader = s.buildGeminiChatCompletionsUpstreamRequestFunc(
						account,
						mappedModel,
						geminiReq,
						clientStream,
						useUpstreamStream,
						GeminiRequestSessionID(c),
					)
					continue
				}
			}
		}

		// 上游要求显式开启「内置工具（googleSearch）+ 函数调用」：同号带上
		// toolConfig.includeServerSideToolInvocations 重试一次，并记住这个号。Codex 每个请求都带
		// web_search，客户端又不知道 Gemini 的这个开关，不处理就是 400。
		if resp.StatusCode == http.StatusBadRequest && mixedToolsMode < geminiMixedToolsModeDropSearch {
			respBody := s.readUpstreamErrorBody(resp)
			_ = resp.Body.Close()
			resp = &http.Response{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(respBody))}
			if isGeminiMixedToolInvocationsRequiredError(respBody) {
				if adjusted, changed := applyGeminiMixedToolsMode(geminiReq, mixedToolsMode+1); changed {
					mixedToolsMode++
					logger.LegacyPrintf("service.gemini_chat_completions", "Gemini account %d: upstream rejects built-in tools with function calling, retrying with mixed-tools mode %d", account.ID, mixedToolsMode)
					markGeminiMixedToolsMode(account, mixedToolsMode)
					geminiReq = adjusted
					buildReq, requestIDHeader = s.buildGeminiChatCompletionsUpstreamRequestFunc(
						account,
						mappedModel,
						geminiReq,
						clientStream,
						useUpstreamStream,
						GeminiRequestSessionID(c),
					)
					continue
				}
			}
		}

		// 上游不认我们补的思考档位 / 预算：同号重试，minimal 先降成 low，再不认就去掉强度。
		if resp.StatusCode == http.StatusBadRequest && thinkingConfig != nil {
			respBody := s.readUpstreamErrorBody(resp)
			_ = resp.Body.Close()
			resp = &http.Response{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(respBody))}
			if isGeminiThinkingConfigUnsupportedError(respBody) {
				next := nextGeminiThinkingFallback(thinkingConfig)
				logger.LegacyPrintf("service.gemini_chat_completions", "Gemini account %d: upstream rejected thinkingConfig %v for %s, retrying with %v", account.ID, thinkingConfig, mappedModel, next)
				thinkingConfig = next
				geminiReq = geminiRequestAfterThinkingFallback(geminiReq, next)
				if next == nil && addedIncludeThoughts {
					// 上游连 thinkingConfig 都不认：我们补的 includeThoughts 也撤掉，只是不回思考摘要。
					geminiReq = stripGeminiIncludeThoughts(geminiReq)
					addedIncludeThoughts = false
				}
				buildReq, requestIDHeader = s.buildGeminiChatCompletionsUpstreamRequestFunc(
					account,
					mappedModel,
					geminiReq,
					clientStream,
					useUpstreamStream,
					GeminiRequestSessionID(c),
				)
				continue
			}
		}

		if matched, rebuilt := s.checkErrorPolicyInLoop(ctx, account, resp, mappedModel); matched {
			resp = rebuilt
			break
		} else {
			resp = rebuilt
		}

		if resp.StatusCode >= 400 && s.shouldRetryGeminiUpstreamError(account, resp.StatusCode) {
			respBody := s.readUpstreamErrorBody(resp)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusForbidden && isGeminiInsufficientScope(resp.Header, respBody) {
				resp = &http.Response{
					StatusCode: resp.StatusCode,
					Header:     resp.Header.Clone(),
					Body:       io.NopCloser(bytes.NewReader(respBody)),
				}
				break
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				s.handleGeminiUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody)
			}
			// 中转自己没资源时同号重试没有意义，直接交给下面的换号逻辑。
			retryable := classifyGeminiUpstreamError(resp.StatusCode, respBody) != geminiErrorNoCapacity
			if retryable && transientRetries < geminiMaxTransientRetries && attempt < geminiMaxRetries {
				transientRetries++
				upstreamReqID := geminiOpsUpstreamRequestID(account, resp.Header, requestIDHeader)
				upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
				upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
				appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
					ProxyID:            opsUpstreamProxyID(account),
					ProxyName:          opsUpstreamProxyName(account),
					Platform:           account.Platform,
					AccountID:          account.ID,
					AccountName:        account.Name,
					UpstreamStatusCode: resp.StatusCode,
					UpstreamRequestID:  upstreamReqID,
					Kind:               "retry",
					Message:            upstreamMsg,
				})
				logger.LegacyPrintf("service.gemini_chat_completions", "Gemini account %d: upstream status %d, retry %d/%d", account.ID, resp.StatusCode, transientRetries, geminiMaxTransientRetries)
				if sleepErr := sleepGeminiBackoffCtx(ctx, transientRetries); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			resp = &http.Response{
				StatusCode: resp.StatusCode,
				Header:     resp.Header.Clone(),
				Body:       io.NopCloser(bytes.NewReader(respBody)),
			}
			break
		}

		break
	}
	defer func() { _ = resp.Body.Close() }()

	requestID := resp.Header.Get(requestIDHeader)
	if requestID == "" {
		requestID = resp.Header.Get("x-goog-request-id")
	}
	// ops 记录 / 换号判定用的上游请求号：优先账户配置的头（见 geminiOpsUpstreamRequestID）
	opsRequestID := geminiOpsUpstreamRequestID(account, resp.Header, requestIDHeader)
	if requestID != "" {
		c.Header("x-request-id", requestID)
	}

	reasoningEffort := extractCCReasoningEffortFromBody(originalChatBody, mappedModel)
	// 国产模型默认 effort 补充（本路径上游是 Gemini，不会命中 passback-required）。
	// 保持与 OpenAI 网关路径调用模式一致，便于未来上游变异时语义一致。
	reasoningEffort = ApplyThinkingEnabledFallback(reasoningEffort, originalChatBody, mappedModel)

	if resp.StatusCode >= 400 {
		respBody := s.readUpstreamErrorBody(resp)
		policy := ErrorPolicyNone
		if s.rateLimitService != nil {
			policy = s.rateLimitService.CheckErrorPolicy(ctx, account, resp.StatusCode, respBody, mappedModel)
		}
		// 与 messages 兼容层一致：只有 None / Matched 才走账号状态处理。
		// Skipped（池模式、或自定义错误码未命中）与 TempUnscheduled 已由策略层裁决完毕。
		if policy == ErrorPolicyNone || policy == ErrorPolicyMatched {
			s.handleGeminiUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody)
		}
		evBody := unwrapIfNeeded(account.Type == AccountTypeOAuth, respBody)

		// 能力缺失 / 402 / 中转无资源：直接换号，不在同一个账号上重试。
		if failoverErr := s.geminiImmediateFailover(c, account, resp.StatusCode, evBody, opsRequestID); failoverErr != nil {
			return nil, failoverErr
		}

		if s.shouldFailoverGeminiUpstreamError(resp.StatusCode) {
			upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(evBody)))
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  opsRequestID,
				Kind:               "failover",
				Message:            upstreamMsg,
			})
			return nil, &UpstreamFailoverError{
				StatusCode:             resp.StatusCode,
				ResponseBody:           evBody,
				RetryableOnSameAccount: account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
			}
		}

		if policy == ErrorPolicySkipped && account.IsCustomErrorCodesEnabled() {
			return nil, s.writeGeminiCustomCodeSkippedError(c, account, resp.StatusCode, opsRequestID, evBody, func() {
				_ = writeErr(http.StatusInternalServerError, "api_error", geminiCustomCodeSkippedClientMessage)
			})
		}
		return nil, s.writeGeminiOpenAICompatMappedError(c, client, account, resp.StatusCode, opsRequestID, evBody)
	}

	// 上游 200 但没有任何回答：按上游故障换号，不把空回复交给客户端计费。
	if err := s.guardGeminiEmptyResponse(ctx, c, account, resp, watchdog, useUpstreamStream, opsRequestID, mappedModel, client.label()); err != nil {
		return nil, err
	}

	var usage *ClaudeUsage
	var firstTokenMs *int
	if clientStream {
		sniffer := newGeminiUsageSniffer(resp.Body, account.Type == AccountTypeOAuth)
		resp.Body = sniffer
		var streamRes *geminiStreamResult
		if client.responses {
			streamRes, err = s.handleResponsesStreamingResponseFromGemini(c, resp, startTime, originalModel, account.Type == AccountTypeOAuth, client)
		} else {
			streamRes, err = s.handleChatCompletionsStreamingResponseFromGemini(c, resp, startTime, originalModel, account.Type == AccountTypeOAuth, client.includeUsage)
		}
		if err != nil {
			return nil, err
		}
		estimateBody := func() []byte { return geminiRequestForEstimateFromChat(originalChatBody) }
		streamPath, cutPath := "chat_stream", "chat"
		if client.responses {
			estimateBody = func() []byte { return geminiRequestForEstimateFromResponses(originalChatBody) }
			streamPath, cutPath = "responses_stream", "responses"
		}
		usage = applyGeminiMissingUsageEstimate(account, streamRes.usage, sniffer, estimateBody, streamPath)
		firstTokenMs = streamRes.firstTokenMs
		if streamRes.cut {
			logGeminiStreamCut(account, cutPath, usage)
		}
	} else if useUpstreamStream {
		collected, usageObj, err := collectGeminiSSE(resp.Body, account.Type == AccountTypeOAuth)
		if err != nil {
			return nil, geminiCollectReadFailure(ctx, c, account, watchdog, err)
		}
		collectedBytes, _ := json.Marshal(collected)
		if client.images != nil {
			imagesUsage, err := s.collectGeminiImagesResponse(c, account, collected, collectedBytes, usageObj, client.images)
			if err != nil {
				return nil, err
			}
			usage = imagesUsage
		} else {
			clientResp, usageObj2, err := geminiResponseToOpenAICompat(collected, originalModel, collectedBytes, usageObj, client)
			if err != nil {
				return nil, writeErr(http.StatusBadGateway, "upstream_error", "Failed to parse upstream response")
			}
			writeGeminiOpenAICompatJSON(c, clientResp, client)
			usage = usageObj2
		}
	} else if client.images != nil {
		imagesUsage, err := s.readGeminiImagesResponse(c, account, resp, client)
		if err != nil {
			return nil, err
		}
		usage = imagesUsage
	} else {
		usageResp, err := s.handleOpenAICompatNonStreamingResponseFromGemini(c, resp, originalModel, account.Type == AccountTypeOAuth, client)
		if err != nil {
			return nil, err
		}
		usage = usageResp
	}

	if usage == nil {
		usage = &ClaudeUsage{}
	}

	imageCount := 0
	imageSize := normalizeOpenAIImageSizeTier(imageInputSize)
	if isImageGenerationModel(originalModel) {
		imageCount = 1
	}

	return &ForwardResult{
		RequestID:        requestID,
		UpstreamHeaders:  resp.Header,
		Usage:            *usage,
		Model:            originalModel,
		UpstreamModel:    mappedModel,
		Stream:           clientStream,
		Duration:         time.Since(startTime),
		FirstTokenMs:     firstTokenMs,
		ReasoningEffort:  reasoningEffort,
		ImageCount:       imageCount,
		ImageSize:        imageSize,
		ImageInputSize:   imageInputSize,
		ClientDisconnect: false,
	}, nil
}

func (s *GeminiMessagesCompatService) buildGeminiChatCompletionsUpstreamRequestFunc(
	account *Account,
	mappedModel string,
	geminiReq []byte,
	clientStream bool,
	useUpstreamStream bool,
	requestSessionID string,
) (func(context.Context) (*http.Request, string, error), string) {
	switch account.Type {
	case AccountTypeAPIKey:
		return func(ctx context.Context) (*http.Request, string, error) {
			apiKey := account.GetCredential("api_key")
			if strings.TrimSpace(apiKey) == "" {
				return nil, "", errors.New("gemini api_key not configured")
			}

			baseURL := account.GetGeminiBaseURL(geminicli.AIStudioBaseURL)
			normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
			if err != nil {
				return nil, "", err
			}

			action := "generateContent"
			if clientStream {
				action = "streamGenerateContent"
			}
			fullURL, err := buildGeminiAIStudioModelActionURL(normalizedBaseURL, mappedModel, action, clientStream)
			if err != nil {
				return nil, "", err
			}

			restGeminiReq := normalizeGeminiRequestForAIStudio(geminiReq)
			upstreamReq, err := newGeminiUpstreamRequest(ctx, http.MethodPost, fullURL, restGeminiReq)
			if err != nil {
				return nil, "", err
			}
			upstreamReq.Header.Set("Content-Type", "application/json")
			upstreamReq.Header.Set("x-goog-api-key", apiKey)
			setGeminiRequestSessionHeader(upstreamReq, requestSessionID)
			return upstreamReq, "x-request-id", nil
		}, "x-request-id"

	case AccountTypeOAuth:
		return func(ctx context.Context) (*http.Request, string, error) {
			if s.tokenProvider == nil {
				return nil, "", errors.New("gemini token provider not configured")
			}
			accessToken, err := s.tokenProvider.GetAccessToken(ctx, account)
			if err != nil {
				return nil, "", err
			}

			projectID := strings.TrimSpace(account.GetCredential("project_id"))
			action := "generateContent"
			if useUpstreamStream {
				action = "streamGenerateContent"
			}

			if projectID != "" {
				baseURL, err := s.validateUpstreamBaseURL(geminicli.GeminiCliBaseURL)
				if err != nil {
					return nil, "", err
				}
				fullURL := fmt.Sprintf("%s/v1internal:%s", strings.TrimRight(baseURL, "/"), action)
				if useUpstreamStream {
					fullURL += "?alt=sse"
				}

				// request 按原字节嵌入：Unmarshal→Marshal 会重排 responseJsonSchema 等 schema 的属性顺序、
				// 截断大整数（移植上游 5846bfbbf）。
				if !json.Valid(geminiReq) {
					return nil, "", errors.New("failed to parse gemini request: invalid JSON")
				}
				wrapperBytes, err := json.Marshal(map[string]any{
					"model":   mappedModel,
					"project": projectID,
				})
				if err != nil {
					return nil, "", err
				}
				wrappedBytes, err := sjson.SetRawBytes(wrapperBytes, "request", geminiReq)
				if err != nil {
					return nil, "", err
				}

				upstreamReq, err := newGeminiUpstreamRequest(ctx, http.MethodPost, fullURL, wrappedBytes)
				if err != nil {
					return nil, "", err
				}
				upstreamReq.Header.Set("Content-Type", "application/json")
				upstreamReq.Header.Set("Authorization", "Bearer "+accessToken)
				upstreamReq.Header.Set("User-Agent", geminicli.GeminiCLIUserAgent)
				return upstreamReq, "x-request-id", nil
			}

			baseURL := account.GetGeminiBaseURL(geminicli.AIStudioBaseURL)
			normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
			if err != nil {
				return nil, "", err
			}

			fullURL, err := buildGeminiAIStudioModelActionURL(normalizedBaseURL, mappedModel, action, useUpstreamStream)
			if err != nil {
				return nil, "", err
			}

			restGeminiReq := normalizeGeminiRequestForAIStudio(geminiReq)
			upstreamReq, err := newGeminiUpstreamRequest(ctx, http.MethodPost, fullURL, restGeminiReq)
			if err != nil {
				return nil, "", err
			}
			upstreamReq.Header.Set("Content-Type", "application/json")
			upstreamReq.Header.Set("Authorization", "Bearer "+accessToken)
			return upstreamReq, "x-request-id", nil
		}, "x-request-id"

	case AccountTypeServiceAccount:
		return func(ctx context.Context) (*http.Request, string, error) {
			if s.tokenProvider == nil {
				return nil, "", errors.New("gemini token provider not configured")
			}
			accessToken, err := s.tokenProvider.GetAccessToken(ctx, account)
			if err != nil {
				return nil, "", err
			}

			action := "generateContent"
			if clientStream {
				action = "streamGenerateContent"
			}
			fullURL, err := buildVertexGeminiURL(account.VertexProjectID(), account.VertexLocation(mappedModel), mappedModel, action, clientStream)
			if err != nil {
				return nil, "", err
			}

			restGeminiReq := normalizeGeminiRequestForAIStudio(geminiReq)
			upstreamReq, err := newGeminiUpstreamRequest(ctx, http.MethodPost, fullURL, restGeminiReq)
			if err != nil {
				return nil, "", err
			}
			upstreamReq.Header.Set("Content-Type", "application/json")
			upstreamReq.Header.Set("Authorization", "Bearer "+accessToken)
			return upstreamReq, "x-request-id", nil
		}, "x-request-id"

	default:
		return func(context.Context) (*http.Request, string, error) {
			return nil, "", fmt.Errorf("unsupported account type: %s", account.Type)
		}, "x-request-id"
	}
}

func (s *GeminiMessagesCompatService) handleOpenAICompatNonStreamingResponseFromGemini(
	c *gin.Context,
	resp *http.Response,
	originalModel string,
	isOAuth bool,
	client *geminiOpenAICompatClient,
) (*ClaudeUsage, error) {
	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	if isOAuth {
		if unwrappedBody, uwErr := unwrapGeminiResponse(respBody); uwErr == nil {
			respBody = unwrappedBody
		}
	}

	var geminiResp map[string]any
	if err := json.Unmarshal(respBody, &geminiResp); err != nil {
		return nil, s.writeOpenAICompatError(c, client, http.StatusBadGateway, "upstream_error", "Failed to parse upstream response")
	}

	clientResp, usage, err := geminiResponseToOpenAICompat(geminiResp, originalModel, respBody, nil, client)
	if err != nil {
		return nil, s.writeOpenAICompatError(c, client, http.StatusBadGateway, "upstream_error", "Failed to parse upstream response")
	}

	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	writeGeminiOpenAICompatJSON(c, clientResp, client)
	return usage, nil
}

// geminiResponseToOpenAICompat 把一次完整的 Gemini 回包转成客户端协议的回包对象
// （*apicompat.ChatCompletionsResponse 或 *apicompat.ResponsesResponse）。
func geminiResponseToOpenAICompat(
	geminiResp map[string]any,
	originalModel string,
	rawData []byte,
	usageOverride *ClaudeUsage,
	client *geminiOpenAICompatClient,
) (any, *ClaudeUsage, error) {
	if client != nil && client.responses {
		return geminiResponseToResponses(geminiResp, originalModel, rawData, usageOverride, client)
	}
	return geminiResponseToChatCompletions(geminiResp, originalModel, rawData, usageOverride)
}

func geminiResponseToChatCompletions(
	geminiResp map[string]any,
	originalModel string,
	rawData []byte,
	usageOverride *ClaudeUsage,
) (*apicompat.ChatCompletionsResponse, *ClaudeUsage, error) {
	anthropicResp, usage, err := geminiResponseToAnthropic(geminiResp, originalModel, rawData, usageOverride, nil)
	if err != nil {
		return nil, nil, err
	}
	responsesResp := apicompat.AnthropicToResponsesResponse(anthropicResp)
	return apicompat.ResponsesToChatCompletions(responsesResp, originalModel), usage, nil
}

// geminiResponseToAnthropic 把完整的 Gemini 回包转成 Claude 回包。signToolCall 非空时，
// 带 thoughtSignature 的 functionCall 前面插一个只带 signature 的 thinking 块（见 Responses 链路）。
func geminiResponseToAnthropic(
	geminiResp map[string]any,
	originalModel string,
	rawData []byte,
	usageOverride *ClaudeUsage,
	signToolCall func(toolID, thoughtSignature string) string,
) (*apicompat.AnthropicResponse, *ClaudeUsage, error) {
	claudeRespMap, usage := convertGeminiToClaudeMessage(geminiResp, originalModel, rawData, true)
	if usageOverride != nil && (usageOverride.InputTokens > 0 || usageOverride.OutputTokens > 0 || usageOverride.CacheReadInputTokens > 0) {
		usage = usageOverride
		if usageMap, ok := claudeRespMap["usage"].(map[string]any); ok {
			usageMap["input_tokens"] = usage.InputTokens
			usageMap["output_tokens"] = usage.OutputTokens
			usageMap["cache_read_input_tokens"] = usage.CacheReadInputTokens
		}
	}
	if signToolCall != nil {
		insertGeminiToolCallSignatureBlocks(claudeRespMap, extractGeminiParts(geminiResp), signToolCall)
	}

	claudeBytes, err := json.Marshal(claudeRespMap)
	if err != nil {
		return nil, nil, err
	}
	var anthropicResp apicompat.AnthropicResponse
	if err := json.Unmarshal(claudeBytes, &anthropicResp); err != nil {
		return nil, nil, err
	}
	return &anthropicResp, usage, nil
}

// writeGeminiOpenAICompatJSON 写非流式回包；Responses 回包里被降级的客户端工具调用先还原。
func writeGeminiOpenAICompatJSON(c *gin.Context, clientResp any, client *geminiOpenAICompatClient) {
	if client == nil || !client.responses {
		c.JSON(http.StatusOK, clientResp)
		return
	}
	payload, err := json.Marshal(clientResp)
	if err != nil {
		c.JSON(http.StatusOK, clientResp)
		return
	}
	if restored, _, restoreErr := apicompat.RestoreResponsesClientToolPayload(payload, client.toolMapping); restoreErr == nil {
		payload = restored
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
}

// geminiAnthropicEventSink 接收由 Gemini 流转出的 Claude 事件，按客户端协议写出。
type geminiAnthropicEventSink interface {
	// emit 写出一个事件，返回 true 表示客户端已断开。
	emit(evt *apicompat.AnthropicStreamEvent) bool
	// finish 在 message_stop 之后写出协议要求的收尾帧，返回 true 表示客户端已断开。
	finish() bool
}

// geminiChatEventSink：Claude 事件 → Responses 事件 → Chat Completions chunk。
type geminiChatEventSink struct {
	c       *gin.Context
	flusher http.Flusher
	anth    *apicompat.AnthropicEventToResponsesState
	cc      *apicompat.ResponsesEventToChatState
}

func (k *geminiChatEventSink) writeChunk(chunk apicompat.ChatCompletionsChunk) bool {
	sse, err := apicompat.ChatChunkToSSE(chunk)
	if err != nil {
		return false
	}
	if _, err := io.WriteString(k.c.Writer, sse); err != nil {
		return true
	}
	return false
}

func (k *geminiChatEventSink) emit(evt *apicompat.AnthropicStreamEvent) bool {
	for _, resEvt := range apicompat.AnthropicEventToResponsesEvents(evt, k.anth) {
		for _, chunk := range apicompat.ResponsesEventToChatChunks(&resEvt, k.cc) {
			if k.writeChunk(chunk) {
				return true
			}
		}
	}
	k.flusher.Flush()
	return false
}

func (k *geminiChatEventSink) finish() bool {
	for _, resEvt := range apicompat.FinalizeAnthropicResponsesStream(k.anth) {
		for _, chunk := range apicompat.ResponsesEventToChatChunks(&resEvt, k.cc) {
			if k.writeChunk(chunk) {
				return true
			}
		}
	}
	for _, chunk := range apicompat.FinalizeResponsesChatStream(k.cc) {
		if k.writeChunk(chunk) {
			return true
		}
	}
	_, _ = io.WriteString(k.c.Writer, "data: [DONE]\n\n")
	k.flusher.Flush()
	return false
}

// geminiResponsesEventSink：Claude 事件 → Responses 事件，被降级的客户端工具调用还原后写出
// （custom 工具要改走 custom_tool_call 生命周期，所以一个事件可能变成零个或多个）。
type geminiResponsesEventSink struct {
	c        *gin.Context
	flusher  http.Flusher
	anth     *apicompat.AnthropicEventToResponsesState
	restorer *apicompat.ResponsesClientToolStreamRestorer
}

func (k *geminiResponsesEventSink) writeEvents(events []apicompat.ResponsesStreamEvent) bool {
	for _, evt := range events {
		data, err := json.Marshal(evt)
		if err != nil {
			continue
		}
		payloads, _, err := k.restorer.RestoreEvent(data)
		if err != nil {
			payloads = [][]byte{data}
		}
		for _, payload := range payloads {
			eventType := gjson.GetBytes(payload, "type").String()
			if _, err := io.WriteString(k.c.Writer, "event: "+eventType+"\ndata: "+string(payload)+"\n\n"); err != nil {
				return true
			}
		}
	}
	return false
}

func (k *geminiResponsesEventSink) emit(evt *apicompat.AnthropicStreamEvent) bool {
	if k.writeEvents(apicompat.AnthropicEventToResponsesEvents(evt, k.anth)) {
		return true
	}
	k.flusher.Flush()
	return false
}

func (k *geminiResponsesEventSink) finish() bool {
	if k.writeEvents(apicompat.FinalizeAnthropicResponsesStream(k.anth)) {
		return true
	}
	k.flusher.Flush()
	return false
}

func (s *GeminiMessagesCompatService) handleChatCompletionsStreamingResponseFromGemini(
	c *gin.Context,
	resp *http.Response,
	startTime time.Time,
	originalModel string,
	isOAuth bool,
	includeUsage bool,
) (*geminiStreamResult, error) {
	flusher, err := s.startGeminiOpenAICompatStream(c, resp)
	if err != nil {
		return nil, err
	}
	anthState := apicompat.NewAnthropicEventToResponsesState()
	anthState.Model = originalModel
	ccState := apicompat.NewResponsesEventToChatState()
	ccState.Model = originalModel
	ccState.IncludeUsage = includeUsage
	sink := &geminiChatEventSink{c: c, flusher: flusher, anth: anthState, cc: ccState}
	return s.streamGeminiAsAnthropicEvents(c, resp, startTime, originalModel, isOAuth, sink, anthState, geminiStreamCutFrameChat, nil)
}

func (s *GeminiMessagesCompatService) handleResponsesStreamingResponseFromGemini(
	c *gin.Context,
	resp *http.Response,
	startTime time.Time,
	originalModel string,
	isOAuth bool,
	client *geminiOpenAICompatClient,
) (*geminiStreamResult, error) {
	flusher, err := s.startGeminiOpenAICompatStream(c, resp)
	if err != nil {
		return nil, err
	}
	anthState := apicompat.NewAnthropicEventToResponsesState()
	anthState.Model = originalModel
	anthState.ThinkingSignatureAsEncryptedContent = client.signToolCall != nil
	sink := &geminiResponsesEventSink{c: c, flusher: flusher, anth: anthState, restorer: apicompat.NewResponsesClientToolStreamRestorer(client.toolMapping)}
	return s.streamGeminiAsAnthropicEvents(c, resp, startTime, originalModel, isOAuth, sink, anthState, geminiStreamCutFrameResponses, client.signToolCall)
}

// startGeminiOpenAICompatStream 写 SSE 响应头。
func (s *GeminiMessagesCompatService) startGeminiOpenAICompatStream(c *gin.Context, resp *http.Response) (http.Flusher, error) {
	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		return nil, errors.New("streaming not supported")
	}
	return flusher, nil
}

// streamGeminiAsAnthropicEvents 读 Gemini SSE，把每个片段转成 Claude 流式事件交给 sink。
// signToolCall 非空时，带 thoughtSignature 的 functionCall 之前先发一个只带 signature 的
// thinking 块（Responses 客户端靠它把签名带回下一轮）。
func (s *GeminiMessagesCompatService) streamGeminiAsAnthropicEvents(
	c *gin.Context,
	resp *http.Response,
	startTime time.Time,
	originalModel string,
	isOAuth bool,
	sink geminiAnthropicEventSink,
	anthState *apicompat.AnthropicEventToResponsesState,
	cutFrame string,
	signToolCall func(toolID, thoughtSignature string) string,
) (*geminiStreamResult, error) {
	var usage ClaudeUsage
	var firstTokenMs *int
	firstChunk := true
	emitAnthropicEvent := sink.emit

	messageID := generateAnthropicMsgID()
	if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
		Type: "message_start",
		Message: &apicompat.AnthropicResponse{
			ID:         messageID,
			Type:       "message",
			Role:       "assistant",
			Model:      originalModel,
			Content:    []apicompat.AnthropicContentBlock{},
			StopReason: nil, // JSON null
			Usage:      apicompat.AnthropicUsage{},
		},
	}) {
		return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
	}

	finishReason := ""
	sawToolUse := false
	nextBlockIndex := 0
	openBlockIndex := -1
	openBlockType := ""
	seenText := ""
	seenThought := ""
	seenImages := map[string]struct{}{}
	openToolIndex := -1
	openToolName := ""
	openToolCallID := ""
	openToolArgsIsString := false
	seenToolJSON := ""

	closeOpenBlock := func() bool {
		if openBlockIndex < 0 {
			return false
		}
		disconnected := emitAnthropicEvent(&apicompat.AnthropicStreamEvent{Type: "content_block_stop"})
		openBlockIndex = -1
		openBlockType = ""
		return disconnected
	}
	closeOpenTool := func() bool {
		if openToolIndex < 0 {
			return false
		}
		disconnected := emitAnthropicEvent(&apicompat.AnthropicStreamEvent{Type: "content_block_stop"})
		openToolIndex = -1
		openToolName = ""
		openToolCallID = ""
		openToolArgsIsString = false
		seenToolJSON = ""
		return disconnected
	}
	// emitToolSignature 发一个只带 signature 的 thinking 块，紧挨在工具调用前面。
	emitToolSignature := func(toolID, thoughtSignature string) bool {
		idx := nextBlockIndex
		nextBlockIndex++
		if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
			Type:         "content_block_start",
			Index:        &idx,
			ContentBlock: &apicompat.AnthropicContentBlock{Type: "thinking"},
		}) {
			return true
		}
		if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
			Type:  "content_block_delta",
			Delta: &apicompat.AnthropicDelta{Type: "signature_delta", Signature: signToolCall(toolID, thoughtSignature)},
		}) {
			return true
		}
		return emitAnthropicEvent(&apicompat.AnthropicStreamEvent{Type: "content_block_stop"})
	}

	reader := bufio.NewReader(resp.Body)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload != "" && payload != "[DONE]" {
					rawBytes := []byte(payload)
					if isOAuth {
						if innerBytes, uwErr := unwrapGeminiResponse(rawBytes); uwErr == nil {
							rawBytes = innerBytes
						}
					}
					markGeminiRouteFirstTokenIfAnswer(c, rawBytes)

					var geminiResp map[string]any
					if err := json.Unmarshal(rawBytes, &geminiResp); err == nil {
						if firstChunk {
							firstChunk = false
							ms := int(time.Since(startTime).Milliseconds())
							firstTokenMs = &ms
						}
						if fr := extractGeminiFinishReason(geminiResp); fr != "" {
							finishReason = fr
						}
						if u := extractGeminiUsage(rawBytes); u != nil {
							usage = *u
						}

						for _, part := range extractGeminiParts(geminiResp) {
							if text, ok := part["text"].(string); ok && text != "" && geminiPartIsThought(part) {
								// thought 片段（思考摘要）走 thinking 块，下游转成 reasoning_content，
								// 不能混进 text 块变成 content。
								if openToolIndex >= 0 {
									if closeOpenTool() {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}
								delta, newSeen := computeGeminiTextDelta(seenThought, text)
								seenThought = newSeen
								if delta == "" {
									continue
								}
								if openBlockType != "thinking" {
									if closeOpenBlock() {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
									idx := nextBlockIndex
									nextBlockIndex++
									openBlockIndex = idx
									openBlockType = "thinking"
									if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
										Type:  "content_block_start",
										Index: &idx,
										ContentBlock: &apicompat.AnthropicContentBlock{
											Type: "thinking",
										},
									}) {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}
								if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
									Type: "content_block_delta",
									Delta: &apicompat.AnthropicDelta{
										Type:     "thinking_delta",
										Thinking: delta,
									},
								}) {
									return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
								}
								continue
							}

							if text, ok := part["text"].(string); ok && text != "" {
								if openToolIndex >= 0 {
									if closeOpenTool() {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}
								delta, newSeen := computeGeminiTextDelta(seenText, text)
								seenText = newSeen
								if delta == "" {
									continue
								}
								if openBlockType != "text" {
									if closeOpenBlock() {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
									idx := nextBlockIndex
									nextBlockIndex++
									openBlockIndex = idx
									openBlockType = "text"
									if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
										Type:  "content_block_start",
										Index: &idx,
										ContentBlock: &apicompat.AnthropicContentBlock{
											Type: "text",
											Text: "",
										},
									}) {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}
								if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
									Type: "content_block_delta",
									Delta: &apicompat.AnthropicDelta{
										Type: "text_delta",
										Text: delta,
									},
								}) {
									return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
								}
								continue
							}

							// 生图模型的 inlineData：和非流式（convertGeminiToClaudeMessage includeInlineData）
							// 一样转成 markdown data URL 放进 content，否则流式客户端只拿到空回答。
							// thought 片段里的图是草稿，不当回答发；同一张图重复下发只发一次。
							if inline, _ := firstPresent(part, "inlineData", "inline_data").(map[string]any); inline != nil {
								if geminiPartIsThought(part) {
									continue
								}
								mimeType, _ := firstPresent(inline, "mimeType", "mime_type").(string)
								data, _ := inline["data"].(string)
								if !isGeminiInlineImageMIMEType(mimeType) || !isValidBase64(data) {
									continue
								}
								if _, dup := seenImages[data]; dup {
									continue
								}
								seenImages[data] = struct{}{}
								if openToolIndex >= 0 {
									if closeOpenTool() {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}
								if openBlockType != "text" {
									if closeOpenBlock() {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
									idx := nextBlockIndex
									nextBlockIndex++
									openBlockIndex = idx
									openBlockType = "text"
									if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
										Type:         "content_block_start",
										Index:        &idx,
										ContentBlock: &apicompat.AnthropicContentBlock{Type: "text", Text: ""},
									}) {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}
								if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
									Type: "content_block_delta",
									Delta: &apicompat.AnthropicDelta{
										Type: "text_delta",
										Text: fmt.Sprintf("![image](data:%s;base64,%s)", mimeType, data),
									},
								}) {
									return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
								}
								continue
							}

							if fc, ok := part["functionCall"].(map[string]any); ok && fc != nil {
								name, _ := fc["name"].(string)
								if strings.TrimSpace(name) == "" {
									name = "tool"
								}
								argsJSONText := "{}"
								switch v := fc["args"].(type) {
								case nil:
								case string:
									if strings.TrimSpace(v) != "" {
										argsJSONText = v
									}
								default:
									if b, err := json.Marshal(v); err == nil && len(b) > 0 {
										argsJSONText = string(b)
									}
								}
								if closeOpenBlock() {
									return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
								}
								if openToolIndex >= 0 && !geminiFunctionCallContinuesOpenTool(fc, openToolName, openToolCallID, openToolArgsIsString, seenToolJSON) {
									if closeOpenTool() {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}
								if openToolIndex < 0 {
									toolID := "toolu_" + randomHex(8)
									if signToolCall != nil {
										if sig, _ := part["thoughtSignature"].(string); strings.TrimSpace(sig) != "" {
											if emitToolSignature(toolID, sig) {
												return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
											}
										}
									}
									idx := nextBlockIndex
									nextBlockIndex++
									openToolIndex = idx
									openToolName = name
									openToolCallID = geminiFunctionCallID(fc)
									openToolArgsIsString = geminiFunctionCallArgsIsString(fc)
									sawToolUse = true
									if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
										Type:  "content_block_start",
										Index: &idx,
										ContentBlock: &apicompat.AnthropicContentBlock{
											Type:  "tool_use",
											ID:    toolID,
											Name:  name,
											Input: json.RawMessage(`{}`),
										},
									}) {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}

								delta, newSeen := computeGeminiSnapshotDelta(seenToolJSON, argsJSONText)
								seenToolJSON = newSeen
								if delta != "" {
									if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
										Type: "content_block_delta",
										Delta: &apicompat.AnthropicDelta{
											Type:        "input_json_delta",
											PartialJSON: delta,
										},
									}) {
										return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
									}
								}
							}
						}
					}
				}
			}
		}

		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if endGeminiStreamOnWatchdogCut(c, err, cutFrame) {
				return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs, cut: true}, nil
			}
			return nil, fmt.Errorf("stream read error: %w", err)
		}
	}

	if closeOpenBlock() {
		return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
	}
	if closeOpenTool() {
		return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
	}

	stopReason := mapGeminiFinishReasonToClaudeStopReason(finishReason)
	if sawToolUse {
		stopReason = "tool_use"
	}
	anthState.InputTokens = usage.InputTokens
	anthState.CacheReadInputTokens = usage.CacheReadInputTokens
	if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{
		Type: "message_delta",
		Delta: &apicompat.AnthropicDelta{
			Type:       "message_delta",
			StopReason: stopReason,
		},
		Usage: &apicompat.AnthropicUsage{
			InputTokens:          usage.InputTokens,
			OutputTokens:         usage.OutputTokens,
			CacheReadInputTokens: usage.CacheReadInputTokens,
		},
	}) {
		return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
	}
	if emitAnthropicEvent(&apicompat.AnthropicStreamEvent{Type: "message_stop"}) {
		return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
	}
	sink.finish()

	return &geminiStreamResult{usage: &usage, firstTokenMs: firstTokenMs}, nil
}

func (s *GeminiMessagesCompatService) writeGeminiOpenAICompatMappedError(
	c *gin.Context,
	client *geminiOpenAICompatClient,
	account *Account,
	upstreamStatus int,
	upstreamRequestID string,
	body []byte,
) error {
	upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(body)))
	setOpsUpstreamError(c, upstreamStatus, upstreamMsg, "")
	if account != nil {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: upstreamStatus,
			UpstreamRequestID:  upstreamRequestID,
			Kind:               "http_error",
			Message:            upstreamMsg,
		})
	}

	if status, errType, errMsg, matched := applyErrorPassthroughRule(
		c,
		PlatformGemini,
		upstreamStatus,
		body,
		http.StatusBadGateway,
		"upstream_error",
		"Upstream request failed",
	); matched {
		return s.writeOpenAICompatError(c, client, status, errType, errMsg)
	}

	statusCode := http.StatusBadGateway
	errType := "upstream_error"
	errMsg := "Upstream request failed"
	if mapped := mapGeminiErrorBodyToClaudeError(body); mapped != nil {
		if mapped.Type != "" {
			errType = mapped.Type
		}
		if mapped.Message != "" {
			errMsg = mapped.Message
		}
		if mapped.StatusCode > 0 {
			statusCode = mapped.StatusCode
		}
	}

	switch upstreamStatus {
	case http.StatusBadRequest:
		if statusCode == http.StatusBadGateway {
			statusCode = http.StatusBadRequest
		}
		if errType == "upstream_error" {
			errType = "invalid_request_error"
		}
		// 400 是确定性的请求错误：回传上游 message（已脱敏），客户端据此定位非法字段。
		if errMsg == "Upstream request failed" {
			if upstreamMsg != "" {
				errMsg = upstreamMsg
			} else {
				errMsg = "Invalid request"
			}
		}
	case http.StatusNotFound:
		statusCode = http.StatusNotFound
		if errType == "upstream_error" {
			errType = "not_found_error"
		}
		if errMsg == "Upstream request failed" {
			errMsg = "Resource not found"
		}
	case http.StatusTooManyRequests:
		statusCode = http.StatusTooManyRequests
		if errType == "upstream_error" {
			errType = "rate_limit_error"
		}
		if errMsg == "Upstream request failed" {
			errMsg = "Upstream rate limit exceeded, please retry later"
		}
	case 529:
		statusCode = http.StatusServiceUnavailable
		if errType == "upstream_error" {
			errType = "overloaded_error"
		}
		if errMsg == "Upstream request failed" {
			errMsg = "Upstream service overloaded, please retry later"
		}
	}

	if upstreamMsg != "" && errMsg == "Upstream request failed" {
		errMsg = upstreamMsg
	}
	return s.writeOpenAICompatError(c, client, statusCode, errType, errMsg)
}

func (s *GeminiMessagesCompatService) writeChatCompletionsError(c *gin.Context, status int, errType, message string) error {
	c.JSON(status, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
	return fmt.Errorf("%s", message)
}

// writeResponsesCompatError 写 OpenAI Responses 格式的错误体。
func (s *GeminiMessagesCompatService) writeResponsesCompatError(c *gin.Context, status int, errType, message string) error {
	c.JSON(status, gin.H{
		"error": gin.H{
			"type":    errType,
			"code":    errType,
			"message": message,
		},
	})
	return fmt.Errorf("%s", message)
}
