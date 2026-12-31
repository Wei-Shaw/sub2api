package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func buildGeminiAIStudioInteractionsURL(baseURL string) (string, error) {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmedBase == "" {
		return "", errors.New("gemini base url is required")
	}
	return trimmedBase + "/v1beta/interactions", nil
}

func buildVertexGeminiInteractionsURL(account *Account, model string) (string, error) {
	if account.IsVertexAPIKey() && account.VertexProjectID() == "" {
		return fmt.Sprintf("https://%s/v1/interactions", vertexGlobalHost), nil
	}
	projectID := strings.TrimSpace(account.VertexProjectID())
	if projectID == "" {
		return "", errors.New("vertex project_id is required")
	}
	location := strings.TrimSpace(vertexGeminiRequestLocation(account, model, ""))
	if location == "" {
		location = vertexDefaultLocation
	}
	if !vertexLocationPattern.MatchString(location) {
		return "", fmt.Errorf("invalid vertex location: %s", location)
	}
	host := vertexAPIHost(location)
	return fmt.Sprintf(
		"https://%s/v1/projects/%s/locations/%s/interactions",
		host,
		url.PathEscape(projectID),
		url.PathEscape(location),
	), nil
}

// IsGeminiInteractionsSupportedAccount reports whether the account can serve
// Gemini Interactions API requests (Code Assist OAuth with project_id cannot).
func IsGeminiInteractionsSupportedAccount(account *Account) bool {
	if account == nil || account.Platform != PlatformGemini {
		return false
	}
	switch account.Type {
	case AccountTypeAPIKey, AccountTypeServiceAccount:
		return true
	case AccountTypeOAuth:
		return strings.TrimSpace(account.GetCredential("project_id")) == ""
	default:
		return false
	}
}

