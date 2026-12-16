package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const featureKeyCodexVideoReadBridge = "codex_video_read_bridge"

// CodexVideoReadBridgeOverride returns the channel-level override for OpenAI OAuth
// server-side video_read bridging. Nil means follow the global/account policy.
func (c *Channel) CodexVideoReadBridgeOverride(platform string) *bool {
	if c == nil {
		return nil
	}
	return platformBoolOverride(c.FeaturesConfig, featureKeyCodexVideoReadBridge, platform)
}

// CodexVideoReadBridgeOverride returns the account-level override for OpenAI OAuth
// server-side video_read bridging. Nil means follow the channel/global policy.
func (a *Account) CodexVideoReadBridgeOverride() *bool {
	if a == nil || a.Platform != PlatformOpenAI || a.Extra == nil {
		return nil
	}
	if override := boolOverrideFromMap(a.Extra, featureKeyCodexVideoReadBridge, "codex_video_read_bridge_enabled"); override != nil {
		return override
	}
	openaiConfig, _ := a.Extra[PlatformOpenAI].(map[string]any)
	return boolOverrideFromMap(openaiConfig, featureKeyCodexVideoReadBridge, "codex_video_read_bridge_enabled")
}

// VideoStore returns the in-memory MP4 staging store for server-side video_read.
func (s *OpenAIGatewayService) VideoStore() *openaivideo.Store {
	if s == nil {
		return nil
	}
	s.openaiVideoStoreOnce.Do(func() {
		if s.openaiVideoStore == nil {
			s.openaiVideoStore = openaivideo.NewStore()
		}
	})
	return s.openaiVideoStore
}

// IsOpenAIOAuthRoutedToPlugin reports whether an account's OpenAI OAuth traffic
// is bound to an external transport plugin rather than direct upstream execution.
func (s *OpenAIGatewayService) IsOpenAIOAuthRoutedToPlugin(account *Account) bool {
	return s != nil && s.pluginManager != nil && s.pluginManager.ShouldRouteOpenAIOAuth(account)
}

// IsCodexVideoReadBridgeEnabled evaluates account -> channel -> global precedence
// for OpenAI OAuth server-side video_read bridging. When account is nil, only
// channel and global settings are consulted.
func (s *OpenAIGatewayService) IsCodexVideoReadBridgeEnabled(ctx context.Context, account *Account, apiKey *APIKey) bool {
	if account != nil {
		if account.Platform != PlatformOpenAI {
			return false
		}
		if override := account.CodexVideoReadBridgeOverride(); override != nil {
			return *override
		}
	}
	if s != nil && s.channelService != nil && apiKey != nil && apiKey.GroupID != nil {
		ch, err := s.channelService.GetChannelForGroup(ctx, *apiKey.GroupID)
		if err != nil {
			slog.Warn("failed to resolve codex video read bridge channel override", "group_id", *apiKey.GroupID, "error", err)
		} else if override := ch.CodexVideoReadBridgeOverride(PlatformOpenAI); override != nil {
			return *override
		}
	}
	return s != nil && s.cfg != nil && s.cfg.Gateway.CodexVideoReadBridgeEnabled
}

// IsCodexVideoReadBridgeEnabledForAPIKey reports whether video staging (/v1/files)
// and video_read bridging are enabled for the caller's group, accounting for
// global config, channel overrides, or explicit per-account opt-ins in the group.
func (s *OpenAIGatewayService) IsCodexVideoReadBridgeEnabledForAPIKey(ctx context.Context, apiKey *APIKey) bool {
	if s == nil || apiKey == nil {
		return false
	}
	if apiKey.Group != nil && apiKey.Group.Platform != PlatformOpenAI && apiKey.Group.Platform != PlatformComposite {
		return false
	}
	if s.IsCodexVideoReadBridgeEnabled(ctx, nil, apiKey) {
		return true
	}
	if s.schedulerSnapshot == nil && s.accountRepo == nil {
		return false
	}
	accounts, err := s.listSchedulableAccountsSinglePlatform(ctx, apiKey.GroupID, PlatformOpenAI)
	if err != nil {
		return false
	}
	for i := range accounts {
		acc := &accounts[i]
		if !acc.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead) {
			continue
		}
		if s.IsOpenAIOAuthRoutedToPlugin(acc) {
			continue
		}
		if override := acc.CodexVideoReadBridgeOverride(); override != nil && *override {
			return true
		}
	}
	return false
}

