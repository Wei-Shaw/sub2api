package service

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var claudeRefusalMarkerBytes = []byte("refusal")

// Account-level or parameter-validation markers that must never be classified
// as a user-content Claude Safeguard violation.
var claudeSafeguardExclusionMarkers = []string{
	"organization has been disabled",
	"credit balance",
	"identity verification is required",
	"updated consumer terms",
	"only authorized for use with claude code",
	"operation not allowed",
	"model use case details have not been submitted",
	"unrecognized request argument",
	"unknown parameter",
	"unsupported parameter",
	"unexpected parameter",
	"invalid parameter",
	"invalid value",
	"unrecognized parameter",
	"extra inputs are not permitted",
	"field required",
	"invalid schema",
}

// Verified real-world Anthropic Claude / Claude Code / Bedrock safeguard error markers.
var claudeSafeguardMessageMarkers = []string{
	"triggered cyber-related safeguards",
	"cyber-related safeguards",
	"triggered bio-related safeguards",
	"bio-related safeguards",
	"safeguards flagged this",
	"cyber verification program",
	"claude.com/form/cyber-use-case",
	"violate our usage policy",
	"violates our usage policy",
	"violate anthropic's usage policy",
	"violates anthropic's usage policy",
	"anthropic.com/legal/aup",
	"blocked by content filtering policy",
	"blocked by our safety systems",
	"rejected by our safety systems",
	"flagged by our safety systems",
}

// DetectClaudeSafeguardError checks whether an Anthropic / Claude / Bedrock
// HTTP error or SSE error event payload represents an upstream Safeguard /
// Usage Policy / Content Filtering block.
func DetectClaudeSafeguardError(statusCode int, payload []byte) (hit bool, category string, message string) {
	if len(payload) == 0 {
		return false, "", ""
	}
	bedrockFilter := isBedrockContentFilterError(statusCode, payload)
	if !bedrockFilter &&
		statusCode != http.StatusBadRequest &&
		statusCode != http.StatusForbidden &&
		statusCode != http.StatusOK {
		return false, "", ""
	}
	if statusCode == http.StatusOK {
		// On 200 OK streams, only consider SSE error envelopes.
		eventType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "type").String()))
		if eventType != "error" && !gjson.GetBytes(payload, "error").Exists() {
			return false, "", ""
		}
	}

	rawParam := strings.TrimSpace(gjson.GetBytes(payload, "error.param").String())
	if rawParam != "" {
		return false, "", ""
	}

	msg := strings.TrimSpace(extractUpstreamErrorMessage(payload))
	lowerMsg := strings.ToLower(msg)
	for _, excluded := range claudeSafeguardExclusionMarkers {
		if lowerMsg != "" && strings.Contains(lowerMsg, excluded) {
			return false, "", ""
		}
	}

	if bedrockFilter {
		return true, ContentModerationActionClaudeSafeguard + ":content_filter", msg
	}

	lowerCode := strings.ToLower(strings.TrimSpace(extractUpstreamErrorCode(payload)))
	lowerType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.type").String()))

	switch {
	case lowerCode == "cyber_policy":
		return true, ContentModerationActionClaudeSafeguard + ":cyber", msg
	case lowerCode == "content_filter" || lowerCode == "contentfilter" || strings.Contains(lowerCode, "content_filter"):
		return true, ContentModerationActionClaudeSafeguard + ":content_filter", msg
	case lowerCode == "content_policy_violation" ||
		lowerType == "content_policy_violation" ||
		lowerType == "policy_error" ||
		lowerCode == "safeguard" ||
		lowerCode == "safeguards" ||
		strings.Contains(lowerCode, "safeguard") ||
		strings.Contains(lowerCode, "content_policy") ||
		strings.Contains(lowerCode, "policy_violation") ||
		strings.Contains(lowerCode, "safety_violation"):
		return true, classifyClaudeSafeguardCategory(lowerMsg), msg
	}

	if lowerMsg == "" {
		return false, "", ""
	}
	for _, marker := range claudeSafeguardMessageMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true, classifyClaudeSafeguardCategory(lowerMsg), msg
		}
	}
	return false, "", ""
}

func classifyClaudeSafeguardCategory(lowerMsg string) string {
	switch {
	case strings.Contains(lowerMsg, "cyber"):
		return ContentModerationActionClaudeSafeguard + ":cyber"
	case strings.Contains(lowerMsg, "bio-related") || strings.Contains(lowerMsg, "biological"):
		return ContentModerationActionClaudeSafeguard + ":bio"
	case strings.Contains(lowerMsg, "content filtering policy"):
		return ContentModerationActionClaudeSafeguard + ":content_filter"
	default:
		return ContentModerationActionClaudeSafeguard
	}
}