// ForwardInteractions forwards Gemini Interactions API requests (POST /v1beta/interactions)
// to AI Studio or Vertex AI while preserving all generation_config/image_config fields.
func (s *GeminiMessagesCompatService) ForwardInteractions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	originalModel string,
	stream bool,
	body []byte,
) (*ForwardResult, string, error) {
	beginUpstreamResponseModelObservation(c)
	beginGeminiImageOutputObservation(c)
	startTime := time.Now()

	if strings.TrimSpace(originalModel) == "" {
		return nil, "", s.writeGoogleError(c, http.StatusBadRequest, "Missing model in request body")
	}
	if len(body) == 0 {
		return nil, "", s.writeGoogleError(c, http.StatusBadRequest, "Request body is empty")
	}

	mappedModel := account.GetMappedModel(originalModel)
	if geminiImageGenerationDenied(c, body, originalModel, mappedModel) {
		return nil, "", s.writeGoogleError(c, http.StatusBadRequest, ImageGenerationPermissionMessage())
	}

	forwardBody := body
	if currentModel := strings.TrimSpace(gjson.GetBytes(body, "model").String()); currentModel != mappedModel {
		updated, err := sjson.SetBytes(body, "model", mappedModel)
		if err != nil {
			return nil, "", s.writeGoogleError(c, http.StatusBadRequest, "Invalid JSON request body")
		}
		forwardBody = updated
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	var requestIDHeader string
	var buildReq func(ctx context.Context) (*http.Request, string, error)

	switch account.Type {
	case AccountTypeAPIKey:
		buildReq = func(ctx context.Context) (*http.Request, string, error) {
			apiKey := account.GetCredential("api_key")
			if strings.TrimSpace(apiKey) == "" {
				return nil, "", errors.New("gemini api_key not configured")
			}
			baseURL := account.GetGeminiBaseURL(geminicli.AIStudioBaseURL)
			normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
			if err != nil {
				return nil, "", err
			}
			fullURL, err := buildGeminiAIStudioInteractionsURL(normalizedBaseURL)
			if err != nil {
				return nil, "", err
			}
			upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader(forwardBody))
			if err != nil {
				return nil, "", err
			}
			upstreamReq.Header.Set("Content-Type", "application/json")
			upstreamReq.Header.Set("x-goog-api-key", apiKey)
			return upstreamReq, "x-request-id", nil
		}
		requestIDHeader = "x-request-id"

	case AccountTypeOAuth:
		if strings.TrimSpace(account.GetCredential("project_id")) != "" {
			return nil, "", s.writeGoogleError(c, http.StatusBadRequest, "Code Assist OAuth accounts do not support Interactions API")
		}
		buildReq = func(ctx context.Context) (*http.Request, string, error) {
			if s.tokenProvider == nil {
				return nil, "", errors.New("gemini token provider not configured")
			}
			accessToken, err := s.tokenProvider.GetAccessToken(ctx, account)
			if err != nil {
				return nil, "", err
			}
			baseURL := account.GetGeminiBaseURL(geminicli.AIStudioBaseURL)
			normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
			if err != nil {
				return nil, "", err
			}
			fullURL, err := buildGeminiAIStudioInteractionsURL(normalizedBaseURL)
			if err != nil {
				return nil, "", err
			}
			upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader(forwardBody))
			if err != nil {
				return nil, "", err
			}
			upstreamReq.Header.Set("Content-Type", "application/json")
			upstreamReq.Header.Set("Authorization", "Bearer "+accessToken)
			return upstreamReq, "x-request-id", nil
		}
		requestIDHeader = "x-request-id"

	case AccountTypeServiceAccount:
		buildReq = func(ctx context.Context) (*http.Request, string, error) {
			fullURL, err := buildVertexGeminiInteractionsURL(account, mappedModel)
			if err != nil {
				return nil, "", err
			}
			upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader(forwardBody))
			if err != nil {
				return nil, "", err
			}
			upstreamReq.Header.Set("Content-Type", "application/json")
			if err := setVertexGeminiAuth(ctx, upstreamReq, account, s.tokenProvider); err != nil {
				return nil, "", err
			}
			return upstreamReq, "x-request-id", nil
		}
		requestIDHeader = "x-request-id"

	default:
		return nil, "", s.writeGoogleError(c, http.StatusBadGateway, "Unsupported account type: "+account.Type)
	}

	var resp *http.Response
	var checkedPolicy *ErrorPolicyResult
	finalErrorHandled := false
	maxAttempts := s.geminiMaxAttemptsPerAccount()
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		finalErrorHandled = false
		upstreamReq, idHeader, err := buildReq(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, "", err
			}
			if failoverErr := s.handleVertexServiceAccountNotFound(ctx, c, account, err); failoverErr != nil {
				return nil, "", failoverErr
			}
			return nil, "", s.writeGoogleError(c, http.StatusBadGateway, err.Error())
		}
		requestIDHeader = idHeader

		resp, err = s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
		if err != nil {
			return nil, "", s.handleUpstreamTransportError(ctx, c, account, err)
		}

		checked, rebuilt := s.checkErrorPolicyInLoop(ctx, account, resp, mappedModel)
		resp = rebuilt
		checkedPolicy = checked
		if checked != nil && *checked != ErrorPolicyNone {
			break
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
				finalErrorHandled = true
				s.handleGeminiUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody)
			}
			if attempt < maxAttempts {
				upstreamReqID := resp.Header.Get(requestIDHeader)
				if upstreamReqID == "" {
					upstreamReqID = resp.Header.Get("x-goog-request-id")
				}
				upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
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
				sleepGeminiBackoff(attempt)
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
	if requestID != "" {
		c.Header("x-request-id", requestID)
	}

	if resp.StatusCode >= 400 {
		respBody := s.readUpstreamErrorBody(resp)
		appendFailoverEvent := func() {
			upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
			upstreamDetail := ""
			if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
				maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
				if maxBytes <= 0 {
					maxBytes = 2048
				}
				upstreamDetail = truncateString(string(respBody), maxBytes)
			}
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  requestID,
				Kind:               "failover",
				Message:            upstreamMsg,
				Detail:             upstreamDetail,
			})
		}

		if s.rateLimitService != nil {
			policy := s.finalErrorPolicy(ctx, account, resp.StatusCode, respBody, mappedModel, checkedPolicy)
			switch policy {
			case ErrorPolicySkipped:
				if failoverErr := s.skippedErrorPolicyFailoverError(c, account, resp.StatusCode, respBody, requestID); failoverErr != nil {
					return nil, "", failoverErr
				}
				if account.IsCustomErrorCodesEnabled() {
					return nil, "", s.writeGeminiCustomCodeSkippedError(c, account, resp.StatusCode, requestID, respBody, func() {
						_ = s.writeGoogleError(c, http.StatusInternalServerError, geminiCustomCodeSkippedClientMessage)
					})
				}
				return nil, "", s.writeGeminiNativeUpstreamError(c, account, resp, respBody, requestID, false)
			case ErrorPolicyMatched, ErrorPolicyTempUnscheduled:
				if policy == ErrorPolicyMatched && !finalErrorHandled {
					s.handleGeminiUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody)
				}
				appendFailoverEvent()
				return nil, "", &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody}
			}
		}

		if !finalErrorHandled {
			s.handleGeminiUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody)
		}
		if s.shouldFailoverGeminiUpstreamError(resp.StatusCode) {
			appendFailoverEvent()
			return nil, "", &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody}
		}
		return nil, "", s.writeGeminiNativeUpstreamError(c, account, resp, respBody, requestID, false)
	}

	var usage *ClaudeUsage
	var firstTokenMs *int
	clientDisconnect := false
	streamFinished := false
	sawNonImageOutput := false
	interactionFailed := false
	var interactionID string
	var terminalPayload []byte

	isSSEStream := stream && strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	if isSSEStream {
		streamRes, err := s.handleInteractionsStreamingResponse(c, resp, startTime, account, requestID)
		if err != nil {
			return nil, "", err
		}
		usage = streamRes.usage
		firstTokenMs = streamRes.firstTokenMs
		clientDisconnect = streamRes.clientDisconnect
		streamFinished = streamRes.finished
		sawNonImageOutput = streamRes.sawNonImageOutput
		interactionFailed = streamRes.failed
		interactionID = streamRes.interactionID
		terminalPayload = streamRes.lastInteractionBody
	} else {
		usageResp, respBody, failed, err := s.handleInteractionsNonStreamingResponse(c, resp, account, requestID)
		if err != nil {
			return nil, "", err
		}
		usage = usageResp
		interactionFailed = failed
		interactionID = extractGeminiInteractionIDFromPayload(respBody)
		terminalPayload = respBody
	}

	if usage == nil {
		usage = &ClaudeUsage{}
	}
	if interactionFailed {
		interactionID = ""
	}

	imageInputSize := extractGeminiImageInputSize(body)
	imageSize := normalizeOpenAIImageSizeTier(imageInputSize)
	imageCount := observedGeminiImageOutputs(c)
	complete := (isSSEStream && streamFinished) || (!isSSEStream && !clientDisconnect)
	nonImageStream := sawNonImageOutput && usage.ImageOutputTokens == 0
	if imageCount == 0 && !interactionFailed && complete && !nonImageStream && !hasExplicitNonImageInteractionOutput(terminalPayload, usage) {
		imageCount = resolveGeminiImageCount(c, originalModel, mappedModel)
	}

	return &ForwardResult{
		RequestID:                     requestID,
		UpstreamHeaders:               resp.Header,
		Usage:                         *usage,
		Model:                         originalModel,
		UpstreamModel:                 mappedModel,
		UpstreamResponseModel:         observedUpstreamResponseModel(c),
		UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
		Stream:                        stream,
		ReasoningEffort:               extractGeminiReasoningEffortFromBody(body),
		Duration:                      time.Since(startTime),
		FirstTokenMs:                  firstTokenMs,
		ClientDisconnect:              clientDisconnect,
		ImageEndpoint:                 imageCount > 0,
		ImageCount:                    imageCount,
		ImageSize:                     imageSize,
		ImageInputSize:                imageInputSize,
		UpstreamPriceMultiplier:       VertexUpstreamPriceMultiplier(account, mappedModel, ""),
	}, interactionID, nil
}

