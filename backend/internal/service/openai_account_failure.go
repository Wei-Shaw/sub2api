package service

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

// isOpenAIAccountFailure reports whether an upstream rejection describes the
// selected account rather than the request, so another account may serve the
// same request. Every transport (HTTP passthrough, WebSocket handshake and
// WebSocket events) shares this decision; the resulting account state is still
// written by handleOpenAIAccountUpstreamError.
//
// Rate limits, overload and other transient failures keep their own policies.
func isOpenAIAccountFailure(statusCode int, body []byte) bool {
	if isOpenAIContentRejection(body) || isOpenAIContextWindowError("", body) {
		return false
	}
	if isOpenAIUpstreamAccessStateError("", body) {
		return true
	}
	switch statusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
		return true
	case http.StatusBadRequest:
		return isOpenAICodexPlanGatedModelError(statusCode, body) ||
			isAccountDisabledBadRequest(extractUpstreamErrorMessage(body))
	default:
		return false
	}
}

// 400 messages for which HandleUpstreamError permanently disables an account.
const (
	organizationDisabledPhrase         = "organization has been disabled"
	identityVerificationRequiredPhrase = "identity verification is required"
)

func isAccountDisabledBadRequest(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, organizationDisabledPhrase) ||
		strings.Contains(message, identityVerificationRequiredPhrase)
}

// isOpenAIContentRejection recognizes content and safety policy rejections from
// structured fields only. They follow the request to every account, so they
// must neither penalize the account nor trigger failover.
func isOpenAIContentRejection(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	for _, path := range openAISafetyReviewDetailPaths {
		if gjson.GetBytes(body, path).Exists() {
			return true
		}
	}
	for _, path := range []string{"error.code", "error.type", "response.error.code", "response.error.type"} {
		value := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, path).String()))
		if value == "cyber_policy" || value == "moderation_blocked" ||
			strings.Contains(value, "content_policy") ||
			strings.Contains(value, "content_filter") ||
			strings.Contains(value, "policy_violation") ||
			strings.Contains(value, "safety_violation") {
			return true
		}
	}
	return false
}

// isOpenAIAuthServiceUnavailable recognizes a 401 raised because the provider's
// own authentication service failed, for example
// `authentication failed (status=503): {"error":"Too many concurrent requests"}`.
// The credential was never judged, so it must not be refreshed or cooled down.
func isOpenAIAuthServiceUnavailable(statusCode int, body []byte) bool {
	if statusCode != http.StatusUnauthorized {
		return false
	}
	message := strings.ToLower(strings.TrimSpace(extractUpstreamErrorMessage(body)))
	if message == "" && !gjson.ValidBytes(body) {
		message = strings.ToLower(strings.TrimSpace(string(body)))
	}
	return strings.HasPrefix(message, "authentication failed (status=5") ||
		strings.HasPrefix(message, "authentication failed (status=429") ||
		strings.HasPrefix(message, "too many concurrent requests")
}

// openAIWSAccountFailureStatus resolves the HTTP status an error event stands
// for. An explicit status wins because the provider labels an expired token as
// invalid_request_error.
func openAIWSAccountFailureStatus(payload []byte, message string) int {
	for _, path := range openAIStreamErrorStatusPaths {
		if status := int(gjson.GetBytes(payload, path).Int()); status >= 400 && status <= 599 {
			return status
		}
	}
	if openAIStreamCredentialAuthFailure(payload) || openAIStreamFailedEventErrorCode(payload) == "token_expired" {
		return http.StatusUnauthorized
	}
	if isOpenAIPermissionDenied(payload) {
		return http.StatusForbidden
	}
	return openAIStreamFailedEventSemanticStatus(payload, message)
}

// isOpenAIPermissionDenied recognizes the codes that name a missing account
// permission. "forbidden" is not one of them: providers also use it to refuse
// the content of a single request.
func isOpenAIPermissionDenied(payload []byte) bool {
	for _, path := range []string{"response.error.code", "error.code", "code"} {
		switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, path).String())) {
		case "insufficient_scope", "permission_denied":
			return true
		}
	}
	return false
}