func (s *OpenAIGatewayService) forwardOpenAICodexVideoRead(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
) (*OpenAIForwardResult, error) {
	beginUpstreamResponseModelObservation(c)
	ClearActualOpenAIUpstreamEndpoint(c)
	SetActualOpenAIUpstreamEndpoint(c, openAIResponsesUpstreamEndpoint)

	clearGrokResponsesClientToolMapping(c)
	clearOpenAIResponsesClientToolMapping(c)
	clearOpenAIResponsesNamespaceNames(c)
	setCodexToolNameReverse(c, nil)
	rememberOpenAIResponsesClientInstructions(c, body)

	startTime := time.Now()
	apiKey := getAPIKeyFromContext(c)
	if account == nil ||
		!account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead) ||
		s.IsOpenAIOAuthRoutedToPlugin(account) ||
		!s.IsCodexVideoReadBridgeEnabled(ctx, account, apiKey) {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", openaivideo.ErrUnsupported.Error(), openaivideo.ErrUnsupported)
	}
	if s.httpUpstream == nil {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusBadGateway, "upstream_error", "Video upstream client is not configured", errors.New("httpUpstream is nil"))
	}

	if _, err := s.prepareCodexAccountIdentitySource(ctx, c, account); err != nil {
		return nil, err
	}
	restrictionResult := s.detectCodexClientRestriction(c, account, body)
	logCodexCLIOnlyDetection(ctx, c, account, getAPIKeyIDFromContext(c), restrictionResult, body)
	if restrictionResult.Enabled && !restrictionResult.Matched {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		return nil, s.writeOpenAIVideoLocalError(
			c,
			http.StatusForbidden,
			"forbidden_error",
			CodexClientRestrictionMessage(restrictionResult),
			errors.New("codex_cli_only restriction: only codex official clients are allowed"),
		)
	}

	originalModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	billingModel, upstreamModel := resolveOpenAIForwardMappedModels(account, originalModel, false)
	if isCodexSparkModel(upstreamModel) {
		return nil, s.writeOpenAIVideoLocalError(
			c,
			http.StatusBadRequest,
			"invalid_request_error",
			fmt.Sprintf("model %s does not support video_read", upstreamModel),
			fmt.Errorf("model %s does not support video_read", upstreamModel),
		)
	}
	SetOpsUpstreamModel(c, upstreamModel)

	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}
	token = strings.TrimSpace(token)
	accountID := strings.TrimSpace(account.GetChatGPTAccountID())
	if token == "" || accountID == "" {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", openaivideo.ErrUnsupported.Error(), openaivideo.ErrUnsupported)
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	isCodexCLI := false
	if c != nil {
		isCodexCLI = openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator"))
	}
	if s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		isCodexCLI = true
	}

	remote := openaivideo.Remote{
		Token:     token,
		AccountID: accountID,
		FedRAMP:   account.IsChatGPTAccountFedRAMP(),
		Do: func(req *http.Request) (*http.Response, error) {
			return s.doOpenAIVideoDirectHTTP(req, proxyURL, account, false)
		},
	}

	var (
		lastRespHeader      http.Header
		lastRequestID       string
		lastResponseID      string
		lastServiceTier     *string
		lastReasoningEffort *string
		consumedUsage       OpenAIUsage
		fastBlockedErr      *OpenAIFastBlockedError
		validationInputErr  error
	)

	buildForwardResult := func(usage OpenAIUsage, responseID string, clientDisconnect bool) *OpenAIForwardResult {
		res := &OpenAIForwardResult{
			RequestID:                     lastRequestID,
			UpstreamHeaders:               lastRespHeader,
			ResponseHeaders:               lastRespHeader,
			ResponseID:                    responseID,
			Usage:                         usage,
			Model:                         originalModel,
			BillingModel:                  billingModel,
			UpstreamModel:                 upstreamModel,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, lastServiceTier),
			ReasoningEffort:               lastReasoningEffort,
			Stream:                        false,
			OpenAIWSMode:                  false,
			Duration:                      time.Since(startTime),
			ClientDisconnect:              clientDisconnect,
		}
		stampOpenAIResponsesUpstreamEndpoint(c, res)
		return res
	}
	partialResultOrNil := func(clientDisconnect bool) *OpenAIForwardResult {
		if !openAIUsageHasBillableTokens(consumedUsage) {
			return nil
		}
		return buildForwardResult(consumedUsage, lastResponseID, clientDisconnect)
	}

	finalPayload, runErr := openaivideo.Run(ctx, body, remote, func(turnBody []byte, videoTurn *openaivideo.Turn) ([]byte, error) {
		preparedBody, promptCacheKey, serviceTier, reasoningEffort, prepErr := s.prepareOpenAIVideoTurnPayload(
			ctx, c, account, turnBody, originalModel, billingModel, upstreamModel, isCodexCLI,
		)
		if prepErr != nil {
			if errors.As(prepErr, &fastBlockedErr) {
				return nil, prepErr
			}
			if !videoTurn.Uploaded() {
				validationInputErr = prepErr
			}
			return nil, prepErr
		}
		lastServiceTier = serviceTier
		lastReasoningEffort = reasoningEffort

		turnView := newOpenAIRequestView(preparedBody)
		syncOpenAIResponsesInstructionsEchoRaw(c, turnView.HasInstructions, turnView.InstructionsRaw)
		upstreamReq, buildErr := s.buildUpstreamRequest(ctx, c, account, preparedBody, token, false, promptCacheKey, isCodexCLI)
		if buildErr != nil {
			return nil, buildErr
		}

		// Verify final outbound URL and identity before uploading or sending frames:
		// path suffixes, header overrides, or URL rewrites must never redirect media
		// to another endpoint, account, or host.
		if upstreamReq.URL == nil ||
			upstreamReq.URL.String() != chatgptCodexURL ||
			!strings.EqualFold(upstreamReq.Host, "chatgpt.com") ||
			upstreamReq.Header.Get("Authorization") != "Bearer "+token ||
			upstreamReq.Header.Get("ChatGPT-Account-ID") != accountID ||
			(upstreamReq.Header.Get("X-OpenAI-FedRAMP") == "true") != remote.FedRAMP {
			return nil, openaivideo.ErrUnsupported
		}

		if prepareErr := videoTurn.Prepare(ctx, preparedBody); prepareErr != nil {
			return nil, prepareErr
		}

		upstreamStart := time.Now()
		resp, doErr := s.doOpenAIVideoDirectHTTP(upstreamReq, proxyURL, account, true)
		SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
		if doErr != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return nil, doErr
		}
		defer func() { _ = resp.Body.Close() }()

		finalTurnModel := strings.TrimSpace(gjson.GetBytes(preparedBody, "model").String())
		if finalTurnModel == "" {
			finalTurnModel = upstreamModel
		}
		if resp.StatusCode >= http.StatusBadRequest {
			errBody := s.readUpstreamErrorBody(resp)
			upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(errBody)))
			setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "error",
				Message:            upstreamMsg,
			})
			_ = s.handleFailoverSideEffects(ctx, resp, account, errBody, finalTurnModel)
			return nil, openaivideo.NewPostUploadStatusError(resp.StatusCode)
		}

		rawRespBody, readErr := readUpstreamResponseBodyLimited(resp.Body, resolveUpstreamResponseReadLimit(s.cfg))
		if readErr != nil {
			return nil, readErr
		}

		if account.UsesOpenAICodexProtocol() && !account.IsShadow() {
			if snapshot := ParseCodexRateLimitHeaders(resp.Header); snapshot != nil {
				s.updateCodexUsageSnapshot(ctx, account.ID, snapshot)
			}
		}

		turnJSON, parseErr := s.extractOpenAIVideoTurnResponseJSON(c, resp, account, rawRespBody, finalTurnModel)
		if parseErr != nil {
			return nil, parseErr
		}
		if turnUsage, hasTurnUsage := extractOpenAIUsageFromJSONBytes(turnJSON); hasTurnUsage {
			accumulateOpenAIUsage(&consumedUsage, turnUsage)
		}
		lastRespHeader = resp.Header.Clone()
		lastRequestID = resp.Header.Get("x-request-id")
		if turnRespID := strings.TrimSpace(extractOpenAIResponseIDFromJSONBytes(turnJSON)); turnRespID != "" {
			lastResponseID = turnRespID
		}
		return turnJSON, nil
	})

	if runErr != nil {
		if ctx.Err() != nil {
			return partialResultOrNil(true), ctx.Err()
		}
		if fastBlockedErr != nil {
			writeOpenAIFastPolicyBlockedResponse(c, fastBlockedErr)
			MarkResponseCommitted(c)
			return partialResultOrNil(false), fastBlockedErr
		}
		if validationInputErr != nil {
			if IsReasoningEffortPolicyDenied(validationInputErr) {
				writeOpenAIReasoningEffortPolicyDeniedResponse(c, validationInputErr)
				MarkResponseCommitted(c)
				return partialResultOrNil(false), validationInputErr
			}
			return partialResultOrNil(false), s.writeOpenAIVideoLocalError(c, http.StatusBadRequest, "invalid_request_error", validationInputErr.Error(), validationInputErr)
		}
		if statusErr, ok := errors.AsType[openaivideo.UpstreamStatusError](runErr); ok && statusErr.BeforeUpload() {
			respHeaders := statusErr.ResponseHeaders()
			respBody := statusErr.ResponseBody()
			upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
			setOpsUpstreamError(c, statusErr.StatusCode(), upstreamMsg, "")
			synthResp := &http.Response{
				StatusCode: statusErr.StatusCode(),
				Header:     respHeaders,
				Body:       io.NopCloser(bytes.NewReader(respBody)),
			}
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: statusErr.StatusCode(),
				UpstreamRequestID:  respHeaders.Get("x-request-id"),
				Kind:               "failover",
				Message:            upstreamMsg,
			})
			_ = s.handleFailoverSideEffects(ctx, synthResp, account, respBody, upstreamModel)
			return nil, newOpenAIUpstreamFailoverError(
				statusErr.StatusCode(),
				respHeaders,
				respBody,
				upstreamMsg,
				false,
			)
		}
		return partialResultOrNil(false), s.writeOpenAIVideoPostUploadFailure(c, runErr)
	}

	if originalModel != "" && originalModel != upstreamModel {
		finalPayload = s.replaceModelInResponseBody(finalPayload, upstreamModel, originalModel)
	}
	finalPayload = restoreOpenAIResponsesInstructionsEchoInResponse(c, finalPayload)
	finalPayload = ensureOpenAIResponseObjectCreatedAt(finalPayload)

	usageValue, hasFinalUsage := extractOpenAIUsageFromJSONBytes(finalPayload)
	if !hasFinalUsage && openAIUsageHasBillableTokens(consumedUsage) {
		usageValue = consumedUsage
	}
	if c != nil && c.Writer != nil {
		if lastRespHeader != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), lastRespHeader, s.responseHeaderFilter)
		}
		// Ensure Content-Type is explicitly application/json after copying filtered
		// upstream headers (which may carry text/event-stream from Codex SSE).
		c.Writer.Header().Set("Content-Type", "application/json")
		c.Data(http.StatusOK, "application/json", finalPayload)
	}

	return buildForwardResult(usageValue, strings.TrimSpace(extractOpenAIResponseIDFromJSONBytes(finalPayload)), false), nil
}