func (s *GeminiMessagesCompatService) handleInteractionsNonStreamingResponse(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	upstreamRequestID string,
) (*ClaudeUsage, []byte, bool, error) {
	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, nil, false, err
	}

	observeInteractionMetadata(c, respBody)
	observeGeminiInteractionImageOutputs(c, respBody)

	failed := false
	if sig, ok := detectGeminiInteractionFailureSignal(respBody); ok {
		failed = true
		s.markGeminiResponseSignal(c, account, sig, false, upstreamRequestID)
	} else if isGeminiInteractionEmptyResponseBody(respBody) {
		failed = true
		s.markGeminiEmptyResponse(c, account, false, upstreamRequestID)
	}

	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	c.Data(resp.StatusCode, contentType, respBody)

	if u := extractGeminiInteractionUsage(respBody); u != nil {
		return u, respBody, failed, nil
	}
	return &ClaudeUsage{}, respBody, failed, nil
}

type geminiInteractionsStreamResult struct {
	usage               *ClaudeUsage
	firstTokenMs        *int
	clientDisconnect    bool
	finished            bool
	failed              bool
	interactionID       string
	lastInteractionBody []byte
	sawNonImageOutput   bool
}

func (s *GeminiMessagesCompatService) handleInteractionsStreamingResponse(
	c *gin.Context,
	resp *http.Response,
	startTime time.Time,
	account *Account,
	upstreamRequestID string,
) (*geminiInteractionsStreamResult, error) {
	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}

	c.Status(resp.StatusCode)
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "text/event-stream; charset=utf-8"
	}
	c.Header("Content-Type", contentType)

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		return nil, errors.New("streaming not supported")
	}

	reader := newBoundedSSELineReader(resp.Body, s.cfg)
	usage := &ClaudeUsage{}
	var firstTokenMs *int
	clientDisconnect := false
	finished := false
	failed := false
	sawDataEvent := false
	var bestSignal geminiResponseSignal
	var lastInteractionBody []byte
	tracker := newInteractionStreamImageTracker()

	for {
		line, err := reader.ReadLineString()
		if len(line) > 0 && (err == nil || errors.Is(err, io.EOF)) {
			trimmed := strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload != "" && payload != "[DONE]" {
					sawDataEvent = true
					rawBytes := []byte(payload)
					if u := extractGeminiInteractionUsage(rawBytes); u != nil {
						usage = u
					}
					observeInteractionMetadata(c, rawBytes)
					if count := tracker.Observe(rawBytes); count > 0 {
						recordObservedGeminiImageCount(c, count)
					}
					if sig, ok := detectGeminiInteractionFailureSignal(rawBytes); ok {
						failed = true
						finished = true
						if sig.Kind > bestSignal.Kind {
							bestSignal = sig
						}
					}
					if interaction := gjson.GetBytes(rawBytes, "interaction"); interaction.IsObject() {
						lastInteractionBody = []byte(interaction.Raw)
						switch strings.ToLower(strings.TrimSpace(interaction.Get("status").String())) {
						case "completed":
							finished = true
						case "failed", "cancelled", "canceled":
							finished = true
							failed = true
						}
					} else if isTopLevelInteractionObject(rawBytes) {
						lastInteractionBody = append([]byte(nil), rawBytes...)
						switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(rawBytes, "status").String())) {
						case "completed":
							finished = true
						case "failed", "cancelled", "canceled":
							finished = true
							failed = true
						}
					}
					switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(rawBytes, "event_type").String())) {
					case "interaction.completed", "interaction.complete":
						finished = true
					case "interaction.failed", "error":
						finished = true
						failed = true
					}
					if firstTokenMs == nil {
						ms := int(time.Since(startTime).Milliseconds())
						firstTokenMs = &ms
					}
				}
			}
			_, _ = io.WriteString(c.Writer, line)
			flusher.Flush()
		}

		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if !geminiStreamAbortedWithBillableOutput(c, err, usage) {
				return nil, err
			}
			clientDisconnect = true
			logger.LegacyPrintf("service.gemini_interactions", "[GeminiAPI] Client disconnected during interactions stream (account=%d), billing collected usage: %v", account.ID, err)
			break
		}
	}

	if !clientDisconnect {
		if bestSignal.Kind != geminiSignalNone {
			s.markGeminiResponseSignal(c, account, bestSignal, true, upstreamRequestID)
		} else if !sawDataEvent {
			failed = true
			s.markGeminiEmptyResponse(c, account, true, upstreamRequestID)
		}
	}

	return &geminiInteractionsStreamResult{
		usage:               usage,
		firstTokenMs:        firstTokenMs,
		clientDisconnect:    clientDisconnect,
		finished:            finished,
		failed:              failed,
		interactionID:       extractGeminiInteractionIDFromPayload(lastInteractionBody),
		lastInteractionBody: lastInteractionBody,
		sawNonImageOutput:   tracker.sawNonImageOutput,
	}, nil
}

