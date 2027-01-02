package service

import (
	"context"
	"maps"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// OpenAIUpstreamRejectFailoverReason marks an upstream rejection that an
// administrator configured as request-scoped for one account: the request may
// be retried on another account, and the rejecting account stays healthy.
const OpenAIUpstreamRejectFailoverReason GatewayFailureReason = "openai_upstream_reject_failover"

// UpstreamRejectFailoverRulesCredentialKey stores the per-account rules.
const UpstreamRejectFailoverRulesCredentialKey = "upstream_reject_failover_rules"

// UpstreamRejectFailoverRule describes one structured upstream rejection.
// Every non-empty field must match. Only error.code, error.type and
// error.message of a JSON error body are read; fields that may echo client
// input, such as error.param, and non-JSON bodies are never matched.
type UpstreamRejectFailoverRule struct {
	StatusCode      int    `json:"status_code"`
	ErrorCode       string `json:"error_code,omitempty"`
	ErrorType       string `json:"error_type,omitempty"`
	MessageContains string `json:"message_contains,omitempty"`
	Description     string `json:"description,omitempty"`
}

// GetUpstreamRejectFailoverRules returns the valid rules configured on an
// OpenAI-compatible API-key account. A rule needs an HTTP error status and at
// least one structured field; invalid entries are ignored.
func (a *Account) GetUpstreamRejectFailoverRules() []UpstreamRejectFailoverRule {
	if a == nil || a.Credentials == nil || a.Type != AccountTypeAPIKey ||
		!a.IsOpenAICompatible() || a.Platform == PlatformGrok {
		return nil
	}
	raw, ok := a.Credentials[UpstreamRejectFailoverRulesCredentialKey].([]any)
	if !ok {
		return nil
	}
	rules := make([]UpstreamRejectFailoverRule, 0, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rule := UpstreamRejectFailoverRule{
			StatusCode:      parseTempUnschedInt(entry["status_code"]),
			ErrorCode:       parseTempUnschedString(entry["error_code"]),
			ErrorType:       parseTempUnschedString(entry["error_type"]),
			MessageContains: parseTempUnschedString(entry["message_contains"]),
			Description:     parseTempUnschedString(entry["description"]),
		}
		if rule.StatusCode < http.StatusBadRequest || rule.StatusCode > 599 ||
			(rule.ErrorCode == "" && rule.ErrorType == "" && rule.MessageContains == "") {
			continue
		}
		rules = append(rules, rule)
	}
	return rules
}

// matchUpstreamRejectFailoverRule reports the first rule matching the
// structured error fields of body.
func matchUpstreamRejectFailoverRule(rules []UpstreamRejectFailoverRule, statusCode int, body []byte) (UpstreamRejectFailoverRule, bool) {
	if len(rules) == 0 || !gjson.ValidBytes(body) {
		return UpstreamRejectFailoverRule{}, false
	}
	errObj := gjson.GetBytes(body, "error")
	if !errObj.IsObject() {
		return UpstreamRejectFailoverRule{}, false
	}
	code := errObj.Get("code")
	codeValue := ""
	if code.Type == gjson.String || code.Type == gjson.Number {
		codeValue = strings.TrimSpace(code.String())
	}
	typeValue := ""
	if typ := errObj.Get("type"); typ.Type == gjson.String {
		typeValue = strings.TrimSpace(typ.Str)
	}
	messageValue := ""
	if msg := errObj.Get("message"); msg.Type == gjson.String {
		messageValue = strings.ToLower(msg.Str)
	}
	for _, rule := range rules {
		if rule.StatusCode != statusCode {
			continue
		}
		if rule.ErrorCode != "" && !strings.EqualFold(rule.ErrorCode, codeValue) {
			continue
		}
		if rule.ErrorType != "" && !strings.EqualFold(rule.ErrorType, typeValue) {
			continue
		}
		if rule.MessageContains != "" && !strings.Contains(messageValue, strings.ToLower(rule.MessageContains)) {
			continue
		}
		return rule, true
	}
	return UpstreamRejectFailoverRule{}, false
}

// openAIUpstreamRejectFailover returns a request-scoped failover signal when
// the account's configured rules recognize the upstream error. It performs no
// account or model state writes: the caller must return the signal before any
// error policy, cooldown, rate-limit or health handling runs.
//
// cyber_policy, Claude Safeguard and context-window errors never qualify, even
// if a rule matches, and a response that has already been committed to the
// client is left to the ordinary error path. models scopes Claude Safeguard
// detection the same way as the ordinary failover check of each caller.
func (s *OpenAIGatewayService) openAIUpstreamRejectFailover(
	c *gin.Context,
	account *Account,
	resp *http.Response,
	respBody []byte,
	upstreamMsg string,
	models ...string,
) *UpstreamFailoverError {
	if s == nil || s.accountRepo == nil || account == nil || resp == nil {
		// A bare forwarding service has no account selector to consume the signal.
		return nil
	}
	if c != nil && IsResponseCommitted(c) {
		return nil
	}
	rules := account.GetUpstreamRejectFailoverRules()
	if len(rules) == 0 {
		return nil
	}
	if hit, _, _ := detectOpenAICyberPolicy(respBody); hit {
		return nil
	}
	if isClaudeSafeguardForAccount(account, resp.StatusCode, respBody, models...) {
		return nil
	}
	if isOpenAIContextWindowError(upstreamMsg, respBody) {
		return nil
	}
	if _, ok := matchUpstreamRejectFailoverRule(rules, resp.StatusCode, respBody); !ok {
		return nil
	}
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
		UpstreamRequestID:  resp.Header.Get("x-request-id"),
		Kind:               "failover",
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})
	return &UpstreamFailoverError{
		StatusCode:        resp.StatusCode,
		ResponseBody:      respBody,
		ResponseHeaders:   resp.Header.Clone(),
		Stage:             GatewayFailureStageInference,
		Scope:             GatewayFailureScopeRequest,
		Reason:            OpenAIUpstreamRejectFailoverReason,
		NextAccountAction: NextAccountRetry,
	}
}

