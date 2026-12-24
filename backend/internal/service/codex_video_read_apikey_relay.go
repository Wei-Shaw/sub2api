package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	openAIVideoAPIKeyFilesPurpose     = "user_data"
	openAIVideoAPIKeyUploadTimeout    = openaivideo.DefaultUploadTimeout
	openAIVideoAPIKeyDeleteTimeout    = 5 * time.Second
	maxOpenAIAPIKeyFilesResponseBytes = 1 << 20
	maxOpenAIAPIKeyFileIDLen          = 256
)

func (s *OpenAIGatewayService) resolveOpenAIAPIKeyVideoReadURLs(account *Account) (filesURL, responsesURL string, err error) {
	if account == nil || account.Type != AccountTypeAPIKey {
		return "", "", errors.New("account must be an OpenAI API key account")
	}
	baseURL := strings.TrimSpace(account.GetOpenAIBaseURL())
	if baseURL == "" {
		baseURL = "https://api.openai.com"
	}
	validatedURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return "", "", err
	}
	return buildOpenAIFilesURL(validatedURL), buildOpenAIResponsesURLForPlatform(account.Platform, validatedURL), nil
}

func resolveOpenAIAPIKeyVideoHeaderTimeout(idleTimeout time.Duration) time.Duration {
	if idleTimeout <= 0 {
		return 0
	}
	return idleTimeout * openaivideo.MaxInferenceTurns
}

func isValidUpstreamVideoFileID(id string) bool {
	if len(id) == 0 || len(id) > maxOpenAIAPIKeyFileIDLen {
		return false
	}
	if id == "." || id == ".." || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
		switch c {
		case '/', '\\', '?', '#', '%':
			return false
		}
	}
	return true
}

func sanitizeMultipartHeaderFilename(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	buf := make([]byte, 0, len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f || c == '"' || c == '\\' {
			continue
		}
		buf = append(buf, c)
	}
	cleaned := strings.TrimSpace(string(buf))
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "video.mp4"
	}
	return cleaned
}

func buildZeroCopyVideoMultipartBody(filename string, videoData []byte) (contentType string, contentLength int64, openBody func() io.ReadCloser) {
	boundary := multipart.NewWriter(io.Discard).Boundary()
	safeFilename := sanitizeMultipartHeaderFilename(filename)

	prefixBytes := []byte("--" + boundary +
		"\r\nContent-Disposition: form-data; name=\"purpose\"\r\n\r\n" +
		openAIVideoAPIKeyFilesPurpose +
		"\r\n--" + boundary +
		"\r\nContent-Disposition: form-data; name=\"file\"; filename=\"" +
		safeFilename +
		"\"\r\nContent-Type: video/mp4\r\n\r\n")
	suffixBytes := []byte("\r\n--" + boundary + "--\r\n")
	contentType = "multipart/form-data; boundary=" + boundary
	contentLength = int64(len(prefixBytes)) + int64(len(videoData)) + int64(len(suffixBytes))
	openBody = func() io.ReadCloser {
		return io.NopCloser(io.MultiReader(
			bytes.NewReader(prefixBytes),
			bytes.NewReader(videoData),
			bytes.NewReader(suffixBytes),
		))
	}
	return contentType, contentLength, openBody
}