func extractGeminiInteractionIDFromPayload(payload []byte) string {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return ""
	}
	if id := strings.TrimSpace(gjson.GetBytes(payload, "id").String()); id != "" {
		return id
	}
	return strings.TrimSpace(gjson.GetBytes(payload, "interaction.id").String())
}

func isTopLevelInteractionObject(rawBytes []byte) bool {
	if !gjson.ValidBytes(rawBytes) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(gjson.GetBytes(rawBytes, "object").String()), "interaction") {
		return true
	}
	return !gjson.GetBytes(rawBytes, "event_type").Exists() && gjson.GetBytes(rawBytes, "id").Type == gjson.String
}

func recordObservedGeminiImageCount(c *gin.Context, count int) {
	counter := geminiImageOutputCounterFromContext(c)
	if counter == nil {
		return
	}
	if count > counter.count {
		counter.count = count
	}
}

func observeInteractionMetadata(c *gin.Context, payload []byte) {
	if !gjson.ValidBytes(payload) {
		return
	}
	observer := upstreamResponseModelObserverFromContext(c)
	if observer == nil {
		observer = beginUpstreamResponseModelObservation(c)
	}
	model := strings.TrimSpace(gjson.GetBytes(payload, "interaction.model").String())
	if model == "" {
		model = strings.TrimSpace(gjson.GetBytes(payload, "model").String())
	}
	if model != "" {
		observer.Observe(model, false)
	}
}

