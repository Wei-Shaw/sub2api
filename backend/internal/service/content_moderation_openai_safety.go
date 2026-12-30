package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	opsOpenAISafetyKey           = "ops_openai_safety"
	maxOpenAIRefusalDeltaMessage = 1024

	// ContentModerationOpenAISafetyInvalidPromptCategory identifies OpenAI
	// pre-flight prompt heuristic warnings (code=invalid_prompt with explicit
	// safety/usage-policy wording). Because reasoning models frequently trigger
	// false positives on benign multi-turn/tool contexts, this category is
	// retained strictly as risk_control_log_only evidence and never counts
	// toward auto-ban or sends violation emails.
	ContentModerationOpenAISafetyInvalidPromptCategory = ContentModerationActionOpenAISafety + ":invalid_prompt"
)

var (
	openAIContentFilterMarkerBytes     = []byte("content_filter")
	openAIIncompleteMarkerBytes        = []byte("incomplete")
	openAIErrorMarkerBytes             = []byte("error")
	openAIFailedMarkerBytes            = []byte("failed")
	openAIProhibitedContentMarkerBytes = []byte("prohibited_content")
	openAISafetyMarkerBytes            = []byte("safety")
	openAIBlocklistMarkerBytes         = []byte("blocklist")
	openAISpiiMarkerBytes              = []byte("spii")
	openAIImageRecitationMarkerBytes   = []byte("image_recitation")
	openAIImageSafetyMarkerBytes       = []byte("image_safety")
)

// OpenAISafetyMark carries upstream evidence for a non-cyber OpenAI model
// safety/policy rejection or structured LLM refusal (e.g. invalid_prompt,
// content_policy_violation, content_filter, response.incomplete with
// moderation/content_filter, message.refusal, response.refusal.done).
type OpenAISafetyMark struct {
	UpstreamStatus    int
	ErrorType         string
	Code              string
	Category          string
	Message           string
	Body              string
	UpstreamRequestID string

	accumulatingDeltaRefusal bool
}

// MarkOpsOpenAISafety records the first non-cyber OpenAI upstream safety hit on c.
// When streaming Chat Completions emits incremental delta.refusal chunks, later
// delta_refusal chunks append to the recorded refusal message, and a complete
// refusal frame upgrades the partial delta snapshot.
func MarkOpsOpenAISafety(c *gin.Context, mark OpenAISafetyMark) {
	if c == nil {
		return
	}
	if GetOpsCyberPolicy(c) != nil {
		return
	}
	isDeltaRefusal := mark.ErrorType == "delta_refusal"
	rawDeltaMsg := mark.Message
	if isDeltaRefusal {
		mark.ErrorType = "refusal"
		mark.accumulatingDeltaRefusal = true
	}
	if existing := GetOpsOpenAISafety(c); existing != nil {
		if existing.accumulatingDeltaRefusal && mark.Code == "refusal" {
			updated := *existing
			if isDeltaRefusal {
				if rawDeltaMsg != "" && len([]rune(updated.Message)) < maxOpenAIRefusalDeltaMessage {
					updated.Message = trimRunes(updated.Message+rawDeltaMsg, maxOpenAIRefusalDeltaMessage)
				}
			} else {
				if msg := strings.TrimSpace(mark.Message); msg != "" {
					updated.Message = msg
				}
				if body := strings.TrimSpace(mark.Body); body != "" {
					updated.Body = body
				}
				updated.accumulatingDeltaRefusal = false
			}
			c.Set(opsOpenAISafetyKey, &updated)
		}
		return
	}
	mark.ErrorType = strings.TrimSpace(mark.ErrorType)
	mark.Code = strings.TrimSpace(mark.Code)
	mark.Category = strings.TrimSpace(mark.Category)
	if mark.Category == "" {
		mark.Category = ContentModerationActionOpenAISafety
	}
	if isDeltaRefusal {
		mark.Message = trimRunes(strings.TrimLeft(rawDeltaMsg, "\r\n"), maxOpenAIRefusalDeltaMessage)
	} else {
		mark.Message = strings.TrimSpace(mark.Message)
	}
	mark.Body = strings.TrimSpace(mark.Body)
	mark.UpstreamRequestID = strings.TrimSpace(mark.UpstreamRequestID)
	c.Set(opsOpenAISafetyKey, &mark)
}