func (s *OpenAIGatewayService) prepareOpenAIVideoTurnPayload(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	turnBody []byte,
	originalModel string,
	billingModel string,
	upstreamModel string,
	isCodexCLI bool,
) ([]byte, string, *string, *string, error) {
	working := turnBody
	if upstreamModel != "" && strings.TrimSpace(gjson.GetBytes(working, "model").String()) != upstreamModel {
		patched, err := sjson.SetBytes(working, "model", upstreamModel)
		if err != nil {
			return nil, "", nil, nil, fmt.Errorf("set video turn model: %w", err)
		}
		working = patched
	}

	normalizedGPT63, err := normalizeGPT63ResponsesRequest(working, upstreamModel)
	if err != nil {
		return nil, "", nil, nil, err
	}
	working = normalizedGPT63

	filteredNone, err := filterOpenAIResponsesNoneReasoningEffortForAccount(account, working)
	if err != nil {
		return nil, "", nil, nil, err
	}
	working = filteredNone

	normalizedReasoningMode, changedReasoningMode, err := normalizeOpenAIResponsesReasoningMode(working, upstreamModel)
	if err != nil {
		return nil, "", nil, nil, err
	}
	if changedReasoningMode {
		working = normalizedReasoningMode
	}

	var decoded map[string]any
	if err := decodeOpenAIJSONUseNumber(working, &decoded); err != nil {
		return nil, "", nil, nil, fmt.Errorf("decode video turn payload: %w", err)
	}

	if reasoning, ok := decoded["reasoning"].(map[string]any); ok {
		if effort, _ := reasoning["effort"].(string); strings.TrimSpace(effort) == "minimal" {
			reasoning["effort"] = "none"
		}
	}
	textFormatType := strings.TrimSpace(gjson.GetBytes(working, "text.format.type").String())
	respFormatType := strings.TrimSpace(gjson.GetBytes(working, "response_format.type").String())
	if textFormatType == "json_schema" || respFormatType == "json_schema" {
		_ = normalizeOpenAIResponseFormatSchemas(decoded)
	}

	omitPromotedSystem := !strings.EqualFold(textFormatType, "json_object")
	codexResult := applyCodexOAuthTransformWithOptions(decoded, codexOAuthTransformOptions{
		IsCodexCLI:                          isCodexCLI,
		IsCompact:                           false,
		SkipDefaultInstructions:             false,
		PreserveToolCallIDs:                 true,
		OmitPromotedSystemMessagesFromInput: omitPromotedSystem,
		ResponsesLite:                       false,
	})
	if codexResult.Error != nil {
		return nil, "", nil, nil, codexResult.Error
	}

	clientPromptCacheKey, _ := decoded["prompt_cache_key"].(string)
	_ = applyCodexClientMetadata(decoded, account)
	_ = applyCodexAccountIdentityClientMetadataMap(
		decoded,
		codexAccountIdentitySource(c, account),
		getAPIKeyIDFromContext(c),
		codexClientSessionID(c),
	)
	stageCodexFingerprintIDs(c, nil)
	var clientHeaders http.Header
	if c != nil && c.Request != nil {
		clientHeaders = c.Request.Header
	}
	fpIDs := resolveCodexFingerprintIDsFromRequest(account, clientHeaders)
	if fpIDs != nil {
		_ = applyCodexFingerprintClientMetadata(decoded, fpIDs)
	}
	stageCodexFingerprintIDs(c, fpIDs)

	finalModel := upstreamModel
	if codexResult.NormalizedModel != "" {
		finalModel = codexResult.NormalizedModel
	}
	if !SupportsVerbosity(finalModel) {
		if textMap, ok := decoded["text"].(map[string]any); ok {
			delete(textMap, "verbosity")
		}
	}
	delete(decoded, "previous_response_id")

	rawTier, _ := decoded["service_tier"].(string)
	rawTier = strings.TrimSpace(rawTier)
	if forcedTier := openAIGroupForcedServiceTier(ctx, account, finalModel); forcedTier != "" {
		rawTier = forcedTier
		decoded["service_tier"] = forcedTier
	}
	if rawTier != "" {
		if normTier := normalizedOpenAIServiceTierValue(rawTier); normTier != "" {
			action, errMsg := s.evaluateOpenAIFastPolicy(ctx, account, finalModel, normTier)
			switch action {
			case BetaPolicyActionBlock:
				msg := errMsg
				if msg == "" {
					msg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", normTier, finalModel)
				}
				return nil, "", nil, nil, &OpenAIFastBlockedError{Message: msg}
			case BetaPolicyActionFilter:
				delete(decoded, "service_tier")
			case OpenAIFastPolicyActionForcePriority:
				decoded["service_tier"] = OpenAIFastTierPriority
			default:
				decoded["service_tier"] = normTier
			}
		}
	} else if s.shouldForceOpenAIFastPriorityForMissingTier(ctx, account, finalModel) {
		decoded["service_tier"] = OpenAIFastTierPriority
	}

	if input, ok := decoded["input"].([]any); ok {
		_ = sanitizeOpenAIResponsesOrphanToolOutputs(decoded, input, false)
	}

	preparedBody, err := marshalOpenAIUpstreamJSON(decoded)
	if err != nil {
		return nil, "", nil, nil, fmt.Errorf("serialize video turn payload: %w", err)
	}
	if cappedBody, changed, policyErr := enforceOpenAIGPT63PersistentCeilingFromContext(ctx, account, finalModel, preparedBody); policyErr != nil {
		return nil, "", nil, nil, policyErr
	} else if changed {
		preparedBody = cappedBody
	}

	promptCacheKey := strings.TrimSpace(clientPromptCacheKey)
	if promptCacheKey == "" {
		if currentKey, ok := decoded["prompt_cache_key"].(string); ok && currentKey != "" {
			promptCacheKey = currentKey
		} else if codexResult.PromptCacheKey != "" {
			promptCacheKey = codexResult.PromptCacheKey
		}
	}

	view := newOpenAIRequestView(preparedBody)
	serviceTier := normalizeOpenAIServiceTier(view.ServiceTier)
	reasoningEffort := extractOpenAIReasoningEffortFromView(view, finalModel, billingModel, originalModel)
	return preparedBody, promptCacheKey, serviceTier, reasoningEffort, nil
}