// extractGeminiInteractionUsage parses token usage from Interactions API payloads
// (supporting usage / usage_metadata / usageMetadata in both snake_case and camelCase,
// and falling back to generateContent usageMetadata).
func extractGeminiInteractionUsage(data []byte) *ClaudeUsage {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return nil
	}
	var usage gjson.Result
	for _, path := range []string{
		"interaction.usage",
		"interaction.usage_metadata",
		"interaction.usageMetadata",
		"usage",
		"usage_metadata",
		"usageMetadata",
	} {
		candidate := gjson.GetBytes(data, path)
		if candidate.IsObject() {
			usage = candidate
			break
		}
	}
	if !usage.IsObject() {
		return extractGeminiUsage(data)
	}

	firstField := func(obj gjson.Result, keys ...string) gjson.Result {
		for _, k := range keys {
			if v := obj.Get(k); v.Exists() && v.Type != gjson.Null {
				return v
			}
		}
		return gjson.Result{}
	}

	input := firstField(usage, "total_input_tokens", "totalInputTokens")
	cached := firstField(usage, "total_cached_tokens", "totalCachedTokens")
	output := firstField(usage, "total_output_tokens", "totalOutputTokens")
	thought := firstField(usage, "total_thought_tokens", "totalThoughtTokens")

	var imageTokens gjson.Result
	for _, key := range []string{"output_tokens_by_modality", "outputTokensByModality"} {
		details := usage.Get(key)
		if !details.Exists() {
			continue
		}
		details.ForEach(func(_, detail gjson.Result) bool {
			if strings.EqualFold(strings.TrimSpace(detail.Get("modality").String()), "IMAGE") {
				imageTokens = firstField(detail, "tokens", "token_count", "tokenCount")
				return false
			}
			return true
		})
		if imageTokens.Exists() {
			break
		}
	}

	if !input.Exists() && !cached.Exists() && !output.Exists() &&
		!thought.Exists() && !imageTokens.Exists() {
		return extractGeminiUsage(data)
	}

	cacheReadTokens := int(cached.Int())
	return &ClaudeUsage{
		InputTokens:          max(int(input.Int())-cacheReadTokens, 0),
		OutputTokens:         int(output.Int() + thought.Int()),
		CacheReadInputTokens: cacheReadTokens,
		ImageOutputTokens:    int(imageTokens.Int()),
	}
}

func isGeminiInteractionEmptyResponseBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return true
	}
	if !gjson.ValidBytes(trimmed) {
		return false
	}
	parsed := gjson.ParseBytes(trimmed)
	if !parsed.IsObject() {
		return false
	}
	hasKeys := false
	parsed.ForEach(func(_, _ gjson.Result) bool {
		hasKeys = true
		return false
	})
	return !hasKeys
}

func hasExplicitNonImageInteractionOutput(payload []byte, usage *ClaudeUsage) bool {
	if usage != nil && usage.ImageOutputTokens > 0 {
		return false
	}
	images, nonImage := interactionOutputSummary(payload)
	return nonImage && images == 0
}

type interactionOutputClass int

const (
	interactionIgnored interactionOutputClass = iota
	interactionThought
	interactionToolCall
	interactionModelContent
)