// DetectClaudeRefusalPayload inspects an Anthropic / Claude JSON response or
// SSE frame (message_delta / message_start / non-stream message) for
// stop_reason == "refusal" and extracts optional stop_details.category and
// stop_details.explanation.
func DetectClaudeRefusalPayload(payload []byte) (hit bool, category string, message string) {
	if len(payload) == 0 || !bytes.Contains(payload, claudeRefusalMarkerBytes) {
		return false, "", ""
	}

	var details gjson.Result
	matched := false
	switch {
	case strings.EqualFold(strings.TrimSpace(gjson.GetBytes(payload, "stop_reason").String()), "refusal"):
		matched = true
		details = gjson.GetBytes(payload, "stop_details")
	case strings.EqualFold(strings.TrimSpace(gjson.GetBytes(payload, "delta.stop_reason").String()), "refusal"):
		matched = true
		details = gjson.GetBytes(payload, "delta.stop_details")
	case strings.EqualFold(strings.TrimSpace(gjson.GetBytes(payload, "message.stop_reason").String()), "refusal"):
		matched = true
		details = gjson.GetBytes(payload, "message.stop_details")
	}
	if !matched {
		return false, "", ""
	}

	rawCat := ""
	explanation := ""
	if details.Exists() && details.IsObject() {
		rawCat = strings.ToLower(strings.TrimSpace(details.Get("category").String()))
		explanation = strings.TrimSpace(details.Get("explanation").String())
	}
	if rawCat != "" {
		category = "refusal:" + rawCat
	} else {
		category = "refusal"
	}

	if explanation != "" {
		message = explanation
	} else if text := extractFirstClaudeTextBlock(payload); text != "" {
		message = text
	} else if rawCat != "" {
		message = "Model declined request (stop_reason=refusal, category=" + rawCat + ")"
	} else {
		message = "Model declined request (stop_reason=refusal)"
	}
	return true, category, message
}

func extractFirstClaudeTextBlock(payload []byte) string {
	content := gjson.GetBytes(payload, "content")
	if !content.IsArray() {
		return ""
	}
	var found string
	content.ForEach(func(_, item gjson.Result) bool {
		typ := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
		if typ == "" || typ == "text" {
			if t := strings.TrimSpace(item.Get("text").String()); t != "" {
				found = t
				return false
			}
		}
		return true
	})
	return found
}

// sanitizeClaudeSafeguardBodyForMark scrubs opaque upstream tokens (such as
// stop_details.fallback_credit_token) before storing the raw payload in
// CyberPolicyMark.Body.
func sanitizeClaudeSafeguardBodyForMark(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	cleaned := payload
	for _, path := range []string{
		"stop_details.fallback_credit_token",
		"delta.stop_details.fallback_credit_token",
		"message.stop_details.fallback_credit_token",
	} {
		if gjson.GetBytes(cleaned, path).Exists() && gjson.GetBytes(cleaned, path).Type != gjson.Null {
			if next, err := sjson.SetBytes(cleaned, path, "[REDACTED]"); err == nil {
				cleaned = next
			}
		}
	}
	return truncateString(string(cleaned), 4096)
}

func effectiveClaudeSafeguardProvider(platform string) string {
	if p := strings.TrimSpace(platform); p != "" {
		return p
	}
	return PlatformAnthropic
}

func claudeAccountPlatform(account *Account) string {
	if account != nil && strings.TrimSpace(account.Platform) != "" {
		return strings.TrimSpace(account.Platform)
	}
	return PlatformAnthropic
}

// MarkClaudeSafeguardError detects and marks an Anthropic / Bedrock Safeguard
// HTTP or SSE error on c using the shared cyber-policy governance mark.
func MarkClaudeSafeguardError(c *gin.Context, platform string, statusCode int, payload []byte, usage *ClaudeUsage) bool {
	hit, category, msg := DetectClaudeSafeguardError(statusCode, payload)
	if !hit {
		return false
	}
	recordedStatus := statusCode
	if isBedrockContentFilterError(statusCode, payload) {
		recordedStatus = http.StatusBadRequest
	}
	mark := CyberPolicyMark{
		Code:           ContentModerationActionClaudeSafeguard,
		Action:         ContentModerationActionClaudeSafeguard,
		Category:       category,
		Provider:       effectiveClaudeSafeguardProvider(platform),
		Message:        sanitizeUpstreamErrorMessage(msg),
		Body:           sanitizeClaudeSafeguardBodyForMark(payload),
		UpstreamStatus: recordedStatus,
	}
	if usage != nil {
		mark.UpstreamInTok = usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens
		mark.UpstreamOutTok = usage.OutputTokens
	}
	MarkOpsCyberPolicy(c, mark)
	return true
}

// MarkClaudeRefusalPayload detects and marks stop_reason=="refusal" on c using
// the shared cyber-policy governance mark.
func MarkClaudeRefusalPayload(c *gin.Context, platform string, payload []byte, usage *ClaudeUsage) bool {
	hit, category, msg := DetectClaudeRefusalPayload(payload)
	if !hit {
		return false
	}
	mark := CyberPolicyMark{
		Code:           "refusal",
		Action:         ContentModerationActionClaudeSafeguard,
		Category:       category,
		Provider:       effectiveClaudeSafeguardProvider(platform),
		Message:        sanitizeUpstreamErrorMessage(msg),
		Body:           sanitizeClaudeSafeguardBodyForMark(payload),
		UpstreamStatus: http.StatusOK,
	}
	if usage != nil {
		mark.UpstreamInTok = usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens
		mark.UpstreamOutTok = usage.OutputTokens
	}
	MarkOpsCyberPolicy(c, mark)
	return true
}