// isOpenAIRefreshTokenRejected reports whether the provider rejected the refresh
// token itself. Everything else, including access_denied, leaves the credential
// unjudged and must not disable the account permanently.
func isOpenAIRefreshTokenRejected(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, code := range []string{
		"invalid_grant", "invalid_refresh_token", "token_expired", "app_session_terminated",
		"refresh_token_reused", "refresh_token_invalidated",
	} {
		if strings.Contains(message, code) {
			return true
		}
	}
	return false
}

// openAIWSIngressStageTokenRefreshed marks a turn rejected for its access token
// after the token was replaced; the turn can be sent again on a new connection.
const openAIWSIngressStageTokenRefreshed = "token_refreshed"

// refreshOpenAIWSEventToken replaces an access token that the provider rejected
// in an event instead of the handshake. On success it returns the new token and
// a failover signal for callers that cannot resend the turn on this account; no
// account state is written because the account is healthy again.
func (s *OpenAIGatewayService) refreshOpenAIWSEventToken(ctx context.Context, account *Account, headers http.Header, payload []byte, rejectedToken string) (string, *UpstreamFailoverError) {
	if account == nil || account.Platform != PlatformOpenAI || isOpenAIContentRejection(payload) {
		return "", nil
	}
	message := extractOpenAISSEErrorMessage(payload)
	status := openAIWSAccountFailureStatus(payload, message)
	body := openAICapacityShedRuleBody(payload)
	token, refreshed := s.tryRefreshOpenAIOAuth401(ctx, account, status, body, rejectedToken)
	if !refreshed {
		return "", nil
	}
	return token, s.newOpenAIAccountFailoverError(account, status, headers, body, sanitizeUpstreamErrorMessage(message), false, false)
}

// handleOpenAIWSAccountFailureEvent applies the account state for an
// account-level error or response.failed event and returns the failover signal.
// It returns nil when the event does not describe the account.
func (s *OpenAIGatewayService) handleOpenAIWSAccountFailureEvent(ctx context.Context, account *Account, canonicalModel string, headers http.Header, payload []byte) *UpstreamFailoverError {
	if account == nil || account.Platform != PlatformOpenAI || isOpenAIContentRejection(payload) {
		return nil
	}
	message := extractOpenAISSEErrorMessage(payload)
	status := openAIWSAccountFailureStatus(payload, message)
	// The request has already been sent, so a bare 403 may be a content decision.
	if status == http.StatusForbidden && !openAIStream403AccountFailure(payload, message) {
		return nil
	}
	// Keep only the error fields: response.failed can echo request content.
	body := openAICapacityShedRuleBody(payload)
	if !isOpenAIAccountFailure(status, body) {
		return nil
	}
	shouldDisable := s.handleOpenAIAccountUpstreamError(ctx, account, status, headers, body, canonicalModel)
	return s.newOpenAIAccountFailoverError(account, status, headers, body, sanitizeUpstreamErrorMessage(message), shouldDisable, false)
}

// handleOpenAIWSDialAccountFailure is the handshake counterpart of
// handleOpenAIWSAccountFailureEvent. No request has been sent yet.
func (s *OpenAIGatewayService) handleOpenAIWSDialAccountFailure(ctx context.Context, account *Account, canonicalModel string, err error) *UpstreamFailoverError {
	var dialErr *openAIWSDialError
	if account == nil || account.Platform != PlatformOpenAI || !errors.As(err, &dialErr) || dialErr == nil ||
		!isOpenAIAccountFailure(dialErr.StatusCode, dialErr.ResponseBody) {
		return nil
	}
	shouldDisable := s.handleOpenAIAccountUpstreamError(ctx, account, dialErr.StatusCode, dialErr.ResponseHeaders, dialErr.ResponseBody, canonicalModel)
	message := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(dialErr.ResponseBody)))
	return s.newOpenAIAccountFailoverError(account, dialErr.StatusCode, dialErr.ResponseHeaders, dialErr.ResponseBody, message, shouldDisable, false)
}