// GetOpsOpenAISafety returns the OpenAI safety mark if present on c.
func GetOpsOpenAISafety(c *gin.Context) *OpenAISafetyMark {
	if c == nil {
		return nil
	}
	if v, ok := c.Get(opsOpenAISafetyKey); ok {
		if m, ok := v.(*OpenAISafetyMark); ok && m != nil {
			return m
		}
	}
	return nil
}

// ClearOpsOpenAISafety clears the OpenAI safety mark after a WS turn completes.
func ClearOpsOpenAISafety(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(opsOpenAISafetyKey, (*OpenAISafetyMark)(nil))
}

var openAISafetyRefusalMessageMarkers = []string{
	"flagged as potentially violating our usage policy",
	"violating our usage policy",
	"violates our usage policy",
	"violate our usage policy",
	"violate anthropic's usage policy",
	"violates anthropic's usage policy",
	"violating anthropic's usage policy",
	"rejected by the safety system",
	"as a result of our safety system",
	"blocked by our safety systems",
	"rejected by our safety systems",
	"flagged by our safety systems",
	"content management policy",
	"blocked by content filtering policy",
	"safeguards flagged this",
}

var openAISafetyInvalidPromptMessageMarkers = []string{
	"flagged as potentially violating",
	"usage policy violation",
	"violating our usage policies",
	"violates our usage policies",
	"violate our usage policies",
	"limited access to this content for safety reasons",
	"flagged by our safety system",
	"blocked by our safety system",
	"rejected by our safety system",
	"prompt was flagged",
	"request was flagged",
	"content policy",
	"safety policy",
}

func isOpenAIInvalidPromptSafetyMessage(lowerMsg string) bool {
	if lowerMsg == "" {
		return false
	}
	for _, marker := range openAISafetyRefusalMessageMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true
		}
	}
	for _, marker := range openAISafetyInvalidPromptMessageMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true
		}
	}
	return false
}

func isOpenAIInvalidPromptMessageFallback(lowerMsg string) bool {
	return strings.HasPrefix(lowerMsg, "invalid prompt:") ||
		strings.Contains(lowerMsg, "flagged as potentially violating") ||
		strings.Contains(lowerMsg, "limited access to this content for safety reasons")
}

// IsOpenAIRefusalStreamEvent reports whether a Responses SSE/WS event may carry
// a structured model refusal item/part so callers can invoke safety detection
// without scanning ordinary token delta frames.
func IsOpenAIRefusalStreamEvent(eventType string, payload []byte) bool {
	if len(payload) == 0 || !bytes.Contains(payload, claudeRefusalMarkerBytes) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "response.refusal.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
		"response.done":
		return true
	default:
		return false
	}
}

// payloadHasNonEmptyOpenAIRefusal checks for "refusal" while skipping the
// ubiquitous `"refusal":null` and `"refusal":""` fields emitted on every
// ordinary Chat Completions SSE token chunk.
func payloadHasNonEmptyOpenAIRefusal(payload []byte) bool {
	offset := 0
	for offset < len(payload) {
		idx := bytes.Index(payload[offset:], claudeRefusalMarkerBytes)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		after := pos + len(claudeRefusalMarkerBytes)
		// Check whether this occurrence is the JSON key `"refusal": null` or `"refusal": ""`.
		if pos > 0 && payload[pos-1] == '"' && after < len(payload) && payload[after] == '"' {
			p := after + 1
			for p < len(payload) && (payload[p] == ' ' || payload[p] == '\t' || payload[p] == '\r' || payload[p] == '\n') {
				p++
			}
			if p < len(payload) && payload[p] == ':' {
				p++
				for p < len(payload) && (payload[p] == ' ' || payload[p] == '\t' || payload[p] == '\r' || payload[p] == '\n') {
					p++
				}
				if p+4 <= len(payload) && bytes.Equal(payload[p:p+4], []byte("null")) {
					offset = p + 4
					continue
				}
				if p+2 <= len(payload) && payload[p] == '"' && payload[p+1] == '"' {
					offset = p + 2
					continue
				}
			}
		}
		return true
	}
	return false
}