func (s *OpenAIGatewayService) doOpenAIVideoDirectHTTP(
	req *http.Request,
	proxyURL string,
	account *Account,
	allowCodexCompression bool,
) (*http.Response, error) {
	reqCtx := WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI)
	reqCtx = WithHTTPUpstreamRedirectsDisabled(reqCtx)
	req = req.WithContext(reqCtx)
	if allowCodexCompression {
		if err := applyCodexRequestCompression(req, account); err != nil {
			return nil, err
		}
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("unexpected redirect status %d", resp.StatusCode)
	}
	return resp, nil
}

func (s *OpenAIGatewayService) extractOpenAIVideoTurnResponseJSON(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	rawBody []byte,
	mappedModel string,
) ([]byte, error) {
	looksSSE := bodyHasSSEFraming(rawBody)
	if isEventStreamResponse(resp.Header) || looksSSE {
		if !looksSSE {
			if _, usageOK := extractOpenAIUsageFromJSONBytes(rawBody); usageOK {
				if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
					observer.ObserveOpenAI(rawBody, strings.TrimSpace(gjson.GetBytes(rawBody, "type").String()))
				}
				return s.correctToolCallsInResponseBody(rawBody), nil
			}
		}
		bodyText := string(rawBody)
		if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
			observeOpenAISSEBody(observer, bodyText)
		}
		terminalType, terminalPayload, terminalOK := extractOpenAISSETerminalEvent(bodyText)
		if terminalOK && (terminalType == "response.failed" || terminalType == "error") {
			msg := extractOpenAISSEErrorMessage(terminalPayload)
			if failoverErr := s.nonStreamingTerminalFailureFailover(c, resp, account, false, terminalType, terminalPayload, msg, mappedModel); failoverErr != nil {
				return nil, openaivideo.NewPostUploadStatusError(failoverErr.StatusCode)
			}
			return nil, openaivideo.NewPostUploadStatusError(http.StatusBadGateway)
		}
		finalResponse, ok := extractCodexFinalResponse(bodyText)
		if !ok && terminalOK {
			finalResponse, ok = extractOpenAINonCompletedTerminalResponse(terminalType, terminalPayload)
		}
		if !ok {
			return nil, openaivideo.NewPostUploadStatusError(http.StatusBadGateway)
		}
		if _, hasUsage := extractOpenAIUsageFromJSONBytes(finalResponse); !hasUsage {
			if sseUsage := s.parseSSEUsageFromBody(bodyText); sseUsage != nil && (sseUsage.InputTokens > 0 || sseUsage.OutputTokens > 0 || sseUsage.CacheReadInputTokens > 0) {
				usageMap := map[string]any{
					"input_tokens":  sseUsage.InputTokens,
					"output_tokens": sseUsage.OutputTokens,
					"total_tokens":  sseUsage.InputTokens + sseUsage.OutputTokens,
				}
				if sseUsage.CacheReadInputTokens > 0 {
					usageMap["input_tokens_details"] = map[string]any{
						"cached_tokens": sseUsage.CacheReadInputTokens,
					}
				}
				if patched, err := sjson.SetBytes(finalResponse, "usage", usageMap); err == nil {
					finalResponse = patched
				}
			}
		}
		if len(gjson.GetBytes(finalResponse, "output").Array()) == 0 {
			if outputJSON, reconstructed := reconstructResponseOutputFromSSE(bodyText); reconstructed {
				if patched, err := sjson.SetRawBytes(finalResponse, "output", outputJSON); err == nil {
					finalResponse = patched
				}
			}
		}
		return s.correctToolCallsInResponseBody(finalResponse), nil
	}

	if !gjson.ValidBytes(rawBody) {
		return nil, openaivideo.NewPostUploadStatusError(http.StatusBadGateway)
	}
	if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
		observer.ObserveOpenAI(rawBody, strings.TrimSpace(gjson.GetBytes(rawBody, "type").String()))
	}
	return s.correctToolCallsInResponseBody(rawBody), nil
}

