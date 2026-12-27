package service

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const maxModerationCategoryRunes = 64

var (
	claudeRefusalMarkerBytes             = []byte("refusal")
	claudeGuardrailIntervenedMarkerBytes = []byte("guardrail_intervened")
	claudeContentFilteredMarkerBytes     = []byte("content_filtered")
)

// Unambiguous Anthropic / Claude / Bedrock safeguard signatures that never
// appear in ordinary OpenAI / CN-provider generic content filters.
var unambiguousClaudeSafeguardMessageMarkers = []string{
	"triggered cyber-related safeguards",
	"cyber-related safeguards",
	"triggered bio-related safeguards",
	"bio-related safeguards",
	"triggered frontier-llm-related safeguards",
	"frontier-llm-related safeguards",
	"frontier_llm safeguards",
	"llm-related safeguards",
	"details: frontier_llm",
	"category: frontier_llm",
	"cryptanalysis-related safeguards",
	"details: cryptanalysis",
	"category: cryptanalysis",
	"reasoning_extraction safeguards",
	"details: reasoning_extraction",
	"category: reasoning_extraction",
	"request for claude's internal reasoning",
	"details: general_harms",
	"category: general_harms",
	"safeguards flagged this",
	"cyber verification program",
	"claude.com/form/cyber-use-case",
	"violate anthropic's usage policy",
	"violates anthropic's usage policy",
	"violating anthropic's usage policy",
	"violate anthropic's acceptable use policy",
	"violates anthropic's acceptable use policy",
	"anthropic.com/legal/aup",
	"blocked by content filtering policy",
}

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
	"does not exist",
	"model_not_found",
	"invalid tool",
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
	"triggered frontier-llm-related safeguards",
	"frontier-llm-related safeguards",
	"frontier_llm safeguards",
	"llm-related safeguards",
	"details: frontier_llm",
	"category: frontier_llm",
	"cryptanalysis-related safeguards",
	"details: cryptanalysis",
	"category: cryptanalysis",
	"-related safeguards",
	"triggered safeguards",
	"safeguards flagged",
	"flagged by safeguards",
	"blocked by safeguards",
	"declined by safeguards",
	"reasoning_extraction safeguards",
	"details: reasoning_extraction",
	"category: reasoning_extraction",
	"request for claude's internal reasoning",
	"details: general_harms",
	"category: general_harms",
	"cyber verification program",
	"claude.com/form/cyber-use-case",
	"violate our usage policy",
	"violates our usage policy",
	"violating our usage policy",
	"violate our acceptable use policy",
	"violates our acceptable use policy",
	"violate anthropic's usage policy",
	"violates anthropic's usage policy",
	"violating anthropic's usage policy",
	"violate anthropic's acceptable use policy",
	"violates anthropic's acceptable use policy",
	"anthropic.com/legal/aup",
	"blocked by content filtering policy",
	"blocked by our safety systems",
	"rejected by our safety systems",
	"flagged by our safety systems",
	"guardrail intervened",
	"blocked by guardrail",
	"can't help with this. start a new session to continue",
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
	if isNonContentPolicyUpstreamError(lowerMsg) {
		return false, "", ""
	}

	if bedrockFilter {
		return true, ContentModerationActionClaudeSafeguard + ":content_filter", msg
	}

	lowerCode := strings.ToLower(strings.TrimSpace(extractUpstreamErrorCode(payload)))
	lowerType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.type").String()))
	detailCat := strings.ToLower(strings.TrimSpace(firstNonEmpty(
		gjson.GetBytes(payload, "error.details.category").String(),
		gjson.GetBytes(payload, "error.category").String(),
		gjson.GetBytes(payload, "stop_details.category").String(),
	)))

	if cat := classifyClaudeSafeguardCodeOrCategory(detailCat); cat != "" {
		return true, cat, msg
	}
	if cat := classifyClaudeSafeguardCodeOrCategory(lowerCode); cat != "" {
		return true, cat, msg
	}

	switch {
	case lowerCode == "content_filter" || lowerCode == "contentfilter" || lowerCode == "guardrail_intervened" || strings.Contains(lowerCode, "content_filter"):
		return true, ContentModerationActionClaudeSafeguard + ":content_filter", msg
	case lowerCode == "content_policy_violation" ||
		lowerType == "content_policy_violation" ||
		(lowerType == "policy_error" && isPolicyErrorContentSafetyMessage(lowerMsg)) ||
		lowerCode == "safeguard" ||
		lowerCode == "safeguards" ||
		lowerCode == "refusal" ||
		lowerCode == "moderation_blocked" ||
		lowerCode == "invalid_prompt" ||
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

func classifyClaudeSafeguardCodeOrCategory(token string) string {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "cyber_policy", "cyber":
		return ContentModerationActionClaudeSafeguard + ":cyber"
	case "frontier_llm", "frontier-llm":
		return ContentModerationActionClaudeSafeguard + ":frontier_llm"
	case "reasoning_extraction":
		return ContentModerationActionClaudeSafeguard + ":reasoning_extraction"
	case "cryptanalysis":
		return ContentModerationActionClaudeSafeguard + ":cryptanalysis"
	case "bio", "bio_policy", "biological", "cbrn":
		return ContentModerationActionClaudeSafeguard + ":bio"
	case "general_harms":
		return ContentModerationActionClaudeSafeguard + ":general_harms"
	default:
		return ""
	}
}