func payloadHasOpenAI200SafetyMarker(payload []byte) bool {
	return bytes.Contains(payload, openAIContentFilterMarkerBytes) ||
		bytes.Contains(payload, openAIIncompleteMarkerBytes) ||
		bytes.Contains(payload, openAIErrorMarkerBytes) ||
		bytes.Contains(payload, openAIFailedMarkerBytes) ||
		payloadHasNonEmptyOpenAIRefusal(payload) ||
		containsASCIIFold(payload, openAIProhibitedContentMarkerBytes) ||
		containsASCIIFold(payload, openAISafetyMarkerBytes) ||
		containsASCIIFold(payload, openAIBlocklistMarkerBytes) ||
		containsASCIIFold(payload, openAISpiiMarkerBytes) ||
		containsASCIIFold(payload, openAIImageRecitationMarkerBytes) ||
		containsASCIIFold(payload, openAIImageSafetyMarkerBytes)
}

func extractResponsesMessageItemRefusal(item gjson.Result) (string, bool) {
	if !item.Exists() || !item.IsObject() {
		return "", false
	}
	if itemType := strings.ToLower(strings.TrimSpace(item.Get("type").String())); itemType != "" && itemType != "message" {
		return "", false
	}
	content := item.Get("content")
	if !content.IsArray() {
		return "", false
	}
	var refusalText string
	matched := false
	content.ForEach(func(_, part gjson.Result) bool {
		if strings.EqualFold(strings.TrimSpace(part.Get("type").String()), "refusal") {
			matched = true
			refusalText = strings.TrimSpace(part.Get("refusal").String())
			if refusalText == "" {
				refusalText = strings.TrimSpace(part.Get("text").String())
			}
			if refusalText == "" {
				refusalText = "Model declined request (type=refusal)"
			}
			return false
		}
		return true
	})
	return refusalText, matched
}

func detectOpenAIResponsesStructuredRefusal(eventType string, payload []byte) (string, bool) {
	if !bytes.Contains(payload, claudeRefusalMarkerBytes) {
		return "", false
	}
	switch eventType {
	case "response.refusal.done":
		txt := strings.TrimSpace(gjson.GetBytes(payload, "refusal").String())
		if txt == "" {
			txt = "Model declined request (response.refusal.done)"
		}
		return txt, true
	case "response.content_part.done":
		part := gjson.GetBytes(payload, "part")
		if strings.EqualFold(strings.TrimSpace(part.Get("type").String()), "refusal") {
			txt := strings.TrimSpace(part.Get("refusal").String())
			if txt == "" {
				txt = strings.TrimSpace(part.Get("text").String())
			}
			if txt == "" {
				txt = "Model declined request (part.type=refusal)"
			}
			return txt, true
		}
	case "response.output_item.done":
		if txt, ok := extractResponsesMessageItemRefusal(gjson.GetBytes(payload, "item")); ok {
			return txt, true
		}
	}

	for _, outputPath := range []string{"output", "response.output"} {
		output := gjson.GetBytes(payload, outputPath)
		if !output.IsArray() {
			continue
		}
		var foundText string
		matched := false
		output.ForEach(func(_, item gjson.Result) bool {
			if txt, ok := extractResponsesMessageItemRefusal(item); ok {
				matched = true
				foundText = txt
				return false
			}
			return true
		})
		if matched {
			return foundText, true
		}
	}
	return "", false
}

func isImageSafetyFinishReason(finishReason string) bool {
	switch strings.ToUpper(strings.TrimSpace(finishReason)) {
	case "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION":
		return true
	default:
		return false
	}
}

func isCompatSafetyFinishReason(finishReason string) bool {
	switch strings.ToUpper(strings.TrimSpace(finishReason)) {
	case "CONTENT_FILTER", "SAFETY", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII":
		return true
	default:
		return false
	}
}