func (s *OpenAIGatewayService) prepareOpenAIAPIKeyVideoReadPayload(
	ctx context.Context,
	account *Account,
	body []byte,
	originalModel string,
	billingModel string,
	upstreamModel string,
) ([]byte, string, *string, *string, string, error) {
	working := body
	if !account.IsOpenAIPassthroughEnabled() && upstreamModel != "" && strings.TrimSpace(gjson.GetBytes(working, "model").String()) != upstreamModel {
		patched, err := sjson.SetBytes(working, "model", upstreamModel)
		if err != nil {
			return nil, "", nil, nil, "", fmt.Errorf("set video relay model: %w", err)
		}
		working = patched
	}

	policyModel := strings.TrimSpace(gjson.GetBytes(working, "model").String())
	if policyModel == "" {
		policyModel = firstNonEmpty(upstreamModel, originalModel)
	}

	normalizedGPT63, err := normalizeGPT63ResponsesRequest(working, policyModel)
	if err != nil {
		return nil, "", nil, nil, "", err
	}
	working = normalizedGPT63

	filteredNone, err := filterOpenAIResponsesNoneReasoningEffortForAccount(account, working)
	if err != nil {
		return nil, "", nil, nil, "", err
	}
	working = filteredNone

	if cappedBody, changed, policyErr := enforceOpenAIGPT63PersistentCeilingFromContext(ctx, account, policyModel, working); policyErr != nil {
		return nil, "", nil, nil, "", policyErr
	} else if changed {
		working = cappedBody
	}

	updatedBody, policyErr := s.applyOpenAIFastPolicyToBody(ctx, account, policyModel, working)
	if policyErr != nil {
		return nil, "", nil, nil, "", policyErr
	}
	working = updatedBody

	view := newOpenAIRequestView(working)
	serviceTier := normalizeOpenAIServiceTier(view.ServiceTier)
	reasoningEffort := extractOpenAIReasoningEffortFromView(view, policyModel, billingModel, originalModel)
	return working, strings.TrimSpace(view.PromptCacheKey), serviceTier, reasoningEffort, policyModel, nil
}

func (s *OpenAIGatewayService) applyOpenAIAPIKeyVideoFileHeaders(
	ctx context.Context,
	req *http.Request,
	account *Account,
	token string,
	contentType string,
) error {
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return fmt.Errorf("build openai authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	req.Header.Set("Accept", "application/json")
	if customUA := account.GetOpenAIUserAgent(); customUA != "" {
		req.Header.Set("User-Agent", customUA)
	}
	if s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		req.Header.Set("User-Agent", CodexCanonicalUserAgent())
	}
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return nil
}