func classifyClaudeSafeguardCategory(lowerMsg string) string {
	switch {
	case strings.Contains(lowerMsg, "frontier_llm") ||
		strings.Contains(lowerMsg, "frontier-llm") ||
		strings.Contains(lowerMsg, "frontier llm") ||
		strings.Contains(lowerMsg, "llm-related safeguards"):
		return ContentModerationActionClaudeSafeguard + ":frontier_llm"
	case strings.Contains(lowerMsg, "reasoning_extraction") ||
		strings.Contains(lowerMsg, "internal reasoning"):
		return ContentModerationActionClaudeSafeguard + ":reasoning_extraction"
	case strings.Contains(lowerMsg, "cryptanalysis"):
		return ContentModerationActionClaudeSafeguard + ":cryptanalysis"
	case strings.Contains(lowerMsg, "cyber"):
		return ContentModerationActionClaudeSafeguard + ":cyber"
	case strings.Contains(lowerMsg, "bio-related") ||
		strings.Contains(lowerMsg, "biological") ||
		strings.Contains(lowerMsg, "details: bio") ||
		strings.Contains(lowerMsg, "category: bio") ||
		strings.Contains(lowerMsg, "category=bio"):
		return ContentModerationActionClaudeSafeguard + ":bio"
	case strings.Contains(lowerMsg, "general_harms"):
		return ContentModerationActionClaudeSafeguard + ":general_harms"
	case strings.Contains(lowerMsg, "content filtering policy") ||
		strings.Contains(lowerMsg, "guardrail"):
		return ContentModerationActionClaudeSafeguard + ":content_filter"
	default:
		return ContentModerationActionClaudeSafeguard
	}
}

func isClaudeRefusalStopReason(stopReason string) bool {
	switch strings.ToLower(strings.TrimSpace(stopReason)) {
	case "refusal", "guardrail_intervened", "content_filtered":
		return true
	default:
		return false
	}
}

// DetectClaudeRefusalPayload inspects an Anthropic / Claude / Bedrock JSON
// response or SSE frame (message_delta / message_start / non-stream message)
// for stop_reason == "refusal" (or Bedrock guardrail_intervened / content_filtered)
// and extracts optional stop_details.category and stop_details.explanation.
func DetectClaudeRefusalPayload(payload []byte) (hit bool, category string, message string) {
	if len(payload) == 0 ||
		(!bytes.Contains(payload, claudeRefusalMarkerBytes) &&
			!bytes.Contains(payload, claudeGuardrailIntervenedMarkerBytes) &&
			!bytes.Contains(payload, claudeContentFilteredMarkerBytes)) {
		return false, "", ""
	}

	var (
		details    gjson.Result
		stopReason string
	)
	switch {
	case isClaudeRefusalStopReason(gjson.GetBytes(payload, "stop_reason").String()):
		stopReason = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "stop_reason").String()))
		details = gjson.GetBytes(payload, "stop_details")
	case isClaudeRefusalStopReason(gjson.GetBytes(payload, "delta.stop_reason").String()):
		stopReason = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "delta.stop_reason").String()))
		details = gjson.GetBytes(payload, "delta.stop_details")
	case isClaudeRefusalStopReason(gjson.GetBytes(payload, "message.stop_reason").String()):
		stopReason = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "message.stop_reason").String()))
		details = gjson.GetBytes(payload, "message.stop_details")
	default:
		return false, "", ""
	}

	rawCat := ""
	explanation := ""
	if details.Exists() && details.IsObject() {
		rawCat = strings.ToLower(strings.TrimSpace(details.Get("category").String()))
		explanation = strings.TrimSpace(details.Get("explanation").String())
	}
	if rawCat == "" && (stopReason == "guardrail_intervened" || stopReason == "content_filtered") {
		rawCat = "content_filter"
	}
	if rawCat != "" {
		category = trimRunes("refusal:"+rawCat, maxModerationCategoryRunes)
	} else {
		category = "refusal"
	}

	if explanation != "" {
		message = explanation
	} else if text := extractFirstClaudeTextBlock(payload); text != "" {
		message = text
	} else if rawCat != "" {
		message = "Model declined request (stop_reason=" + stopReason + ", category=" + rawCat + ")"
	} else {
		message = "Model declined request (stop_reason=" + stopReason + ")"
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
	return strings.TrimSpace(platform)
}

func claudeAccountPlatform(account *Account) string {
	if account != nil && strings.TrimSpace(account.Platform) != "" {
		return strings.TrimSpace(account.Platform)
	}
	return PlatformAnthropic
}