// A model tool call is explicit output, but its arguments are never generated images.
func classifyInteractionOutput(item gjson.Result) interactionOutputClass {
	if !item.IsObject() {
		return interactionIgnored
	}
	switch strings.ToLower(strings.TrimSpace(item.Get("role").String())) {
	case "", "model", "assistant":
	default:
		return interactionIgnored
	}
	kind := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	if item.Get("thought").Bool() || kind == "thought" {
		return interactionThought
	}
	switch kind {
	case "function_call", "tool_call", "tool_use":
		return interactionToolCall
	case "user", "input", "user_input", "function_result", "function_response",
		"tool_result", "tool_response", "code_execution", "code_execution_result", "system":
		return interactionIgnored
	}
	return interactionModelContent
}

func detectGeminiInteractionFailureSignal(payload []byte) (geminiResponseSignal, bool) {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return geminiResponseSignal{}, false
	}
	root := gjson.ParseBytes(payload)
	eventType := strings.ToLower(strings.TrimSpace(root.Get("event_type").String()))
	interaction := root
	if nested := root.Get("interaction"); nested.IsObject() {
		interaction = nested
	}
	status := strings.ToLower(strings.TrimSpace(interaction.Get("status").String()))

	errObj := root.Get("error")
	if !errObj.IsObject() {
		errObj = interaction.Get("error")
	}

	isFailureEvent := errObj.IsObject() ||
		eventType == "error" ||
		eventType == "interaction.failed" ||
		status == "failed" ||
		status == "cancelled" ||
		status == "canceled"
	if !isFailureEvent {
		return detectGeminiResponseSignal(payload)
	}

	rawCode := ""
	httpStatus := 0
	message := ""
	if errObj.IsObject() {
		if codeField := errObj.Get("code"); codeField.Type == gjson.Number {
			if n := int(codeField.Int()); n >= 400 && n <= 599 {
				httpStatus = n
			}
		} else if codeField.Type == gjson.String {
			rawCode = strings.TrimSpace(codeField.String())
		}
		if rawStatus := strings.TrimSpace(errObj.Get("status").String()); rawStatus != "" {
			if rawCode == "" {
				rawCode = rawStatus
			}
			if httpStatus == 0 {
				httpStatus = geminiGoogleStatusToHTTPStatus(strings.ToUpper(rawStatus))
			}
		}
		message = strings.TrimSpace(errObj.Get("message").String())
	}
	if message == "" {
		for _, path := range []string{"status_details.message", "failure_reason", "message"} {
			if m := strings.TrimSpace(interaction.Get(path).String()); m != "" {
				message = m
				break
			}
		}
	}
	if message == "" {
		if status == "cancelled" || status == "canceled" {
			message = "Gemini interaction was cancelled"
		} else {
			message = "Gemini interaction failed"
		}
	}
	upperCode := strings.ToUpper(strings.TrimSpace(rawCode))
	switch upperCode {
	case "INVALID_REQUEST", "INVALID_REQUEST_ERROR", "INVALID_ARGUMENT", "FAILED_PRECONDITION", "OUT_OF_RANGE",
		"SAFETY", "IMAGE_SAFETY", "PROHIBITED_CONTENT", "IMAGE_PROHIBITED_CONTENT", "CONTENT_FILTER", "BLOCKLIST", "RECITATION":
		reason := upperCode
		return geminiResponseSignal{
			Kind:    geminiSignalContentFilter,
			Reason:  reason,
			Message: message,
			Status:  http.StatusBadRequest,
		}, true
	}
	if status == "cancelled" || status == "canceled" {
		return geminiResponseSignal{
			Kind:    geminiSignalContentFilter,
			Reason:  "CANCELLED",
			Message: message,
			Status:  http.StatusBadRequest,
		}, true
	}
	if httpStatus == 0 {
		switch upperCode {
		case "RESOURCE_EXHAUSTED", "RATE_LIMIT_EXCEEDED", "RATE_LIMIT":
			httpStatus = http.StatusTooManyRequests
		case "UNAUTHENTICATED":
			httpStatus = http.StatusUnauthorized
		case "PERMISSION_DENIED":
			httpStatus = http.StatusForbidden
		case "NOT_FOUND":
			httpStatus = http.StatusNotFound
		case "UNAVAILABLE", "OVERLOADED":
			httpStatus = http.StatusServiceUnavailable
		case "DEADLINE_EXCEEDED":
			httpStatus = http.StatusGatewayTimeout
		default:
			httpStatus = http.StatusBadGateway
		}
	}
	reason := upperCode
	if reason == "" {
		reason = "INTERACTION_FAILED"
	}
	return geminiResponseSignal{
		Kind:    geminiSignalError,
		Reason:  reason,
		Message: message,
		Status:  httpStatus,
		Detail:  truncateString(string(payload), 2048),
	}, true
}

