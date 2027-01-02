package service

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// openAIUpstreamClientErrorFallbackType 是上游没给 error.type 时的兜底值。
// 与 handleCompatErrorResponse 对 400 的取值保持一致。
const openAIUpstreamClientErrorFallbackType = "invalid_request_error"

// openAIUpstreamClientErrorFallbackMessage 是上游连 message 都没给时的兜底文案。
// 仍然比 "Upstream request failed" 明确：它说明拒绝来自请求本身，而不是链路故障。
const openAIUpstreamClientErrorFallbackMessage = "Upstream rejected the request"

// isOpenAIDeterministicClientError 判断上游状态码是否表示「请求本身非法」。
//
// 只认 400：同一份请求体换任何账号、重试多少次都会得到同样的结果。
//   - 401/402/403 是网关运营方的凭据/账单问题，继续包成 502，不向客户端暴露上游账号状态。
//   - 404/405 既可能是模型不存在，也可能是上游 base_url 配错，同属运营方问题，保持现状。
//   - 429 已有独立分支映射成 429。
//   - 413 在更上面就按 request-body-too-large 走 failover 了。
func isOpenAIDeterministicClientError(statusCode int) bool {
	return statusCode == http.StatusBadRequest
}

// writeOpenAIUpstreamClientError 以 OpenAI 错误体形状回写确定性客户端错误。
//
// 保留上游的 type/code/param：客户端靠 param 定位是哪个字段非法（上游会给出形如
// input[8].tools[1].tools[2].parameters 的路径），靠 code 判断是否值得重试。归一成
// {type:"upstream_error", message:"Upstream request failed"} 会把这些信息全部抹掉。
//
// upstreamMsg 由调用方传入，调用方已做过 sanitizeUpstreamErrorMessage 与
// redactAgentIdentitySensitiveBody；这里不重复清洗，也不回落读取原始 body 的
// message，避免绕开那两道脱敏。
// writeOpenAIContextLengthExceededError writes the OpenAI Responses shape for a
// prompt that does not fit the model's context window, so clients can tell it
// apart from other rejected requests (for example to compact and resend).
func writeOpenAIContextLengthExceededError(c *gin.Context, statusCode int, message string) {
	if isOpenAISSEStreamCommitted(c) {
		writeOpenAICompactSSERequestScopedFailureEvent(c, statusCode, "invalid_request_error", "context_length_exceeded", message)
		return
	}
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    "invalid_request_error",
			"code":    "context_length_exceeded",
			"message": message,
		},
	})
}

func writeOpenAIUpstreamClientError(c *gin.Context, statusCode int, body []byte, upstreamMsg string) {
	errType := strings.TrimSpace(gjson.GetBytes(body, "error.type").String())
	if errType == "" {
		errType = openAIUpstreamClientErrorFallbackType
	}
	code := strings.TrimSpace(extractUpstreamErrorCode(body))
	message := strings.TrimSpace(upstreamMsg)
	if message == "" {
		message = openAIUpstreamClientErrorFallbackMessage
	}
	if isOpenAISSEStreamCommitted(c) {
		sseCode := code
		if sseCode == "" {
			sseCode = errType
		}
		writeOpenAICompactSSERequestScopedFailureEvent(c, statusCode, errType, sseCode, message)
		return
	}
	errorPayload := gin.H{
		"type":    errType,
		"message": message,
	}
	if code != "" {
		errorPayload["code"] = code
	}
	if param := strings.TrimSpace(gjson.GetBytes(body, "error.param").String()); param != "" {
		errorPayload["param"] = param
	}

	c.JSON(statusCode, gin.H{"error": errorPayload})
}

// WriteOpenAIUpstreamClientError preserves a structured deterministic upstream
// client error when the handler has exhausted all eligible accounts.
func WriteOpenAIUpstreamClientError(c *gin.Context, statusCode int, body []byte, upstreamMsg string) {
	writeOpenAIUpstreamClientError(c, statusCode, body, upstreamMsg)
}