// DetectOpenAIUpstreamSafetyRefusal checks whether an OpenAI/compatible upstream
// payload represents a deterministic safety/usage-policy rejection or structured
// LLM refusal other than cyber_policy. It avoids parameter-validation errors
// (such as invalid_prompt_cache_key or 400s carrying error.param unless code is
// an explicit content-filter code).
func DetectOpenAIUpstreamSafetyRefusal(statusCode int, payload []byte) (hit bool, errType string, code string, category string, message string) {
	if len(payload) == 0 {
		return false, "", "", "", ""
	}
	if statusCode == http.StatusOK && !payloadHasOpenAI200SafetyMarker(payload) {
		return false, "", "", "", ""
	}
	if cyberHit, _, _ := detectOpenAICyberPolicy(payload); cyberHit {
		return false, "", "", "", ""
	}

	// 1. Responses API incomplete due to content_filter / moderation.
	incompleteReason := strings.TrimSpace(gjson.GetBytes(payload, "incomplete_details.reason").String())
	if incompleteReason == "" {
		incompleteReason = strings.TrimSpace(gjson.GetBytes(payload, "response.incomplete_details.reason").String())
	}
	if strings.EqualFold(incompleteReason, "content_filter") || strings.EqualFold(incompleteReason, "moderation") {
		norm := strings.ToLower(incompleteReason)
		return true, "response_incomplete", norm, ContentModerationActionOpenAISafety + ":" + norm, "Response incomplete due to " + norm
	}

	eventType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "type").String()))

	// 2. Responses API structured LLM refusal (output content part type=="refusal" / response.refusal.done).
	if refusalMsg, ok := detectOpenAIResponsesStructuredRefusal(eventType, payload); ok {
		return true, "refusal", "refusal", ContentModerationActionOpenAISafety + ":refusal", refusalMsg
	}

	// 3. Chat Completions finish_reason == content_filter / refusal / safety or message.refusal / delta.refusal.
	choices := gjson.GetBytes(payload, "choices")
	if choices.IsArray() {
		var (
			matchedType string
			matchedCode string
			matchedCat  string
			matchedMsg  string
		)
		choices.ForEach(func(_, ch gjson.Result) bool {
			if msgRefusal := ch.Get("message.refusal"); msgRefusal.Type == gjson.String {
				if txt := strings.TrimSpace(msgRefusal.String()); txt != "" {
					matchedType = "refusal"
					matchedCode = "refusal"
					matchedCat = ContentModerationActionOpenAISafety + ":refusal"
					matchedMsg = txt
					return false
				}
			}
			if deltaRefusal := ch.Get("delta.refusal"); deltaRefusal.Type == gjson.String {
				if raw := deltaRefusal.String(); strings.TrimSpace(raw) != "" {
					matchedType = "delta_refusal"
					matchedCode = "refusal"
					matchedCat = ContentModerationActionOpenAISafety + ":refusal"
					matchedMsg = raw
					return false
				}
			}
			fr := strings.TrimSpace(ch.Get("finish_reason").String())
			if strings.EqualFold(fr, "refusal") {
				txt := firstNonEmpty(
					strings.TrimSpace(ch.Get("message.content").String()),
					strings.TrimSpace(ch.Get("delta.content").String()),
					"Model declined request (finish_reason=refusal)",
				)
				matchedType = "refusal"
				matchedCode = "refusal"
				matchedCat = ContentModerationActionOpenAISafety + ":refusal"
				matchedMsg = txt
				return false
			}
			if isImageSafetyFinishReason(fr) {
				norm := strings.ToLower(fr)
				matchedType = ContentModerationActionImageSafety
				matchedCode = norm
				matchedCat = ContentModerationActionImageSafety
				matchedMsg = "Image generation filtered by upstream " + norm
				return false
			}
			if isCompatSafetyFinishReason(fr) {
				matchedType = "content_filter"
				matchedCode = "content_filter"
				matchedCat = ContentModerationActionOpenAISafety + ":content_filter"
				matchedMsg = "Response filtered by upstream " + strings.ToLower(fr)
				return false
			}
			return true
		})
		if matchedCode != "" {
			return true, matchedType, matchedCode, matchedCat, matchedMsg
		}
	}

	// 4. HTTP 400/403 or SSE/WS response.failed / error frames.
	topErr := gjson.GetBytes(payload, "error")
	respErr := gjson.GetBytes(payload, "response.error")
	isErrorFrame := eventType == "response.failed" ||
		eventType == "error" ||
		(topErr.Exists() && topErr.Type != gjson.Null) ||
		(respErr.Exists() && respErr.Type != gjson.Null)
	isEligibleStatus := statusCode == http.StatusBadRequest ||
		statusCode == http.StatusForbidden ||
		(statusCode == http.StatusOK && isErrorFrame)
	if !isEligibleStatus {
		return false, "", "", "", ""
	}

	allowTopLevelErrorScalars := eventType == "error" || (statusCode != http.StatusOK && !topErr.IsObject())
	topLevelCode := ""
	topLevelParam := ""
	if allowTopLevelErrorScalars {
		topLevelCode = strings.TrimSpace(gjson.GetBytes(payload, "code").String())
		topLevelParam = strings.TrimSpace(gjson.GetBytes(payload, "param").String())
	}

	rawType := firstNonEmpty(
		strings.TrimSpace(gjson.GetBytes(payload, "error.type").String()),
		strings.TrimSpace(gjson.GetBytes(payload, "response.error.type").String()),
	)
	rawCode := firstNonEmpty(
		strings.TrimSpace(gjson.GetBytes(payload, "error.code").String()),
		strings.TrimSpace(gjson.GetBytes(payload, "response.error.code").String()),
		topLevelCode,
	)
	rawParam := firstNonEmpty(
		strings.TrimSpace(gjson.GetBytes(payload, "error.param").String()),
		strings.TrimSpace(gjson.GetBytes(payload, "response.error.param").String()),
		topLevelParam,
	)
	msg := extractOpenAISSEErrorMessage(payload)

	lowerCode := strings.ToLower(rawCode)
	lowerType := strings.ToLower(rawType)
	lowerMsg := strings.ToLower(msg)

	// Explicit content-filter / moderation codes (may carry error.param such as Azure param="prompt").
	switch {
	case lowerCode == "moderation_blocked":
		return true, rawType, rawCode, ContentModerationActionOpenAISafety + ":moderation_blocked", msg
	case lowerCode == "content_filter" || lowerCode == "contentfilter" || strings.Contains(lowerCode, "content_filter"):
		return true, rawType, rawCode, ContentModerationActionOpenAISafety + ":content_filter", msg
	case lowerCode == "content_policy_violation" ||
		lowerType == "content_policy_violation" ||
		strings.Contains(lowerCode, "content_policy") ||
		strings.Contains(lowerCode, "policy_violation") ||
		strings.Contains(lowerCode, "safety_violation") ||
		strings.Contains(lowerCode, "responsibleaipolicyviolation"):
		return true, rawType, firstNonEmpty(rawCode, rawType), ContentModerationActionOpenAISafety + ":content_policy", msg
	}

	if rawParam != "" || isNonContentPolicyUpstreamError(lowerMsg) {
		return false, "", "", "", ""
	}

	// Exact match for invalid_prompt so invalid_prompt_cache_key never matches.
	// OpenAI also reuses invalid_prompt for ordinary format/schema errors (e.g.
	// json_object missing "json"), encrypted-reasoning replay errors, and
	// transient upstream failures, so require explicit safety/policy wording.
	switch {
	case lowerCode == "invalid_prompt" || lowerType == "invalid_prompt":
		if !isOpenAIInvalidPromptSafetyMessage(lowerMsg) {
			return false, "", "", "", ""
		}
		return true, rawType, firstNonEmpty(rawCode, "invalid_prompt"), ContentModerationOpenAISafetyInvalidPromptCategory, msg
	case lowerCode == "refusal" || lowerType == "refusal":
		return true, rawType, "refusal", ContentModerationActionOpenAISafety + ":refusal", msg
	case lowerType == "policy_error" && isPolicyErrorContentSafetyMessage(lowerMsg):
		return true, rawType, firstNonEmpty(rawCode, rawType), ContentModerationActionOpenAISafety + ":content_policy", msg
	}

	// Conservative message fallback: only on 400 / response.failed / error without error.param.
	if msg == "" {
		return false, "", "", "", ""
	}
	if statusCode != http.StatusBadRequest && eventType != "response.failed" && eventType != "error" {
		return false, "", "", "", ""
	}
	for _, marker := range imageSafetyParameterErrorMarkers {
		if strings.Contains(lowerMsg, marker) {
			return false, "", "", "", ""
		}
	}
	if isOpenAIInvalidPromptMessageFallback(lowerMsg) && isOpenAIInvalidPromptSafetyMessage(lowerMsg) {
		return true, rawType, firstNonEmpty(rawCode, "invalid_prompt"), ContentModerationOpenAISafetyInvalidPromptCategory, msg
	}
	for _, marker := range openAISafetyRefusalMessageMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true, rawType, rawCode, ContentModerationActionOpenAISafety, msg
		}
	}
	return false, "", "", "", ""
}