func observeGeminiInteractionImageOutputs(c *gin.Context, payload []byte) {
	if count := countGeminiInteractionImageOutputs(payload); count > 0 {
		recordObservedGeminiImageCount(c, count)
	}
}

type interactionContentKey struct {
	step    int
	content int // -1 for standalone content frames identified only by index
}

// interactionStreamImageTracker tracks image outputs across incremental SSE events
// while skipping non-model steps and deduplicating SVG + PNG preview pairs.
type interactionStreamImageTracker struct {
	sawNonImageOutput bool
	skippedSteps      map[int]interactionOutputClass
	skippedContents   map[interactionContentKey]interactionOutputClass
	deltaRaster       int
	deltaSVG          int
	snapshotMax       int
	seenDeltaKeys     map[string]struct{}
}

func newInteractionStreamImageTracker() *interactionStreamImageTracker {
	return &interactionStreamImageTracker{
		skippedSteps:    make(map[int]interactionOutputClass),
		skippedContents: make(map[interactionContentKey]interactionOutputClass),
		seenDeltaKeys:   make(map[string]struct{}),
	}
}

func (t *interactionStreamImageTracker) Observe(payload []byte) int {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return 0
	}
	root := gjson.ParseBytes(payload)

	frameClass := classifyInteractionOutput(root)
	key := interactionContentKey{step: -1, content: -1}
	if index := root.Get("index"); index.Exists() {
		key.step = int(index.Int())
	}
	if index := root.Get("content_index"); index.Exists() {
		key.content = int(index.Int())
	} else if index := root.Get("output_index"); index.Exists() {
		key.content = int(index.Int())
	}

	// A skipped step excludes every child. A skipped content item must not
	// hide sibling images in the same model step.
	for _, field := range []string{"step", "content"} {
		part := root.Get(field)
		if !part.IsObject() {
			continue
		}
		if index := part.Get("index"); index.Exists() && (field == "step" || key.step < 0) {
			key.step = int(index.Int())
		}
		class := classifyInteractionOutput(part)
		if _, skipped := t.skippedSteps[key.step]; !skipped && frameClass == interactionModelContent && class == interactionToolCall {
			t.sawNonImageOutput = true
		}
		if key.step >= 0 && (class != interactionModelContent || frameClass != interactionModelContent) {
			if frameClass != interactionModelContent {
				class = frameClass
			}
			if field == "step" {
				t.skippedSteps[key.step] = class
			} else {
				t.skippedContents[key] = class
			}
		}
	}

	// Count complete snapshot frames (e.g. interaction.completed).
	snap, nonImage := interactionOutputSummary(payload)
	t.snapshotMax = max(t.snapshotMax, snap)
	t.sawNonImageOutput = t.sawNonImageOutput || nonImage

	// Accumulate model incremental image deltas when final frames omit outputs.
	if delta := root.Get("delta"); delta.IsObject() {
		deltaClass := classifyInteractionOutput(delta)
		stepClass, stepSkipped := t.skippedSteps[key.step]
		contentClass, contentSkipped := t.skippedContents[key]
		if frameClass == interactionIgnored || deltaClass == interactionIgnored ||
			(stepSkipped && stepClass != interactionThought) ||
			(contentSkipped && contentClass == interactionIgnored) {
			return max(t.snapshotMax, max(t.deltaRaster, t.deltaSVG))
		}
		if stepClass == interactionThought || contentClass == interactionThought ||
			frameClass == interactionThought || deltaClass == interactionThought ||
			contentClass == interactionToolCall {
			// An image embedded in thought or tool-call content must not reappear
			// as a fallback image when completion omits the output snapshot.
			if interactionItemImageKind(delta) != geminiImagePartNone {
				t.sawNonImageOutput = true
			}
			return max(t.snapshotMax, max(t.deltaRaster, t.deltaSVG))
		}
		if frameClass == interactionToolCall || deltaClass == interactionToolCall {
			t.sawNonImageOutput = true
			return max(t.snapshotMax, max(t.deltaRaster, t.deltaSVG))
		}
		if strings.TrimSpace(delta.Get("text").String()) != "" {
			t.sawNonImageOutput = true
		}
		kind := interactionOutputImageKind(delta)
		if kind != geminiImagePartNone {
			dedupKey := ""
			if key.step >= 0 && key.content >= 0 {
				dedupKey = fmt.Sprintf("%d:%d:%d", key.step, key.content, kind)
			}
			alreadySeen := false
			if dedupKey != "" {
				if _, exists := t.seenDeltaKeys[dedupKey]; exists {
					alreadySeen = true
				} else {
					t.seenDeltaKeys[dedupKey] = struct{}{}
				}
			}
			if !alreadySeen {
				switch kind {
				case geminiImagePartRaster:
					t.deltaRaster++
				case geminiImagePartSVG:
					t.deltaSVG++
				}
			}
		}
	}

	return max(t.snapshotMax, max(t.deltaRaster, t.deltaSVG))
}