func isClaudeModelName(models ...string) bool {
	for _, m := range models {
		if strings.Contains(strings.ToLower(strings.TrimSpace(m)), "claude") {
			return true
		}
	}
	return false
}

func isClaudeFamilyTarget(account *Account, models ...string) bool {
	if account != nil && (account.Platform == PlatformAnthropic || account.IsBedrock()) {
		return true
	}
	return isClaudeModelName(models...)
}

func isUnambiguousClaudeSafeguardPayload(statusCode int, payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	if isBedrockContentFilterError(statusCode, payload) {
		return true
	}
	lowerMsg := strings.ToLower(strings.TrimSpace(extractUpstreamErrorMessage(payload)))
	if lowerMsg == "" {
		return false
	}
	for _, marker := range unambiguousClaudeSafeguardMessageMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true
		}
	}
	return false
}

func hasImageGenerationSafetyModel(models ...string) bool {
	for _, m := range models {
		if IsImageGenerationSafetyModel(m) {
			return true
		}
	}
	return false
}

func isClaudeSafeguardForAccount(account *Account, statusCode int, payload []byte, models ...string) bool {
	if hasImageGenerationSafetyModel(models...) {
		return false
	}
	if !isClaudeFamilyTarget(account, models...) && !isUnambiguousClaudeSafeguardPayload(statusCode, payload) {
		return false
	}
	hit, _, _ := DetectClaudeSafeguardError(statusCode, payload)
	return hit
}

// MarkClaudeSafeguardErrorForAccount applies full Claude Safeguard detection
// when the target account/model belongs to the Anthropic/Claude family, and
// restricts non-Claude OpenAI/compat accounts to unambiguous Anthropic/Bedrock
// safeguard signatures so ordinary OpenAI/CN content_filter or
// content_policy_violation errors stay on openai_safety (and image models fall
// through to log-only image_safety).
func MarkClaudeSafeguardErrorForAccount(c *gin.Context, account *Account, statusCode int, payload []byte, usage *ClaudeUsage, models ...string) bool {
	if hasImageGenerationSafetyModel(models...) {
		return false
	}
	if !isClaudeFamilyTarget(account, models...) && !isUnambiguousClaudeSafeguardPayload(statusCode, payload) {
		return false
	}
	platform := ""
	if account != nil {
		platform = strings.TrimSpace(account.Platform)
	}
	return MarkClaudeSafeguardError(c, platform, statusCode, payload, usage)
}

// MarkClaudeSafeguardErrorForModels scopes Claude Safeguard detection when only
// model names (without an Account pointer) are in scope.
func MarkClaudeSafeguardErrorForModels(c *gin.Context, platform string, statusCode int, payload []byte, usage *ClaudeUsage, models ...string) bool {
	if hasImageGenerationSafetyModel(models...) {
		return false
	}
	if !isClaudeModelName(models...) && !isUnambiguousClaudeSafeguardPayload(statusCode, payload) {
		return false
	}
	return MarkClaudeSafeguardError(c, platform, statusCode, payload, usage)
}

// MarkNativeAnthropicRefusalOrSafety classifies stop_reason=="refusal" on
// multi-provider Anthropic-protocol paths: Claude targets (or frames carrying
// Anthropic stop_details) use Claude Safeguard governance, while non-Claude
// models route through openai_safety (or log-only image_safety for image models).
func MarkNativeAnthropicRefusalOrSafety(c *gin.Context, platform string, payload []byte, usage *ClaudeUsage, models ...string) bool {
	hit, category, msg := DetectClaudeRefusalPayload(payload)
	if !hit {
		return false
	}
	if hasImageGenerationSafetyModel(models...) {
		MarkOpsOpenAISafety(c, OpenAISafetyMark{
			UpstreamStatus: http.StatusOK,
			ErrorType:      ContentModerationActionImageSafety,
			Code:           "refusal",
			Category:       ContentModerationActionImageSafety,
			Message:        sanitizeUpstreamErrorMessage(msg),
			Body:           sanitizeClaudeSafeguardBodyForMark(payload),
		})
		return true
	}
	hasClaudeStopDetails := gjson.GetBytes(payload, "stop_details").IsObject() ||
		gjson.GetBytes(payload, "delta.stop_details").IsObject() ||
		gjson.GetBytes(payload, "message.stop_details").IsObject()
	if isClaudeModelName(models...) || strings.EqualFold(strings.TrimSpace(platform), PlatformAnthropic) || hasClaudeStopDetails {
		return MarkClaudeRefusalPayload(c, platform, payload, usage)
	}
	MarkOpsOpenAISafety(c, OpenAISafetyMark{
		UpstreamStatus: http.StatusOK,
		ErrorType:      "refusal",
		Code:           "refusal",
		Category:       trimRunes(ContentModerationActionOpenAISafety+":"+category, maxModerationCategoryRunes),
		Message:        sanitizeUpstreamErrorMessage(msg),
		Body:           sanitizeClaudeSafeguardBodyForMark(payload),
	})
	return true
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