func (s *OpenAIGatewayService) uploadOpenAIAPIKeyVideoFile(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	filesURL string,
	token string,
	proxyURL string,
	filename string,
	videoData []byte,
	upstreamModel string,
) (string, error) {
	uploadCtx, cancelUpload := context.WithTimeout(ctx, openAIVideoAPIKeyUploadTimeout)
	defer cancelUpload()

	contentType, contentLength, openBody := buildZeroCopyVideoMultipartBody(filename, videoData)
	req, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, filesURL, openBody())
	if err != nil {
		return "", fmt.Errorf("build upstream video file upload request: %w", err)
	}
	req.ContentLength = contentLength
	req.GetBody = func() (io.ReadCloser, error) {
		return openBody(), nil
	}
	if err := s.applyOpenAIAPIKeyVideoFileHeaders(uploadCtx, req, account, token, contentType); err != nil {
		return "", err
	}

	resp, doErr := s.doOpenAIVideoDirectHTTP(req, proxyURL, account, false)
	if doErr != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if uploadCtx.Err() != nil {
			return "", s.writeOpenAIVideoLocalError(c, http.StatusGatewayTimeout, "upstream_error", "Video upload to upstream timed out", openaivideo.ErrIdleTimeout)
		}
		if strings.HasPrefix(doErr.Error(), "unexpected redirect status ") {
			return "", s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewPostUploadStatusError(http.StatusBadGateway))
		}
		return "", s.handleOpenAIUpstreamTransportError(ctx, c, account, doErr, false)
	}
	stopCloseOnDeadline := context.AfterFunc(uploadCtx, func() {
		_ = resp.Body.Close()
	})
	defer stopCloseOnDeadline()
	defer func() { _ = resp.Body.Close() }()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOpenAIAPIKeyFilesResponseBytes+1))
	if readErr != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if uploadCtx.Err() != nil {
			return "", s.writeOpenAIVideoLocalError(c, http.StatusGatewayTimeout, "upstream_error", "Video upload to upstream timed out", openaivideo.ErrIdleTimeout)
		}
		return "", s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewPostUploadStatusError(http.StatusBadGateway))
	}
	if int64(len(respBody)) > maxOpenAIAPIKeyFilesResponseBytes {
		return "", s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewPostUploadStatusError(http.StatusBadGateway))
	}

	if resp.StatusCode >= http.StatusBadRequest {
		errBody := s.redactAgentIdentitySensitiveBody(uploadCtx, account, respBody)
		if hit, code, cyberMsg := detectOpenAICyberPolicy(errBody); hit {
			MarkOpsCyberPolicy(c, CyberPolicyMark{
				Code:           code,
				Message:        cyberMsg,
				Body:           truncateString(string(errBody), 4096),
				UpstreamStatus: resp.StatusCode,
			})
			setOpsUpstreamError(c, resp.StatusCode, cyberMsg, truncateString(string(errBody), 2048))
			if ctx.Err() == nil && c != nil && c.Writer != nil && !c.Writer.Written() {
				writeOpenAIPassthroughResponseHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
				respCT := resp.Header.Get("Content-Type")
				if respCT == "" {
					respCT = "application/json"
				}
				MarkResponseCommitted(c)
				c.Writer.Header().Set("Content-Type", respCT)
				c.Data(resp.StatusCode, respCT, errBody)
			}
			return "", openaivideo.NewPostUploadStatusError(resp.StatusCode)
		}

		upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(errBody)))
		upstreamCode := strings.TrimSpace(extractUpstreamErrorCode(errBody))
		setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
		if resp.StatusCode == http.StatusForbidden &&
			strings.EqualFold(strings.TrimSpace(gjson.GetBytes(errBody, "error.type").String()), "content_policy_violation") {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewModerationError(http.StatusForbidden, "Request blocked by content policy"))
		}

		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusUnsupportedMediaType:
			return "", s.writeOpenAIVideoLocalError(
				c,
				http.StatusBadRequest,
				"invalid_request_error",
				"Video upstream rejected the uploaded file",
				openaivideo.NewTurnError("video upstream rejected uploaded file"),
			)
		case http.StatusRequestEntityTooLarge:
			return "", s.writeOpenAIVideoLocalError(
				c,
				http.StatusRequestEntityTooLarge,
				"invalid_request_error",
				"Video file exceeds the upstream size limit",
				openaivideo.NewTurnError("video file exceeds upstream size limit"),
			)
		case http.StatusUnprocessableEntity:
			return "", s.writeOpenAIVideoLocalError(
				c,
				http.StatusUnprocessableEntity,
				"invalid_request_error",
				openaivideo.ErrUnsupported.Error(),
				openaivideo.ErrUnsupported,
			)
		}

		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			Kind:               "failover",
			Message:            upstreamMsg,
		})

		isFilesCompatOrStoragePressure := resp.StatusCode == http.StatusNotFound ||
			resp.StatusCode == http.StatusMethodNotAllowed ||
			resp.StatusCode == http.StatusNotImplemented ||
			(resp.StatusCode == http.StatusTooManyRequests && upstreamCode == "video_storage_quota_exceeded") ||
			(resp.StatusCode == http.StatusServiceUnavailable && upstreamCode == "video_storage_full")
		if isFilesCompatOrStoragePressure {
			return "", &UpstreamFailoverError{
				StatusCode:      resp.StatusCode,
				ResponseHeaders: resp.Header.Clone(),
				ResponseBody:    errBody,
				Stage:           GatewayFailureStageRequestCompatibility,
			}
		}

		synthResp := &http.Response{
			StatusCode: resp.StatusCode,
			Header:     resp.Header.Clone(),
			Body:       io.NopCloser(bytes.NewReader(errBody)),
		}
		shouldDisable := s.handleFailoverSideEffects(ctx, synthResp, account, errBody, upstreamModel)
		return "", s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, errBody, upstreamMsg, shouldDisable, false)
	}

	if !gjson.ValidBytes(respBody) || !gjson.ParseBytes(respBody).IsObject() {
		return "", s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewPostUploadStatusError(http.StatusBadGateway))
	}
	upstreamFileID := strings.TrimSpace(gjson.GetBytes(respBody, "id").String())
	if !isValidUpstreamVideoFileID(upstreamFileID) {
		return "", s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewPostUploadStatusError(http.StatusBadGateway))
	}
	return upstreamFileID, nil
}