func (s *OpenAIGatewayService) writeOpenAIVideoLocalError(
	c *gin.Context,
	status int,
	errType string,
	message string,
	cause error,
) error {
	if c != nil && c.Writer != nil && !c.Writer.Written() {
		MarkResponseCommitted(c)
		c.JSON(status, gin.H{
			"error": gin.H{
				"type":    errType,
				"message": message,
			},
		})
	}
	if cause != nil {
		return cause
	}
	return errors.New(message)
}

func (s *OpenAIGatewayService) writeOpenAIVideoPostUploadFailure(c *gin.Context, err error) error {
	if turnErr, ok := errors.AsType[openaivideo.TurnError](err); ok {
		return s.writeOpenAIVideoLocalError(c, turnErr.StatusCode(), "invalid_request_error", turnErr.Error(), turnErr)
	}
	if statusErr, ok := errors.AsType[openaivideo.UpstreamStatusError](err); ok {
		setOpsUpstreamError(c, statusErr.StatusCode(), statusErr.Error(), "")
		switch statusErr.StatusCode() {
		case http.StatusBadRequest:
			return s.writeOpenAIVideoLocalError(c, http.StatusBadRequest, "invalid_request_error", "Video upstream rejected the request", statusErr)
		case http.StatusTooManyRequests:
			return s.writeOpenAIVideoLocalError(c, http.StatusTooManyRequests, "rate_limit_error", "Upstream rate limit exceeded, please retry later", statusErr)
		case http.StatusUnprocessableEntity:
			return s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", statusErr.Error(), statusErr)
		default:
			return s.writeOpenAIVideoLocalError(c, http.StatusBadGateway, "upstream_error", "Video upstream request failed", statusErr)
		}
	}
	return s.writeOpenAIVideoLocalError(c, http.StatusBadGateway, "upstream_error", "Video upstream request failed", err)
}