func extractOpenAISSETerminalStringField(account *Account, payload []byte, paths ...string) string {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return ""
	}
	for _, path := range paths {
		res := gjson.GetBytes(payload, path)
		if res.Type != gjson.String {
			continue
		}
		field := sanitizeOpenAIPassthroughClientErrorText(account, res.Str)
		if field == "" || len(field) > openAIPassthroughClientErrorFieldMaxBytes {
			continue
		}
		return field
	}
	return ""
}

// extractOpenAISSETerminalErrorFields reads scalar type, code, and param fields
// from an SSE response.failed or bare error payload. Top-level "type" is excluded
// because it carries the SSE event discriminator rather than the error category.
func extractOpenAISSETerminalErrorFields(account *Account, payload []byte) (errType, code, param string) {
	errType = extractOpenAISSETerminalStringField(account, payload, "response.error.type", "error.type")
	code = extractOpenAISSETerminalStringField(account, payload, "response.error.code", "error.code", "code")
	param = extractOpenAISSETerminalStringField(account, payload, "response.error.param", "error.param", "param")
	return errType, code, param
}

func isOpenAIStreamDeterministicClientErrorCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "invalid_request",
		"invalid_request_error",
		"bad_request_error",
		"invalid_argument",
		"invalid_value",
		"invalid_type",
		"invalid_prompt",
		"invalid_json_schema",
		"invalid_encrypted_content",
		"invalid_image",
		"invalid_image_format",
		"invalid_image_url",
		"invalid_base64_image",
		"invalid_file",
		"missing_required_parameter",
		"unknown_parameter",
		"unsupported_value",
		"unsupported_parameter",
		"context_length_exceeded",
		"context_too_large",
		"string_above_max_length",
		"integer_below_min_value",
		"array_above_max_length",
		"previous_response_not_found",
		"thinking_signature_invalid",
		"cyber_policy",
		"content_policy_violation":
		return true
	default:
		return false
	}
}

func openAIStreamExplicitErrorStatus(payload []byte) (int, bool) {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return 0, false
	}
	for _, path := range openAIStreamErrorStatusPaths {
		res := gjson.GetBytes(payload, path)
		if res.Type == gjson.Number {
			status := int(res.Int())
			if status >= http.StatusBadRequest && status <= 599 {
				return status, true
			}
		}
	}
	return 0, false
}

func isOpenAIStreamNonClientProviderCode(lowerCode string) bool {
	switch lowerCode {
	case "insufficient_quota",
		"billing_hard_limit_reached",
		"usage_limit_reached",
		"quota_exceeded",
		"rate_limit_exceeded",
		"rate_limit_error",
		"model_not_found",
		"model_not_available",
		"unsupported_model",
		"model_not_supported",
		"authentication_error",
		"permission_error",
		"permission_denied",
		"invalid_api_key",
		"token_expired",
		"token_revoked":
		return true
	default:
		return false
	}
}

func isOpenAIStreamGenericServerCodeOrType(lower string) bool {
	switch lower {
	case "server_error",
		"internal_server_error",
		"internal_error",
		"upstream_error",
		"service_unavailable",
		"overloaded_error",
		"api_error":
		return true
	default:
		return false
	}
}

func hasOpenAIStreamProviderOrAuthErrorMarker(combinedLower string) bool {
	if combinedLower == "" {
		return false
	}
	for _, marker := range []string{
		"insufficient_quota",
		"billing_hard_limit",
		"usage_limit",
		"quota_exceeded",
		"rate_limit",
		"model_not_found",
		"model not found",
		"model is not supported",
		"unknown model",
		"unknown provider for model",
		"unauthorized",
		"authentication",
		"invalid_api_key",
		"token_expired",
		"token expired",
		"token_revoked",
		"access denied",
		"forbidden",
		"permission_error",
		"permission_denied",
	} {
		if strings.Contains(combinedLower, marker) {
			return true
		}
	}
	return false
}