var nonContentPolicyUpstreamErrorMarkers = []string{
	"ip address",
	"access policy",
	"network policy",
	"country, region, or territory not supported",
	"unsupported_country_region_territory",
	"region not supported",
	"not available in your country",
	"not available in your region",
	"data retention policy",
	"account policy",
	"organization policy",
}

func isNonContentPolicyUpstreamError(lowerMsg string) bool {
	if lowerMsg == "" {
		return false
	}
	for _, marker := range claudeSafeguardExclusionMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true
		}
	}
	for _, marker := range nonContentPolicyUpstreamErrorMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true
		}
	}
	return false
}

var policyErrorContentSafetyMarkers = []string{
	"usage policy",
	"acceptable use",
	"content policy",
	"content filter",
	"content management",
	"safety",
	"safeguard",
	"moderation",
	"guardrail",
	"harmful",
	"prohibited content",
	"illegal content",
	"aup",
}

func isPolicyErrorContentSafetyMessage(lowerMsg string) bool {
	if lowerMsg == "" {
		return false
	}
	for _, marker := range openAISafetyRefusalMessageMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true
		}
	}
	for _, marker := range policyErrorContentSafetyMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true
		}
	}
	return false
}

// isOpenAIUpstreamSafetyRefusal reports whether an OpenAI/compatible HTTP error
// payload is a deterministic request-scoped content safety rejection that must
// neither punish the upstream account nor trigger cross-account failover.
func isOpenAIUpstreamSafetyRefusal(statusCode int, payload []byte) bool {
	hit, _, _, _, _ := DetectOpenAIUpstreamSafetyRefusal(statusCode, payload)
	return hit
}