func openAIUsageHasBillableTokens(u OpenAIUsage) bool {
	return u.InputTokens > 0 ||
		u.OutputTokens > 0 ||
		u.CacheReadInputTokens > 0 ||
		u.CacheCreationInputTokens > 0 ||
		u.ImageInputTokens > 0 ||
		u.ImageOutputTokens > 0
}

func accumulateOpenAIUsage(dst *OpenAIUsage, add OpenAIUsage) {
	if dst == nil {
		return
	}
	dst.InputTokens += add.InputTokens
	dst.ImageInputTokens += add.ImageInputTokens
	dst.ImageCacheReadTokens += add.ImageCacheReadTokens
	dst.OutputTokens += add.OutputTokens
	dst.CacheCreationInputTokens += add.CacheCreationInputTokens
	dst.CacheCreation5mTokens += add.CacheCreation5mTokens
	dst.CacheCreation1hTokens += add.CacheCreation1hTokens
	dst.CacheCreation30mInputTokens += add.CacheCreation30mInputTokens
	dst.CacheCreation12hInputTokens += add.CacheCreation12hInputTokens
	dst.CacheReadInputTokens += add.CacheReadInputTokens
	dst.ImageOutputTokens += add.ImageOutputTokens
	if add.cacheCreationInputTokensPresent {
		dst.cacheCreationInputTokensPresent = true
	}
}
