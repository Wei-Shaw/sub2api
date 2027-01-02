package service

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type SystemOneForwardResult struct {
	ForwardResult
	StatusCode  int
	Body        []byte
	ContentType string
}

type SystemOneUpstreamError struct {
	StatusCode        int
	TypeSafeRequestID string
	Validation        *typesafe.ValidationError
	MaxTokensExceeded bool
}

// SystemOnePricingError marks a System One request whose billing candidates have
// no pricing on the billing resolution chain (group → channel → LiteLLM → fallback).
// The gateway must answer it with HTTP 400 before any upstream I/O and must not
// fail over or change account state.
type SystemOnePricingError struct {
	Model string
}

func (e *SystemOnePricingError) Error() string {
	return fmt.Sprintf("model %q has no pricing configured and cannot be billed: configure model pricing (base, group or channel) or adjust the account model_mapping/allowed_models", e.Model)
}

const SystemOneCredentialRejectedReason GatewayFailureReason = "systemone_api_key_rejected"

// Keep uploaded files scoped to Gin so background usage jobs only get a digest.
const systemOneMultipartKey = "gateway.systemone.multipart"

func SetSystemOneMultipart(c *gin.Context, upload *typesafe.SystemOneMultipart) {
	c.Set(systemOneMultipartKey, upload)
}

func SystemOneMultipart(c *gin.Context) *typesafe.SystemOneMultipart {
	if c == nil {
		return nil
	}
	value, _ := c.Get(systemOneMultipartKey)
	upload, _ := value.(*typesafe.SystemOneMultipart)
	return upload
}

func (e *SystemOneUpstreamError) Error() string {
	return fmt.Sprintf("system one upstream rejected request with status %d", e.StatusCode)
}

func systemOneUpstreamID(header http.Header) string {
	return firstNonEmpty(header.Get("X-Request-Id"), header.Get(typesafe.RequestIDHeader))
}

// systemOneModelPricingError reports the first System One billing candidate that
// has no pricing. The candidates mirror the billing fallback chain: the requested
// public model plus the mapped outbound model when they differ. Hosted-model
// accounts (e.g. Ollama Cloud) bill by the outbound model, so it is the primary
// candidate there; any priced candidate allows the request.
// A nil service or resolver allows forwarding (same tradeoff as
// ollamaCloudModelUnpricedForBilling docs: unwired unit tests are not gated).
func (s *GatewayService) systemOneModelPricingError(ctx context.Context, account *Account, requestedModel, mappedModel string) *SystemOnePricingError {
	if s == nil || s.resolver == nil {
		return nil
	}
	requested := strings.TrimSpace(requestedModel)
	mapped := strings.TrimSpace(mappedModel)
	primary := requested
	candidates := []string{requested, mapped}
	if accountServesHostedModels(account) {
		primary = mapped
		candidates = []string{mapped, requested}
	}
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if _, dup := seen[candidate]; dup {
			continue
		}
		seen[candidate] = struct{}{}
		if !ollamaCloudModelUnpricedForBilling(ctx, s.resolver, candidate) {
			return nil
		}
	}
	return &SystemOnePricingError{Model: primary}
}

func (s *GatewayService) ForwardSystemOne(ctx context.Context, c *gin.Context, account *Account, body []byte, requestedModel string) (*SystemOneForwardResult, error) {
	started := time.Now()
	if !account.IsSystemOneCapable() {
		return nil, errors.New("invalid system one account")
	}
	key := account.GetSystemOneAPIKey()
	if key == "" {
		return nil, errors.New("system one api key is missing")
	}
	baseURL, err := s.validateUpstreamBaseURL(account.GetSystemOneBaseURL())
	if err != nil {
		return nil, err
	}
	mappedModel := firstNonEmpty(account.GetMappedModel(requestedModel), requestedModel)
	if pricingErr := s.systemOneModelPricingError(ctx, account, requestedModel, mappedModel); pricingErr != nil {
		setOpsUpstreamError(c, http.StatusBadRequest, pricingErr.Error(), "")
		return nil, pricingErr
	}
	if mappedModel != requestedModel {
		body, err = sjson.SetBytes(body, "model", mappedModel)
		if err != nil {
			return nil, fmt.Errorf("apply System One account model mapping: %w", err)
		}
	}
	req, err := typesafe.NewSystemOneRequest(ctx, baseURL, key, body)
	if err != nil {
		return nil, err
	}
	if upload := SystemOneMultipart(c); upload != nil {
		if err := upload.Apply(req, body); err != nil {
			return nil, err
		}
	}
	if c != nil && c.Request != nil {
		if optIn := c.GetHeader(typesafe.ImagesHeader); optIn == "true" || optIn == "false" {
			req.Header.Set(typesafe.ImagesHeader, optIn)
		}
		if c.GetHeader(typesafe.LongContextHeader) == "true" {
			req.Header.Set(typesafe.LongContextHeader, "true")
		}
	}
	upstreamURL := req.URL.Scheme + "://" + req.URL.Host + req.URL.Path
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	SetOpsUpstreamModel(c, mappedModel)
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, s.handleUpstreamTransportError(ctx, c, account, err, OpsUpstreamErrorEvent{
			Passthrough: true,
			UpstreamURL: upstreamURL,
		})
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, s.handleSystemOneErrorResponse(ctx, c, account, resp, upstreamURL, requestedModel, body)
	}

	decoded, err := typesafe.DecodeSystemOneResponse(resp.Body)
	if err != nil {
		// The upstream accepted (and may have charged) this request but the
		// gateway cannot relay it; keep an ops trail for reconciliation.
		setOpsUpstreamError(c, resp.StatusCode, err.Error(), "")
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Passthrough:        true,
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  systemOneUpstreamID(resp.Header),
			UpstreamURL:        upstreamURL,
			Kind:               "response_error",
			Message:            err.Error(),
		})
		return nil, err
	}
	return &SystemOneForwardResult{
		ForwardResult: ForwardResult{
			RequestID:             systemOneUpstreamID(resp.Header),
			UpstreamHeaders:       resp.Header.Clone(),
			Usage:                 ClaudeUsage{InputTokens: decoded.Usage.InputTokens, OutputTokens: decoded.Usage.OutputTokens},
			Model:                 requestedModel,
			UpstreamModel:         mappedModel,
			UpstreamResponseModel: decoded.Model,
			Duration:              time.Since(started),
		},
		StatusCode:  resp.StatusCode,
		Body:        decoded.Body,
		ContentType: systemOneResponseContentType(resp.Header.Get("Content-Type")),
	}, nil
}