func hasOpenAIStreamTransientRetryMarker(combinedLower string) bool {
	if combinedLower == "" {
		return false
	}
	return strings.Contains(combinedLower, "temporary") ||
		strings.Contains(combinedLower, "try again") ||
		strings.Contains(combinedLower, "please retry")
}

// isOpenAIStreamDeterministicClientError reports whether an SSE error or
// response.failed frame represents a deterministic HTTP 400 client request
// failure. Explicit non-400 statuses, transient/retryable failures, capacity
// shedding, rate/billing/quota limits, model availability errors, and
// credential/access errors take precedence and return false.
func isOpenAIStreamDeterministicClientError(payload []byte, message string) bool {
	if openAIImagePatchLimitMessage(http.StatusOK, payload) != "" && !openAIStreamCredentialAuthFailure(payload) && !isOpenAIUpstreamAccessStateError(message, payload) {
		return true
	}
	if explicitStatus, ok := openAIStreamExplicitErrorStatus(payload); ok && explicitStatus != http.StatusBadRequest {
		return false
	}
	if isOpenAITransientProcessingError(http.StatusBadRequest, message, payload) ||
		isOpenAIUpstreamCapacityShedEvent(payload) ||
		isOpenAIUpstreamAccessStateError(message, payload) ||
		openAIStreamCredentialAuthFailure(payload) {
		return false
	}
	switch openAIStreamFailureStatus(payload, message) {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable, 529:
		return false
	}
	errType, code, _ := extractOpenAISSETerminalErrorFields(nil, payload)
	lowerType := strings.ToLower(errType)
	lowerCode := strings.ToLower(code)
	if isOpenAIStreamNonClientProviderCode(lowerCode) || isOpenAIStreamNonClientProviderCode(lowerType) {
		return false
	}
	combinedLower := strings.ToLower(strings.TrimSpace(message + " " + lowerCode + " " + lowerType))
	if hasOpenAIStreamProviderOrAuthErrorMarker(combinedLower) {
		return false
	}
	if isOpenAIContextWindowError(message, payload) {
		return true
	}
	if hit, _, _ := detectOpenAICyberPolicy(payload); hit {
		return true
	}
	if hasOpenAIStreamTransientRetryMarker(combinedLower) {
		return false
	}
	if isOpenAIStreamGenericServerCodeOrType(lowerCode) || isOpenAIStreamGenericServerCodeOrType(lowerType) {
		return false
	}
	if strings.Contains(lowerType, "invalid_request") ||
		lowerType == "bad_request_error" ||
		lowerType == "content_policy_violation" {
		return true
	}
	if isOpenAIStreamDeterministicClientErrorCode(lowerCode) {
		return true
	}
	explicitStatus, hasExplicit := openAIStreamExplicitErrorStatus(payload)
	return hasExplicit && explicitStatus == http.StatusBadRequest && lowerType == "" && lowerCode == ""
}

func openAINonStreamingClientErrorPayload(account *Account, payload []byte, message string) (errType, code, param, clientMsg string) {
	clientMsg = sanitizeOpenAIPassthroughClientErrorText(account, message)
	if clientMsg == "" {
		clientMsg = openAIUpstreamClientErrorFallbackMessage
	}
	rawType, rawCode, rawParam := extractOpenAISSETerminalErrorFields(account, payload)
	errType = openAIUpstreamClientErrorFallbackType
	code = rawCode
	param = rawParam
	if code == "" && rawType != "" && !strings.EqualFold(rawType, openAIUpstreamClientErrorFallbackType) {
		code = rawType
	}
	if isOpenAIContextWindowError(clientMsg, payload) &&
		(code == "" || strings.EqualFold(code, "upstream_error") || strings.EqualFold(code, "server_error")) {
		code = "context_length_exceeded"
	} else if strings.EqualFold(code, "upstream_error") || strings.EqualFold(code, "server_error") {
		code = ""
	}
	return errType, code, param, clientMsg
}