func (s *OpenAIGatewayService) deleteOpenAIAPIKeyVideoFile(
	ctx context.Context,
	account *Account,
	filesURL string,
	upstreamFileID string,
	token string,
	proxyURL string,
) {
	if s == nil || s.httpUpstream == nil || account == nil || upstreamFileID == "" {
		return
	}
	deleteURL, err := appendOpenAIFilesIDURL(filesURL, upstreamFileID)
	if err != nil {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	deleteCtx, cancel := context.WithTimeout(baseCtx, openAIVideoAPIKeyDeleteTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(deleteCtx, http.MethodDelete, deleteURL, nil)
	if err != nil {
		return
	}
	if err := s.applyOpenAIAPIKeyVideoFileHeaders(deleteCtx, req, account, token, ""); err != nil {
		return
	}
	resp, err := s.doOpenAIVideoDirectHTTP(req, proxyURL, account, false)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		slog.Debug("openai api-key video_read upstream file cleanup failed", "account_id", account.ID, "error", err)
		return
	}
	stopCloseOnDeadline := context.AfterFunc(deleteCtx, func() {
		_ = resp.Body.Close()
	})
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	stopCloseOnDeadline()
	_ = resp.Body.Close()
}

func validateOpenAIAPIKeyVideoResponsePayload(payload []byte) bool {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return false
	}
	root := gjson.ParseBytes(payload)
	if !root.IsObject() || root.Get("error").IsObject() {
		return false
	}
	status := strings.ToLower(strings.TrimSpace(root.Get("status").String()))
	switch status {
	case "failed", "cancelled", "canceled":
		return false
	case "incomplete":
		if len(root.Get("output").Array()) > 0 || root.Get("incomplete_details").IsObject() {
			return true
		}
		usage, ok := extractOpenAIUsageFromJSONBytes(payload)
		return ok && openAIUsageHasBillableTokens(usage)
	default:
		return openAIVideoTurnPayloadIsUsable(payload)
	}
}

