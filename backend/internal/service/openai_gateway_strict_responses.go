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

	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
)

const strictResponsesObservationLimit = 8 << 20

var strictResponsesRequestHeaders = map[string]struct{}{
	"accept":                {},
	"accept-language":       {},
	"content-type":          {},
	"conversation_id":       {},
	"openai-beta":           {},
	"originator":            {},
	"session_id":            {},
	"user-agent":            {},
	"x-codex-turn-metadata": {},
	"x-codex-turn-state":    {},
	"x-codex-beta-features": {},
	"x-conversation-id":     {},
	"x-opencode-session":    {},
	"x-session-affinity":    {},
	"x-session-id":          {},
}

type openAIStrictResponsesHTTPError struct {
	status int
}

func (e *openAIStrictResponsesHTTPError) Error() string {
	// The handler recognizes this established prefix as an upstream error body
	// that has already been written and must not append a synthetic SSE failure.
	return fmt.Sprintf("upstream response failed: strict Responses upstream returned HTTP %d", e.status)
}

func strictOpenAIResponsesPathSuffix(c *gin.Context) (string, bool) {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return "", false
	}
	path := strings.TrimRight(strings.TrimSpace(c.Request.URL.Path), "/")
	switch path {
	case "/v1/responses", "/openai/v1/responses", "/responses", "/backend-api/codex/responses":
		return "", true
	case "/v1/responses/compact", "/openai/v1/responses/compact", "/responses/compact", "/backend-api/codex/responses/compact":
		return "/compact", true
	default:
		return "", false
	}
}