// IsSystemOneRequestErrorStatus reports upstream statuses that describe the
// caller's own payload (malformed, unprocessable, or too large).
func IsSystemOneRequestErrorStatus(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// Both rate limits and overloads support Retry-After in System One. Only
// expose parsed, bounded delays, never raw provider headers or error bodies.
func SystemOneRetryAfterSeconds(headers http.Header, maxSeconds int) int {
	delay, _ := parseUpstreamRetryAfterDelay(headers, nil)
	return ceilRetryAfterSeconds(delay, maxSeconds)
}

// handleSystemOneErrorResponse applies the shared account error policy to a
// non-2xx System One response. 400/413/415/422 describe the caller's own payload, so
// they never touch account state (a tenant must not be able to disable an
// account with bad input) and are not retried elsewhere. Every other status
// goes through the account error policy (custom error codes, temporary
// unschedulable rules, pool mode) and fails over when the status is retryable
// or the policy took the account out of rotation.
func (s *GatewayService) handleSystemOneErrorResponse(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, upstreamURL, requestedModel string, request []byte) error {
	respBody, _ := s.readUpstreamErrorBody(resp)
	// Validation errors can echo entire input values, including inline images.
	upstreamMsg := http.StatusText(resp.StatusCode)
	if !IsSystemOneRequestErrorStatus(resp.StatusCode) {
		upstreamMsg = sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
	}
	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
	event := OpsUpstreamErrorEvent{
		Passthrough:        true,
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  systemOneUpstreamID(resp.Header),
		UpstreamURL:        upstreamURL,
		Kind:               "http_error",
		Message:            upstreamMsg,
	}

	if IsSystemOneRequestErrorStatus(resp.StatusCode) {
		appendOpsUpstreamError(c, event)
		rejected := &SystemOneUpstreamError{StatusCode: resp.StatusCode, TypeSafeRequestID: resp.Header.Get(typesafe.RequestIDHeader)}
		if resp.StatusCode == http.StatusUnprocessableEntity {
			rejected.Validation = typesafe.UpstreamValidationError(respBody, request)
		}
		if resp.StatusCode == http.StatusBadRequest {
			rejected.MaxTokensExceeded = gjson.GetBytes(respBody, "detail.code").String() == "max_tokens_exceeded" ||
				gjson.GetBytes(respBody, "error.code").String() == "max_tokens_exceeded"
		}
		return rejected
	}

	shouldDisable := false
	if s.rateLimitService != nil {
		shouldDisable = s.rateLimitService.HandleUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, requestedModel)
	}
	if !shouldDisable && !s.shouldFailoverUpstreamError(resp.StatusCode) {
		appendOpsUpstreamError(c, event)
		return &SystemOneUpstreamError{StatusCode: resp.StatusCode}
	}

	event.Kind = "failover"
	appendOpsUpstreamError(c, event)
	failoverErr := &UpstreamFailoverError{
		StatusCode:             resp.StatusCode,
		ResponseBody:           respBody,
		ResponseHeaders:        resp.Header.Clone(),
		RetryableOnSameAccount: !shouldDisable && account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
	}
	if resp.StatusCode == http.StatusUnauthorized {
		failoverErr.Stage = GatewayFailureStageAccountAuth
		failoverErr.Scope = GatewayFailureScopeAccount
		failoverErr.Reason = SystemOneCredentialRejectedReason
		failoverErr.NextAccountAction = NextAccountRetry
	}
	return failoverErr
}

// systemOneResponseContentType keeps the upstream JSON media type (and its
// charset) but never relays a non-JSON type for a body already validated as
// JSON, so the gateway origin cannot be made to serve it as HTML.
func systemOneResponseContentType(raw string) string {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(raw))
	if err != nil {
		return "application/json"
	}
	if mediaType == "application/json" || (strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json")) {
		return strings.TrimSpace(raw)
	}
	return "application/json"
}