func (s *OpenAIGatewayService) forwardOpenAIAPIKeyVideoRead(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	videoData := openaivideo.File(ctx)
	localFileID := openaivideo.FileID(ctx)
	videoFilename := openaivideo.FileName(ctx)
	if refID, matched, refErr := openaivideo.Reference(body); !matched || refErr != nil || len(videoData) == 0 || refID != localFileID {
		err := openaivideo.NewTurnError("invalid hosted video request")
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", err.Error(), err)
	}

	forwardInputModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	clientModel := resolveOpenAIVideoClientModel(ctx, forwardInputModel)
	billingModel, upstreamModel := resolveOpenAIForwardMappedModels(account, forwardInputModel, false)
	if isCodexSparkModel(upstreamModel) {
		msg := fmt.Sprintf("model %s does not support video_read", upstreamModel)
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		return nil, s.writeOpenAIVideoLocalError(
			c,
			http.StatusBadRequest,
			"invalid_request_error",
			msg,
			openaivideo.NewTurnError(msg),
		)
	}
	SetOpsUpstreamModel(c, upstreamModel)

	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", openaivideo.ErrUnsupported.Error(), openaivideo.ErrUnsupported)
	}
	filesURL, responsesURL, err := s.resolveOpenAIAPIKeyVideoReadURLs(account)
	if err != nil {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusBadGateway, "upstream_error", "Invalid video upstream URL", err)
	}

	workingLease := openaivideo.WorkingLeaseFromContext(ctx)
	if workingLease != nil {
		defer func() {
			_ = workingLease.SetTransformBytes(0)
			_ = workingLease.SetInferResponseBytes(0)
			_ = workingLease.SetTurnPayloadBytes(0)
		}()
		if err := workingLease.SetTransformBytes(int64(len(body))*2 + 64<<10); err != nil {
			return nil, s.writeOpenAIVideoPostUploadFailure(c, err)
		}
	}

	preparedTemplateBody, promptCacheKey, serviceTier, reasoningEffort, finalModel, prepErr := s.prepareOpenAIAPIKeyVideoReadPayload(
		ctx, account, body, forwardInputModel, billingModel, upstreamModel,
	)
	if prepErr != nil {
		var fastBlockedErr *OpenAIFastBlockedError
		if errors.As(prepErr, &fastBlockedErr) {
			writeOpenAIFastPolicyBlockedResponse(c, fastBlockedErr)
			MarkResponseCommitted(c)
			return nil, fastBlockedErr
		}
		if IsReasoningEffortPolicyDenied(prepErr) {
			writeOpenAIReasoningEffortPolicyDeniedResponse(c, prepErr)
			MarkResponseCommitted(c)
			return nil, prepErr
		}
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusBadRequest, "invalid_request_error", prepErr.Error(), openaivideo.NewTurnError(prepErr.Error()))
	}
	if workingLease != nil {
		if err := workingLease.SetTransformBytes(int64(len(preparedTemplateBody))); err != nil {
			return nil, s.writeOpenAIVideoPostUploadFailure(c, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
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

	upstreamFileID, uploadErr := s.uploadOpenAIAPIKeyVideoFile(
		ctx, c, account, filesURL, token, proxyURL, videoFilename, videoData, finalModel,
	)
	if uploadErr != nil {
		return nil, uploadErr
	}
	defer s.deleteOpenAIAPIKeyVideoFile(ctx, account, filesURL, upstreamFileID, token, proxyURL)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if workingLease != nil {
		if err := workingLease.SetTransformBytes(int64(len(preparedTemplateBody))*2 + 64<<10); err != nil {
			return nil, s.writeOpenAIVideoPostUploadFailure(c, err)
		}
	}
	rewrittenBody, rewriteErr := openaivideo.RewriteReferenceFileID(preparedTemplateBody, localFileID, upstreamFileID)
	if rewriteErr != nil {
		return nil, s.writeOpenAIVideoPostUploadFailure(c, rewriteErr)
	}
	if workingLease != nil {
		if err := workingLease.SetTransformBytes(int64(len(rewrittenBody))); err != nil {
			return nil, s.writeOpenAIVideoPostUploadFailure(c, err)
		}
	}

	reqView := newOpenAIRequestView(rewrittenBody)
	syncOpenAIResponsesInstructionsEchoRaw(c, reqView.HasInstructions, reqView.InstructionsRaw)

	var (
		upstreamReq *http.Request
		buildErr    error
	)
	if account.IsOpenAIPassthroughEnabled() {
		upstreamReq, buildErr = s.buildUpstreamRequestOpenAIPassthrough(ctx, c, account, rewrittenBody, token)
	} else {
		upstreamReq, buildErr = s.buildUpstreamRequest(ctx, c, account, rewrittenBody, token, false, promptCacheKey, isCodexCLI)
	}
	if buildErr != nil {
		return nil, s.writeOpenAIVideoPostUploadFailure(c, buildErr)
	}
	upstreamReq.Header.Set("Accept", "application/json")
	upstreamReq.Header.Del(responsesLiteHeaderKey)
	upstreamReq.Header.Del("X-Codex-Turn-State")

	if upstreamReq.URL == nil || upstreamReq.URL.String() != responsesURL {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", openaivideo.ErrUnsupported.Error(), openaivideo.ErrUnsupported)
	}

	idleTimeout := resolveOpenAIVideoStreamIdleTimeout(s.cfg)
	headerTimeout := resolveOpenAIAPIKeyVideoHeaderTimeout(idleTimeout)
	drainTimeout := resolveOpenAIVideoDrainTimeout(s.cfg)

	detachedTurnCtx, releaseDetachedTurnCtx := detachUpstreamContext(ctx, drainTimeout)
	defer releaseDetachedTurnCtx()
	turnReqCtx, cancelTurnReq := pkghttputil.NewUpstreamAttemptContext(detachedTurnCtx, drainTimeout)
	defer cancelTurnReq()
	upstreamReq = upstreamReq.WithContext(turnReqCtx)

	var turnHeaderTimedOut bool
	var turnHeaderMu sync.Mutex
	var turnHeaderTimer *time.Timer
	if headerTimeout > 0 {
		turnHeaderTimer = time.AfterFunc(headerTimeout, func() {
			turnHeaderMu.Lock()
			turnHeaderTimedOut = true
			turnHeaderMu.Unlock()
			cancelTurnReq()
		})
	}

	upstreamStart := time.Now()
	resp, doErr := s.doOpenAIVideoDirectHTTP(upstreamReq, proxyURL, account, false)
	if turnHeaderTimer != nil {
		turnHeaderTimer.Stop()
	}
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if doErr != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		turnHeaderMu.Lock()
		timedOut := turnHeaderTimedOut
		turnHeaderMu.Unlock()
		if timedOut && ctx.Err() == nil {
			return nil, s.writeOpenAIVideoPostUploadFailure(c, openaivideo.ErrIdleTimeout)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, s.writeOpenAIVideoPostUploadFailure(c, doErr)
	}
	idleRespBody := openaivideo.NewIdleTimeoutReader(resp.Body, idleTimeout, cancelTurnReq)
	defer func() { _ = idleRespBody.Close() }()
	resp.Body = idleRespBody

	resultModel := forwardInputModel
	if resultModel == "" {
		resultModel = clientModel
	}
	buildForwardResult := func(usage OpenAIUsage, responseID string, clientDisconnect bool) *OpenAIForwardResult {
		res := &OpenAIForwardResult{
			RequestID:                     resp.Header.Get("x-request-id"),
			UpstreamHeaders:               resp.Header.Clone(),
			ResponseHeaders:               resp.Header.Clone(),
			ResponseID:                    responseID,
			Usage:                         usage,
			Model:                         resultModel,
			BillingModel:                  billingModel,
			UpstreamModel:                 finalModel,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, serviceTier),
			ReasoningEffort:               reasoningEffort,
			Stream:                        false,
			OpenAIWSMode:                  false,
			Duration:                      time.Since(startTime),
			ClientDisconnect:              clientDisconnect,
		}
		stampOpenAIResponsesUpstreamEndpoint(c, res)
		return res
	}

	if resp.StatusCode >= http.StatusBadRequest {
		errBody := s.readUpstreamErrorBody(resp)
		errBody = s.redactAgentIdentitySensitiveBody(turnReqCtx, account, errBody)
		if hit, code, cyberMsg := detectOpenAICyberPolicy(errBody); hit {
			MarkOpsCyberPolicy(c, CyberPolicyMark{
				Code:           code,
				Message:        cyberMsg,
				Body:           truncateString(string(errBody), 4096),
				UpstreamStatus: resp.StatusCode,
			})
			setOpsUpstreamError(c, resp.StatusCode, cyberMsg, truncateString(string(errBody), 2048))
			if ctx.Err() == nil && c != nil && c.Writer != nil && !c.Writer.Written() {
				writeOpenAIPassthroughResponseHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
				contentType := resp.Header.Get("Content-Type")
				if contentType == "" {
					contentType = "application/json"
				}
				MarkResponseCommitted(c)
				c.Writer.Header().Set("Content-Type", contentType)
				c.Data(resp.StatusCode, contentType, errBody)
			}
			return nil, openaivideo.NewPostUploadStatusError(resp.StatusCode)
		}

		upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(errBody)))
		setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
		if resp.StatusCode == http.StatusForbidden &&
			strings.EqualFold(strings.TrimSpace(gjson.GetBytes(errBody, "error.type").String()), "content_policy_violation") {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewModerationError(http.StatusForbidden, "Request blocked by content policy"))
		}
		if resp.StatusCode == http.StatusUnprocessableEntity {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			msg := upstreamMsg
			if msg == "" {
				msg = openaivideo.ErrUnsupported.Error()
			}
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalModelConfiguration)
			return nil, s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", msg, openaivideo.NewTurnError(msg))
		}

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
		_ = s.handleFailoverSideEffects(turnReqCtx, resp, account, errBody, finalModel)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewPostUploadStatusError(resp.StatusCode))
	}

	rawRespBody, readErr := readOpenAIVideoTurnResponseBody(
		resp.Body,
		isEventStreamResponse(resp.Header),
		resolveOpenAIVideoTurnResponseReadLimit(s.cfg),
		workingLease,
	)
	if readErr != nil {
		var partialRes *OpenAIForwardResult
		if partialUsage, _, ok := s.extractPartialOpenAIVideoTurnUsage(c, rawRespBody, true); ok {
			partialRes = buildForwardResult(partialUsage, "", ctx.Err() != nil)
		}
		if ctx.Err() != nil {
			return partialRes, ctx.Err()
		}
		return partialRes, s.writeOpenAIVideoPostUploadFailure(c, readErr)
	}

	if workingLease != nil && len(rawRespBody) > 0 {
		if err := workingLease.SetInferResponseBytes(int64(cap(rawRespBody) + len(rawRespBody))); err != nil {
			var partialRes *OpenAIForwardResult
			if partialUsage, _, ok := s.extractPartialOpenAIVideoTurnUsage(c, rawRespBody, true); ok {
				partialRes = buildForwardResult(partialUsage, "", ctx.Err() != nil)
			}
			return partialRes, s.writeOpenAIVideoPostUploadFailure(c, err)
		}
	}

	finalPayload, turnUsage, hasTurnUsage, _, parseErr := s.extractOpenAIVideoTurnResponseJSON(c, resp, account, rawRespBody, finalModel, nil, true)
	billableResult := func(clientDisconnect bool) *OpenAIForwardResult {
		if !hasTurnUsage || !openAIUsageHasBillableTokens(turnUsage) {
			return nil
		}
		return buildForwardResult(turnUsage, strings.TrimSpace(extractOpenAIResponseIDFromJSONBytes(finalPayload)), clientDisconnect)
	}
	if parseErr != nil {
		if ctx.Err() != nil {
			return billableResult(true), ctx.Err()
		}
		return billableResult(false), s.writeOpenAIVideoPostUploadFailure(c, parseErr)
	}
	if !validateOpenAIAPIKeyVideoResponsePayload(finalPayload) {
		if hit, code, cyberMsg := detectOpenAICyberPolicy(finalPayload); hit {
			MarkOpsCyberPolicy(c, CyberPolicyMark{
				Code:           code,
				Message:        cyberMsg,
				Body:           truncateString(string(finalPayload), 4096),
				UpstreamStatus: resp.StatusCode,
				UpstreamInTok:  turnUsage.InputTokens,
				UpstreamOutTok: turnUsage.OutputTokens,
			})
			setOpsUpstreamError(c, http.StatusBadRequest, cyberMsg, truncateString(string(finalPayload), 2048))
			if ctx.Err() == nil && c != nil && c.Writer != nil && !c.Writer.Written() {
				responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
				c.Writer.Header().Set("Content-Type", "application/json")
				msg := cyberMsg
				if msg == "" {
					msg = "Request blocked by content policy"
				}
				MarkResponseCommitted(c)
				c.JSON(http.StatusBadRequest, gin.H{
					"error": gin.H{
						"type":    "invalid_request_error",
						"code":    code,
						"message": msg,
					},
				})
			}
			return billableResult(ctx.Err() != nil), openaivideo.NewPostUploadStatusError(http.StatusBadRequest)
		}
		if ctx.Err() != nil {
			return billableResult(true), ctx.Err()
		}
		return billableResult(false), s.writeOpenAIVideoPostUploadFailure(c, openaivideo.NewPostUploadStatusError(http.StatusBadGateway))
	}

	if ctx.Err() != nil {
		return billableResult(true), ctx.Err()
	}

	if workingLease != nil {
		_ = workingLease.SetInferResponseBytes(0)
	}
	if clientModel != "" {
		fromModel := strings.TrimSpace(gjson.GetBytes(finalPayload, "model").String())
		if fromModel == "" {
			fromModel = firstNonEmpty(finalModel, forwardInputModel)
		}
		if fromModel != "" && fromModel != clientModel {
			finalPayload = s.replaceModelInResponseBody(finalPayload, fromModel, clientModel)
		}
	}
	finalPayload = restoreOpenAIResponsesInstructionsEchoInResponse(c, finalPayload)
	finalPayload = ensureOpenAIResponseObjectCreatedAt(finalPayload)
	if workingLease != nil {
		if err := workingLease.SetTurnPayloadBytes(int64(len(finalPayload))); err != nil {
			return billableResult(false), s.writeOpenAIVideoPostUploadFailure(c, err)
		}
	}

	usageValue, hasFinalUsage := extractOpenAIUsageFromJSONBytes(finalPayload)
	if !hasFinalUsage && hasTurnUsage {
		usageValue = turnUsage
	}
	if c != nil && c.Writer != nil && !c.Writer.Written() {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		c.Writer.Header().Set("Content-Type", "application/json")
		c.Data(http.StatusOK, "application/json", finalPayload)
	}
	return buildForwardResult(usageValue, strings.TrimSpace(extractOpenAIResponseIDFromJSONBytes(finalPayload)), false), nil
}
