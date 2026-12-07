package service

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 上游内容审核拦截（例：生图中转回 451 "[CONTENT ERROR] image or prompt unsafe"）。
//
// 只认错误信息里的审核话术，不认状态码本身：451 也可能是地区 / 法律限制、账号或代理被封，
// 那些要照常走错误策略、冷却和换号，不能当成内容拦截回给客户。
//
// 这是对「这次请求的提示词 / 图片」的判定，不是账号或上游故障：换号、同号重试拿到的还是
// 同一家审核的同一个结论，冷却账号更会误伤正常请求。所以命中后不重试、不换号、不走错误策略、
// 不冷却，直接按入站协议回 403 内容拦截，和本地内容审核（content_policy_violation, 403）一致，
// TeamoRouter 按 content-safety 识别成 policy_rejection，不再跨渠道兜底或让客户反复重试。
//
// 例外：号打开了 content_reject_failover（这家审核比官方严，见 gemini_failover_policy.go），
// 命中后按 capability_miss 换号，组里都被拦就把上游原始错误交给 TeamoRouter 换渠道。

// GeminiContentBlockedReason 记在 ops 上游错误事件里，便于按原因筛选。
const GeminiContentBlockedReason = GatewayFailureReason("upstream_content_blocked")

const (
	geminiContentBlockedStatus = http.StatusForbidden
	geminiContentBlockedCode   = "content_policy_violation"
	// 文案里保留 "content filter"：TeamoRouter terminal_errors 的文本标记之一，
	// Gemini 原生格式没有 code/type 字段可放标识，只能靠 message 被识别。
	geminiContentBlockedMessagePrefix = "Request blocked by upstream content filter: the prompt or image did not pass the provider's content safety review. Please revise it before retrying."
)

// geminiContentBlockedBodyMarkers 是上游审核拒绝的原话（小写比较）。只看错误信封里的 message，
// 不扫整段回包，避免把回显的用户输入误判成审核结论。
var geminiContentBlockedBodyMarkers = []string{
	"[content error]",
	"image or prompt unsafe",
}

// geminiContentBlockedClientFormat 是入站协议，决定内容拦截错误体的格式。
type geminiContentBlockedClientFormat int

const (
	geminiContentBlockedClaude geminiContentBlockedClientFormat = iota
	geminiContentBlockedGeminiNative
	geminiContentBlockedChatCompletions
	geminiContentBlockedResponses
)

// UpstreamContentBlockedError 表示请求被上游内容审核拒绝，响应已按入站协议写给客户端。
// handler 据此把这次尝试记为请求层结论，而不是账号失败。
type UpstreamContentBlockedError struct {
	UpstreamStatusCode int
	Message            string
}

func (e *UpstreamContentBlockedError) Error() string {
	return "upstream content blocked: " + e.Message
}

// IsUpstreamContentBlocked 判断 Forward 返回的错误是否是上游内容审核拦截。
func IsUpstreamContentBlocked(err error) bool {
	var blocked *UpstreamContentBlockedError
	return errors.As(err, &blocked)
}

// isGeminiUpstreamContentBlocked：上游错误（任意 4xx/5xx，含 451）的错误信息带审核话术。
// 不带话术的 451 不算，交给原有的错误处理。
func isGeminiUpstreamContentBlocked(statusCode int, body []byte) bool {
	if statusCode < 400 {
		return false
	}
	text := strings.TrimSpace(extractUpstreamErrorMessage(body))
	if text == "" && !gjson.ValidBytes(body) {
		// 纯文本错误体（非 JSON）：整段就是错误信息。
		text = string(body)
	}
	text = strings.ToLower(text)
	for _, marker := range geminiContentBlockedBodyMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// geminiContentBlockedClientMessage 给客户看的文案：固定说明 + 上游原话（已脱敏）。
func geminiContentBlockedClientMessage(upstreamMsg string) string {
	if upstreamMsg == "" {
		return geminiContentBlockedMessagePrefix
	}
	return geminiContentBlockedMessagePrefix + " Upstream: " + upstreamMsg
}

// handleGeminiUpstreamContentBlock 在拿到上游错误响应（错误体已由 bufferGeminiErrorBody 读进内存）
// 后立即调用，先于重试、错误策略、换号和冷却。没命中时返回 nil，resp.Body 原样可再读；
// 命中时已把内容拦截错误写给客户端，返回 *UpstreamContentBlockedError。
func (s *GeminiMessagesCompatService) handleGeminiUpstreamContentBlock(
	c *gin.Context,
	account *Account,
	resp *http.Response,
	requestIDHeader string,
	format geminiContentBlockedClientFormat,
) error {
	if resp == nil || resp.StatusCode < 400 || resp.Body == nil {
		return nil
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))

	body := unwrapIfNeeded(account != nil && account.Type == AccountTypeOAuth, raw)
	if !isGeminiUpstreamContentBlocked(resp.StatusCode, body) {
		return nil
	}

	upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(body)))
	if upstreamMsg == "" && !gjson.ValidBytes(body) {
		upstreamMsg = sanitizeUpstreamErrorMessage(strings.TrimSpace(truncateString(string(body), 512)))
	}
	upstreamRequestID := geminiOpsUpstreamRequestID(account, resp.Header, requestIDHeader)
	// 打开 content_reject_failover 的号（审核比别家严的中转）：不当成请求层结论，按 capability_miss
	// 换号；组里都被拦时上游原始错误交给 TeamoRouter，由它换渠道兜底。
	if account.geminiContentRejectFailover() {
		if failoverErr := s.geminiImmediateFailover(c, account, resp.StatusCode, body, upstreamRequestID); failoverErr != nil {
			return failoverErr
		}
	}
	if requestID := strings.TrimSpace(resp.Header.Get(requestIDHeader)); requestIDHeader != "" && requestID != "" {
		c.Header("x-request-id", requestID)
	}

	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
	if account != nil {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  upstreamRequestID,
			Kind:               "content_blocked",
			Scope:              string(GatewayFailureScopeRequest),
			Reason:             string(GeminiContentBlockedReason),
			Message:            upstreamMsg,
			Detail:             s.upstreamErrorDetail(body),
		})
	}

	writeGeminiContentBlockedError(c, format, geminiContentBlockedClientMessage(upstreamMsg))
	return &UpstreamContentBlockedError{UpstreamStatusCode: resp.StatusCode, Message: upstreamMsg}
}

// writeGeminiContentBlockedError 按入站协议写 403 内容拦截错误。
func writeGeminiContentBlockedError(c *gin.Context, format geminiContentBlockedClientFormat, message string) {
	MarkResponseCommitted(c)
	switch format {
	case geminiContentBlockedGeminiNative:
		// Google 错误格式没有 code 字符串字段；TeamoRouter 靠 message 里的 "content filter" 识别。
		c.JSON(geminiContentBlockedStatus, gin.H{
			"error": gin.H{
				"code":    geminiContentBlockedStatus,
				"message": message,
				"status":  "PERMISSION_DENIED",
			},
		})
	case geminiContentBlockedChatCompletions, geminiContentBlockedResponses:
		// 与 OpenAI 自己的内容策略拒绝同形：type=invalid_request_error, code=content_policy_violation。
		c.JSON(geminiContentBlockedStatus, gin.H{
			"error": gin.H{
				"type":    "invalid_request_error",
				"code":    geminiContentBlockedCode,
				"message": message,
			},
		})
	default:
		c.JSON(geminiContentBlockedStatus, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    "invalid_request_error",
				"code":    geminiContentBlockedCode,
				"message": message,
			},
		})
	}
}