// countGeminiInteractionImageOutputs counts billable image outputs in Interactions API
// responses (top-level outputs, or steps[].outputs when top-level outputs is empty or absent),
// skipping thought blocks and counting SVG + preview pairs without double-charging.
func countGeminiInteractionImageOutputs(payload []byte) int {
	images, _ := interactionOutputSummary(payload)
	return images
}

func interactionOutputSummary(payload []byte) (images int, nonImage bool) {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return 0, false
	}
	root := gjson.ParseBytes(payload)
	if interaction := root.Get("interaction"); interaction.IsObject() {
		root = interaction
	}
	visit := func(outputs gjson.Result) {
		raster, svg := 0, 0
		outputs.ForEach(func(_, item gjson.Result) bool {
			switch classifyInteractionOutput(item) {
			case interactionThought:
				nonImage = nonImage || interactionItemImageKind(item) != geminiImagePartNone
			case interactionToolCall:
				nonImage = true
			case interactionModelContent:
				switch interactionItemImageKind(item) {
				case geminiImagePartRaster:
					raster++
				case geminiImagePartSVG:
					svg++
				default:
					nonImage = nonImage || strings.TrimSpace(item.Get("text").String()) != ""
				}
			}
			return true
		})
		images += max(raster, svg)
	}
	// Nonempty outputs supersede step snapshots of the same content.
	if outputs := root.Get("outputs"); outputs.IsArray() && outputs.Get("0").Exists() {
		visit(outputs)
		return images, nonImage
	}
	root.Get("steps").ForEach(func(_, step gjson.Result) bool {
		switch classifyInteractionOutput(step) {
		case interactionThought:
			// Thought images are explicit exclusions, not missing output.
			nonImage = nonImage || interactionItemImageKind(step) != geminiImagePartNone
			for _, field := range []string{"outputs", "content"} {
				if items := step.Get(field); items.IsArray() && !nonImage {
					items.ForEach(func(_, item gjson.Result) bool {
						nonImage = interactionItemImageKind(item) != geminiImagePartNone
						return !nonImage
					})
				}
			}
		case interactionToolCall:
			nonImage = true
		case interactionModelContent:
			if outputs := step.Get("outputs"); outputs.IsArray() && outputs.Get("0").Exists() {
				visit(outputs)
			} else if content := step.Get("content"); content.IsArray() {
				visit(content)
			}
		}
		return true
	})
	if images == 0 {
		images = countGeminiImageOutputs(payload)
	}
	return images, nonImage
}

func interactionOutputImageKind(item gjson.Result) geminiImagePartKind {
	if classifyInteractionOutput(item) != interactionModelContent {
		return geminiImagePartNone
	}
	return interactionItemImageKind(item)
}

func interactionItemImageKind(item gjson.Result) geminiImagePartKind {
	itemType := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	mimeType := item.Get("mime_type")
	if !mimeType.Exists() {
		mimeType = item.Get("mimeType")
	}
	normalizedMIME := strings.ToLower(strings.TrimSpace(mimeType.String()))
	kind := geminiImageKindForMIME(normalizedMIME)
	if kind == geminiImagePartNone && itemType == "image" {
		kind = geminiImagePartRaster
	}
	if kind == geminiImagePartNone {
		return geminiImagePartNone
	}
	for _, field := range []string{"data", "uri", "url", "file_uri", "fileUri"} {
		val := item.Get(field)
		if val.Type == gjson.String && strings.TrimSpace(val.String()) != "" {
			return kind
		}
	}
	return geminiImagePartNone
}