// Only opted-in accounts need to preserve the headers from before the SSE
// attempt. A rejected stream must not leak its request ID or leave a JSON
// exhaustion response labelled as text/event-stream.
func openAIStreamRejectHeaders(c *gin.Context, account *Account) http.Header {
	if account == nil || account.Credentials[UpstreamRejectFailoverRulesCredentialKey] == nil {
		return nil
	}
	return c.Writer.Header().Clone()
}

// Called only before client output. Match the semantic status of the full
// event, but give the HTTP matcher and exhaustion path only the nested error.
func (s *OpenAIGatewayService) openAIStreamRejectFailover(
	c *gin.Context, account *Account, resp *http.Response, before http.Header,
	eventType string, payload []byte, message string, models ...string,
) *UpstreamFailoverError {
	if before == nil || eventType != "response.failed" || !gjson.ValidBytes(payload) ||
		isOpenAIContextWindowError(message, payload) {
		return nil
	}
	errObj := gjson.GetBytes(payload, "response.error")
	if !errObj.IsObject() {
		return nil
	}
	rejection := &http.Response{
		StatusCode: openAIStreamFailureStatus(payload, message),
		Header:     resp.Header,
	}
	body := []byte(`{"error":` + errObj.Raw + `}`)
	// Safeguard detection expects the HTTP 200 of a stream frame, not the
	// semantic status, which can be a 5xx for an unclassified error.
	if isClaudeSafeguardForAccount(account, http.StatusOK, body, models...) {
		return nil
	}
	failover := s.openAIUpstreamRejectFailover(c, account, rejection, body, message)
	if failover != nil && !c.Writer.Written() {
		headers := c.Writer.Header()
		clear(headers)
		maps.Copy(headers, before)
	}
	return failover
}

// IsOpenAIUpstreamRejectFailover reports whether the failover came from a
// configured request-scoped upstream rejection.
func (e *UpstreamFailoverError) IsOpenAIUpstreamRejectFailover() bool {
	return e != nil && e.Reason == OpenAIUpstreamRejectFailoverReason
}

type openAIStickyBindingFrozenKey struct{}

// WithOpenAIStickyBindingFrozen marks the remaining attempts of a request so
// that they neither create, replace nor delete OpenAI sticky-session bindings.
// A request-scoped rejection says nothing about the rejecting account, so the
// session keeps the binding it had before the request failed over.
func WithOpenAIStickyBindingFrozen(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, openAIStickyBindingFrozenKey{}, true)
}

func openAIStickyBindingFrozen(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	frozen, _ := ctx.Value(openAIStickyBindingFrozenKey{}).(bool)
	return frozen
}