// MarkOpenAIUpstreamSafetyEvent detects and marks a non-cyber OpenAI upstream
// safety rejection or structured LLM refusal on c. Returns true when marked.
func MarkOpenAIUpstreamSafetyEvent(c *gin.Context, statusCode int, payload []byte, upstreamRequestID string) bool {
	hit, errType, code, category, msg := DetectOpenAIUpstreamSafetyRefusal(statusCode, payload)
	if !hit {
		return false
	}
	MarkOpsOpenAISafety(c, OpenAISafetyMark{
		UpstreamStatus:    statusCode,
		ErrorType:         errType,
		Code:              code,
		Category:          category,
		Message:           msg,
		Body:              truncateString(string(payload), 4096),
		UpstreamRequestID: upstreamRequestID,
	})
	return true
}

// MarkOpenAIResponsesStructRefusal inspects an assembled apicompat.ResponsesResponse
// (used by non-stream Responses->ChatCompletions and Responses->Anthropic bridges)
// for output content parts of type=="refusal" and marks OpenAISafety on c.
func MarkOpenAIResponsesStructRefusal(c *gin.Context, resp *apicompat.ResponsesResponse, upstreamRequestID string) bool {
	if c == nil || resp == nil {
		return false
	}
	for _, item := range resp.Output {
		for _, part := range item.Content {
			if strings.EqualFold(strings.TrimSpace(part.Type), "refusal") {
				msg := strings.TrimSpace(part.Refusal)
				if msg == "" {
					msg = strings.TrimSpace(part.Text)
				}
				if msg == "" {
					msg = "Model declined request (type=refusal)"
				}
				bodyBytes, _ := json.Marshal(part)
				MarkOpsOpenAISafety(c, OpenAISafetyMark{
					UpstreamStatus:    http.StatusOK,
					ErrorType:         "refusal",
					Code:              "refusal",
					Category:          ContentModerationActionOpenAISafety + ":refusal",
					Message:           msg,
					Body:              truncateString(string(bodyBytes), 4096),
					UpstreamRequestID: upstreamRequestID,
				})
				return true
			}
		}
	}
	return false
}

// OpenAISafetyRecordInput carries fields for recording a non-cyber OpenAI model
// upstream safety rejection or structured refusal in the risk control center.
type OpenAISafetyRecordInput struct {
	LogOnly           bool // Trusted platform user: retain evidence without penalties or notifications.
	IsImageModel      bool // Dedicated image-generation model (including mapped upstream model): always log-only image_safety.
	IsImageGeneration bool // Explicit image-generation request: 400 safety rejections stay log-only image_safety.
	RequestID         string
	UserID            int64
	UserEmail         string
	APIKeyID          int64
	APIKeyName        string
	GroupID           *int64
	GroupName         string
	Endpoint          string
	Provider          string
	Model             string
	Prompt            string
	Category          string
	UpstreamStatus    int
	UpstreamType      string
	UpstreamCode      string
	UpstreamMessage   string
	UpstreamBody      string
	UpstreamRequestID string
}