func buildOpenAIStrictResponsesURL(baseURL, suffix string) (string, error) {
	target := buildOpenAIResponsesURL(baseURL)
	if suffix == "" {
		return target, nil
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return "", fmt.Errorf("parse strict Responses upstream URL: %w", err)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + suffix
	return parsed.String(), nil
}

func (s *OpenAIGatewayService) buildOpenAIStrictResponsesRequest(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
) (*http.Request, error) {
	if account == nil || !account.IsOpenAIStrictResponsesPassthroughEnabled() {
		return nil, errors.New("strict Responses API-key account is required")
	}
	suffix, ok := strictOpenAIResponsesPathSuffix(c)
	if !ok {
		return nil, errors.New("strict Responses forwarding only supports /v1/responses and /v1/responses/compact")
	}
	baseURL := account.GetOpenAIBaseURL()
	validatedURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	targetURL, err := buildOpenAIStrictResponsesURL(validatedURL, suffix)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	for key, values := range c.Request.Header {
		if _, allowed := strictResponsesRequestHeaders[strings.ToLower(key)]; allowed {
			req.Header[key] = append([]string(nil), values...)
		}
	}
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, fmt.Errorf("build strict Responses authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		req.Header[key] = append([]string(nil), values...)
	}
	if _, exists := req.Header["User-Agent"]; !exists {
		// Suppress net/http's synthetic Go User-Agent. Strict mode only forwards
		// identity metadata that the authenticated downstream client supplied.
		req.Header["User-Agent"] = nil
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	// Keep the observed response bytes and Content-Encoding in agreement. Go's
	// transport otherwise adds gzip automatically and transparently decodes it.
	req.Header.Set("Accept-Encoding", "identity")
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	return req, nil
}

type openAIStrictResponsesObserver struct {
	service    *OpenAIGatewayService
	stream     bool
	lineBuffer []byte
	jsonBuffer []byte
	usage      OpenAIUsage
	responseID string
}

func newOpenAIStrictResponsesObserver(s *OpenAIGatewayService, stream bool) *openAIStrictResponsesObserver {
	return &openAIStrictResponsesObserver{service: s, stream: stream}
}

func (o *openAIStrictResponsesObserver) observe(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	if !o.stream {
		n := min(len(chunk), strictResponsesObservationLimit-len(o.jsonBuffer))
		o.jsonBuffer = append(o.jsonBuffer, chunk[:n]...)
		return
	}
	o.lineBuffer = append(o.lineBuffer, chunk...)
	for {
		idx := bytes.IndexByte(o.lineBuffer, '\n')
		if idx < 0 {
			if len(o.lineBuffer) > strictResponsesObservationLimit {
				o.lineBuffer = o.lineBuffer[:0]
			}
			return
		}
		line := strings.TrimSuffix(string(o.lineBuffer[:idx]), "\r")
		o.lineBuffer = o.lineBuffer[idx+1:]
		data, ok := extractOpenAISSEDataLine(line)
		if !ok || strings.TrimSpace(data) == "[DONE]" {
			continue
		}
		payload := []byte(data)
		if o.service != nil {
			o.service.parseSSEUsageBytes(payload, &o.usage)
		}
		if o.responseID == "" {
			o.responseID = extractOpenAIResponseIDFromJSONBytes(payload)
		}
	}
}

func (o *openAIStrictResponsesObserver) finish() {
	if o.stream && len(o.lineBuffer) > 0 {
		o.observe([]byte{'\n'})
	}
	if o.stream || len(o.jsonBuffer) == 0 {
		return
	}
	if usage, ok := extractOpenAIUsageFromJSONBytes(o.jsonBuffer); ok {
		o.usage = usage
	}
	o.responseID = extractOpenAIResponseIDFromJSONBytes(o.jsonBuffer)
}

// Strict ownership is independent of the scheduler cache, which can be
// invalidated on account disable. A session hint alone cannot prove ownership.
func (s *OpenAIGatewayService) StrictHTTPContinuationAccount(ctx context.Context, groupID *int64, responseID string) (int64, error) {
	if responseID == "" {
		return 0, nil
	}
	return s.getOpenAIWSStateStore().GetStrictHTTPResponseAccount(ctx, derefGroupID(groupID), responseID)
}

func (s *OpenAIGatewayService) forwardOpenAIStrictResponses(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	if StopOpenAICompactSSEKeepaliveCommitted(c) {
		err := errors.New("strict raw Responses cannot start after a compact keepalive")
		writeOpenAICompactSSEFailureMessage(c, http.StatusConflict, "invalid_request_error", err.Error())
		return nil, err
	}
	reqModel, reqStream, _ := extractOpenAIRequestMetaFromBody(body)
	_, capped, err := enforceOpenAIGPT63PersistentCeilingFromContext(ctx, account, reqModel, body)
	if err != nil {
		if IsReasoningEffortPolicyDenied(err) {
			writeOpenAIReasoningEffortPolicyDeniedResponse(c, err)
		}
		return nil, err
	}
	checked, err := s.applyOpenAIFastPolicyToBody(ctx, account, reqModel, body)
	if err != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(err, &blocked) {
			writeOpenAIFastPolicyBlockedResponse(c, blocked)
		}
		return nil, err
	}
	if capped || !bytes.Equal(checked, body) {
		err := errors.New("strict raw Responses cannot rewrite reasoning effort or service tier to satisfy policy")
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		writeOpenAIResponsesFallbackError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	request, err := s.buildOpenAIStrictResponsesRequest(ctx, c, account, body)
	if err != nil {
		return nil, err
	}
	SetActualOpenAIUpstreamEndpoint(c, request.URL.Path)
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	upstreamStart := time.Now()
	resp, err := s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, true)
	}
	defer func() { _ = resp.Body.Close() }()

	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	isSSE := isEventStreamResponse(resp.Header)
	if isSSE {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("X-Accel-Buffering", "no")
	}
	c.Status(resp.StatusCode)
	c.Writer.WriteHeaderNow()

	observer := newOpenAIStrictResponsesObserver(s, isSSE)
	buffer := make([]byte, 32*1024)
	var firstTokenMs *int
	reasoningEffort := extractOpenAIReasoningEffortFromBody(body, reqModel)
	serviceTier := extractOpenAIServiceTierFromBody(body)
	resultWithObserver := func(clientDisconnected bool) *OpenAIForwardResult {
		return &OpenAIForwardResult{
			RequestID:        resp.Header.Get("x-request-id"),
			ResponseID:       observer.responseID,
			Usage:            observer.usage,
			Model:            reqModel,
			ServiceTier:      serviceTier,
			ReasoningEffort:  reasoningEffort,
			Stream:           reqStream,
			Duration:         time.Since(startTime),
			FirstTokenMs:     firstTokenMs,
			ClientDisconnect: clientDisconnected,
			ResponseHeaders:  cloneHeader(resp.Header),
			UpstreamEndpoint: request.URL.Path,
		}
	}
	for {
		n, readErr := resp.Body.Read(buffer)
		if n > 0 {
			chunk := buffer[:n]
			observer.observe(chunk)
			if firstTokenMs == nil {
				ms := int(time.Since(startTime).Milliseconds())
				firstTokenMs = &ms
			}
			written, writeErr := c.Writer.Write(chunk)
			if writeErr != nil || written != len(chunk) {
				if writeErr == nil {
					writeErr = io.ErrShortWrite
				}
				return resultWithObserver(true), fmt.Errorf("upstream response failed: write strict Responses downstream: %w", writeErr)
			}
			if isSSE {
				c.Writer.Flush()
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return resultWithObserver(false), fmt.Errorf("upstream response failed: read strict Responses upstream: %w", readErr)
		}
	}
	observer.finish()
	result := resultWithObserver(false)
	if resp.StatusCode >= http.StatusBadRequest {
		return result, &openAIStrictResponsesHTTPError{status: resp.StatusCode}
	}
	if observer.responseID == "" {
		return result, nil
	}
	// Record the strict protocol before publishing continuation ownership. If the
	// durable binding cannot be saved, a later request must fail ownership checks
	// rather than silently continue on a normal account in another process.
	bindCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIWSStateStoreRedisTimeout)
	defer cancel()
	if err := s.getOpenAIWSStateStore().BindStrictHTTPResponseAccount(bindCtx, getOpenAIGroupIDFromContext(c), observer.responseID, account.ID, s.openAIWSResponseStickyTTL()); err != nil {
		return result, fmt.Errorf("upstream response failed: bind strict Responses continuation: %w", err)
	}
	s.bindHTTPResponseAccount(ctx, c, account, observer.responseID)
	return result, nil
}