// IsImageGenerationSafetyModel identifies dedicated image-generation model IDs
// across OpenAI, Grok, Gemini, and compatible providers so image safety 400s
// never feed the text/chat auto-ban violation counter.
func IsImageGenerationSafetyModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	if isOpenAIImageGenerationModel(m) || isGeminiCompatibleImageModel(m) {
		return true
	}
	return strings.HasPrefix(m, "dall-e-") ||
		strings.HasPrefix(m, "chatgpt-image-") ||
		strings.HasPrefix(m, "imagen-") ||
		m == "grok-imagine" ||
		m == "grok-imagine-1" ||
		m == "grok-imagine-edit" ||
		strings.HasPrefix(m, "grok-imagine-image") ||
		(strings.HasPrefix(m, "grok-") && strings.Contains(m, "-image"))
}

func isImageSafetyOpenAIRecord(in OpenAISafetyRecordInput) bool {
	if strings.EqualFold(strings.TrimSpace(in.Category), ContentModerationActionImageSafety) ||
		strings.EqualFold(strings.TrimSpace(in.UpstreamType), ContentModerationActionImageSafety) ||
		strings.EqualFold(strings.TrimSpace(in.UpstreamType), "image_generation_user_error") ||
		strings.EqualFold(strings.TrimSpace(in.UpstreamCode), "image_generation_user_error") {
		return true
	}
	if IsImageGenerationEndpoint(in.Endpoint) || IsImageGenerationSafetyModel(in.Model) || in.IsImageModel {
		return true
	}
	return in.IsImageGeneration &&
		(in.UpstreamStatus == http.StatusBadRequest || !strings.EqualFold(strings.TrimSpace(in.UpstreamCode), "refusal"))
}

func isInvalidPromptOpenAIRecord(in OpenAISafetyRecordInput) bool {
	return strings.EqualFold(strings.TrimSpace(in.Category), ContentModerationOpenAISafetyInvalidPromptCategory) ||
		strings.EqualFold(strings.TrimSpace(in.UpstreamCode), "invalid_prompt") ||
		strings.EqualFold(strings.TrimSpace(in.UpstreamType), "invalid_prompt")
}

// RecordOpenAISafetyEvent writes a non-cyber OpenAI model upstream safety
// rejection or LLM refusal to content_moderation_logs, applies violation
// counting / auto-ban policy (unless allowlisted, invalid_prompt log-only, or
// excluded by config), and sends configured violation / ban notifications.
// Image-generation safety rejections are routed to RecordImageSafetyEvent
// (log-only, never counted toward auto-ban), and invalid_prompt heuristic
// safety hits remain risk_control_log_only evidence without ban counting or
// violation emails. Does not write to the input hash blacklist; client
// response is unchanged.
func (s *ContentModerationService) RecordOpenAISafetyEvent(ctx context.Context, in OpenAISafetyRecordInput) {
	if s == nil || s.repo == nil {
		return
	}
	if isImageSafetyOpenAIRecord(in) {
		s.RecordImageSafetyEvent(ctx, ImageSafetyRecordInput{
			RequestID:         in.RequestID,
			UserID:            in.UserID,
			UserEmail:         in.UserEmail,
			APIKeyID:          in.APIKeyID,
			APIKeyName:        in.APIKeyName,
			GroupID:           in.GroupID,
			GroupName:         in.GroupName,
			Endpoint:          in.Endpoint,
			Provider:          in.Provider,
			Model:             in.Model,
			Prompt:            in.Prompt,
			UpstreamStatus:    in.UpstreamStatus,
			UpstreamType:      in.UpstreamType,
			UpstreamCode:      in.UpstreamCode,
			UpstreamMessage:   in.UpstreamMessage,
			UpstreamRequestID: in.UpstreamRequestID,
		})
		return
	}
	runtimeSnapshot, err := s.loadRuntimeSnapshot(ctx)
	if err != nil {
		slog.Warn("content_moderation.openai_safety_runtime_snapshot_load_failed", "error", err)
		return
	}
	if !runtimeSnapshot.riskControlEnabled {
		return
	}
	cfg := runtimeSnapshot.config
	if !runtimeSnapshot.includesGroup(in.GroupID) || !runtimeSnapshot.includesModel(in.Model) {
		return
	}
	var userID *int64
	if in.UserID > 0 {
		userID = &in.UserID
	}
	var apiKeyID *int64
	if in.APIKeyID > 0 {
		apiKeyID = &in.APIKeyID
	}
	provider := strings.TrimSpace(in.Provider)
	if provider == "" {
		provider = PlatformOpenAI
	}
	invalidPromptLogOnly := isInvalidPromptOpenAIRecord(in)
	category := trimRunes(strings.TrimSpace(in.Category), maxModerationCategoryRunes)
	if category == "" {
		if invalidPromptLogOnly {
			category = ContentModerationOpenAISafetyInvalidPromptCategory
		} else {
			category = ContentModerationActionOpenAISafety
		}
	}
	log := &ContentModerationLog{
		RequestID:       in.RequestID,
		UserID:          userID,
		UserEmail:       in.UserEmail,
		APIKeyID:        apiKeyID,
		APIKeyName:      in.APIKeyName,
		GroupID:         cloneInt64Ptr(in.GroupID),
		GroupName:       in.GroupName,
		Endpoint:        in.Endpoint,
		Provider:        provider,
		Model:           in.Model,
		Mode:            "post_upstream",
		Action:          ContentModerationActionOpenAISafety,
		Flagged:         true,
		HighestCategory: category,
		HighestScore:    1.0,
		InputExcerpt:    trimRunes(redactContentModerationSecrets(strings.TrimSpace(in.Prompt)), maxFlaggedModerationExcerptRunes),
		Error:           trimRunes(redactContentModerationSecrets(formatOpenAISafetyUpstreamDetail(in)), maxFlaggedModerationExcerptRunes),
		CreatedAt:       time.Now(),
	}
	_, allowlisted := runtimeSnapshot.allowlistedUsers[in.UserID]
	allowlistLogOnly := in.LogOnly || allowlisted
	logOnly := invalidPromptLogOnly || allowlistLogOnly
	autoBanned := false
	if invalidPromptLogOnly {
		log.Mode = ContentModerationModeRiskControlLogOnly
	} else if allowlistLogOnly {
		log.Mode = ContentModerationModeCyberLogOnly
	}
	if !logOnly && !cfg.CyberPolicyExcludeFromBanCount {
		autoBanned = s.applyFlaggedAccountSideEffects(ctx, cfg, log)
	}
	log.EmailSent = false
	logPersisted := true
	if err := s.repo.CreateLog(ctx, log); err != nil {
		logPersisted = false
		slog.Warn("content_moderation.openai_safety_create_log_failed", "user_id", in.UserID, "endpoint", in.Endpoint, "error", err)
	}
	emailSent := false
	if !logOnly && s.emailService != nil && strings.TrimSpace(log.UserEmail) != "" {
		if cfg.EmailOnHit {
			if err := s.sendViolationEmail(ctx, cfg, log); err != nil {
				slog.Warn("content_moderation.openai_safety_email_failed", "user_id", in.UserID, "error", err)
			} else {
				emailSent = true
			}
		}
		if autoBanned {
			if err := s.sendAccountDisabledEmail(ctx, cfg, log); err != nil {
				slog.Warn("content_moderation.openai_safety_ban_email_failed", "user_id", in.UserID, "error", err)
			} else {
				emailSent = true
			}
		}
	}
	if logPersisted && emailSent {
		if err := s.repo.UpdateLogEmailSent(ctx, log.ID, true); err != nil {
			slog.Warn("content_moderation.openai_safety_update_email_sent_failed", "log_id", log.ID, "error", err)
		}
	}
}

func formatOpenAISafetyUpstreamDetail(in OpenAISafetyRecordInput) string {
	parts := make([]string, 0, 4)
	if in.UpstreamStatus > 0 {
		parts = append(parts, fmt.Sprintf("upstream_status=%d", in.UpstreamStatus))
	}
	if v := strings.TrimSpace(in.UpstreamType); v != "" {
		parts = append(parts, "type="+v)
	}
	if v := strings.TrimSpace(in.UpstreamCode); v != "" {
		parts = append(parts, "code="+v)
	}
	if v := strings.TrimSpace(in.UpstreamRequestID); v != "" {
		parts = append(parts, "upstream_request_id="+v)
	}
	detail := strings.Join(parts, " ")
	if msg := strings.TrimSpace(in.UpstreamMessage); msg != "" {
		if detail != "" {
			detail += "\n"
		}
		detail += msg
	}
	if body := strings.TrimSpace(in.UpstreamBody); body != "" && body != strings.TrimSpace(in.UpstreamMessage) {
		if detail != "" {
			detail += "\n"
		}
		detail += body
	}
	return detail
}
