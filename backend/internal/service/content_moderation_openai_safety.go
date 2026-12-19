package service

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const opsOpenAISafetyKey = "ops_openai_safety"

var (
	openAIContentFilterMarkerBytes = []byte("content_filter")
	openAIIncompleteMarkerBytes    = []byte("incomplete")
	openAIErrorMarkerBytes         = []byte("error")
	openAIFailedMarkerBytes        = []byte("failed")
)

// OpenAISafetyMark carries upstream evidence for a non-cyber OpenAI model
// safety/policy rejection (e.g. invalid_prompt, content_policy_violation,
// content_filter, response.incomplete with moderation/content_filter).
type OpenAISafetyMark struct {
	UpstreamStatus    int
	ErrorType         string
	Code              string
	Category          string
	Message           string
	Body              string
	UpstreamRequestID string
}

// MarkOpsOpenAISafety records the first non-cyber OpenAI upstream safety hit on c.
func MarkOpsOpenAISafety(c *gin.Context, mark OpenAISafetyMark) {
	if c == nil {
		return
	}
	if GetOpsOpenAISafety(c) != nil || GetOpsCyberPolicy(c) != nil {
		return
	}
	mark.ErrorType = strings.TrimSpace(mark.ErrorType)
	mark.Code = strings.TrimSpace(mark.Code)
	mark.Category = strings.TrimSpace(mark.Category)
	if mark.Category == "" {
		mark.Category = ContentModerationActionOpenAISafety
	}
	mark.Message = strings.TrimSpace(mark.Message)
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
	"rejected by the safety system",
	"as a result of our safety system",
	"content management policy",
}

// DetectOpenAIUpstreamSafetyRefusal checks whether an OpenAI/compatible upstream
// payload represents a deterministic safety/usage-policy rejection other than
// cyber_policy. It avoids parameter-validation errors (such as
// invalid_prompt_cache_key or 400s carrying error.param unless code is an
// explicit content-filter code).
func DetectOpenAIUpstreamSafetyRefusal(statusCode int, payload []byte) (hit bool, errType string, code string, category string, message string) {
	if len(payload) == 0 {
		return false, "", "", "", ""
	}
	if statusCode == http.StatusOK &&
		!bytes.Contains(payload, openAIContentFilterMarkerBytes) &&
		!bytes.Contains(payload, openAIIncompleteMarkerBytes) &&
		!bytes.Contains(payload, openAIErrorMarkerBytes) &&
		!bytes.Contains(payload, openAIFailedMarkerBytes) {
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

	// 2. Chat Completions finish_reason == "content_filter".
	if bytes.Contains(payload, openAIContentFilterMarkerBytes) {
		choices := gjson.GetBytes(payload, "choices")
		if choices.IsArray() {
			matchedFilter := false
			choices.ForEach(func(_, ch gjson.Result) bool {
				if strings.EqualFold(strings.TrimSpace(ch.Get("finish_reason").String()), "content_filter") {
					matchedFilter = true
					return false
				}
				return true
			})
			if matchedFilter {
				return true, "content_filter", "content_filter", ContentModerationActionOpenAISafety + ":content_filter", "Response filtered by upstream content_filter"
			}
		}
	}

	// 3. HTTP 400/403 or SSE/WS response.failed / error frames.
	eventType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "type").String()))
	isErrorFrame := eventType == "response.failed" || eventType == "error" || gjson.GetBytes(payload, "error").Exists()
	isEligibleStatus := statusCode == http.StatusBadRequest ||
		statusCode == http.StatusForbidden ||
		(statusCode == http.StatusOK && isErrorFrame)
	if !isEligibleStatus {
		return false, "", "", "", ""
	}

	rawType := firstNonEmpty(
		strings.TrimSpace(gjson.GetBytes(payload, "error.type").String()),
		strings.TrimSpace(gjson.GetBytes(payload, "response.error.type").String()),
	)
	rawCode := firstNonEmpty(
		strings.TrimSpace(gjson.GetBytes(payload, "error.code").String()),
		strings.TrimSpace(gjson.GetBytes(payload, "response.error.code").String()),
	)
	rawParam := firstNonEmpty(
		strings.TrimSpace(gjson.GetBytes(payload, "error.param").String()),
		strings.TrimSpace(gjson.GetBytes(payload, "response.error.param").String()),
	)
	msg := extractOpenAISSEErrorMessage(payload)

	lowerCode := strings.ToLower(rawCode)
	lowerType := strings.ToLower(rawType)

	// Exact match for invalid_prompt so invalid_prompt_cache_key never matches.
	switch {
	case lowerCode == "invalid_prompt" || lowerType == "invalid_prompt":
		return true, rawType, firstNonEmpty(rawCode, "invalid_prompt"), ContentModerationActionOpenAISafety + ":invalid_prompt", msg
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

	// Conservative message fallback: only on 400 / response.failed without error.param.
	if rawParam != "" || msg == "" {
		return false, "", "", "", ""
	}
	if statusCode != http.StatusBadRequest && eventType != "response.failed" {
		return false, "", "", "", ""
	}
	lowerMsg := strings.ToLower(msg)
	for _, marker := range imageSafetyParameterErrorMarkers {
		if strings.Contains(lowerMsg, marker) {
			return false, "", "", "", ""
		}
	}
	for _, marker := range openAISafetyRefusalMessageMarkers {
		if strings.Contains(lowerMsg, marker) {
			return true, rawType, rawCode, ContentModerationActionOpenAISafety, msg
		}
	}
	return false, "", "", "", ""
}

// MarkOpenAIUpstreamSafetyEvent detects and marks a non-cyber OpenAI upstream
// safety rejection on c. Returns true when marked.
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

// OpenAISafetyRecordInput carries fields for recording a non-cyber OpenAI model
// upstream safety rejection in the risk control center (log-only evidence).
type OpenAISafetyRecordInput struct {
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

// RecordOpenAISafetyEvent writes a non-cyber OpenAI model upstream safety
// rejection to content_moderation_logs as risk_control_log_only evidence
// (parity with RecordImageSafetyEvent: no hash blacklist, no auto-ban count,
// no email, client response unchanged).
func (s *ContentModerationService) RecordOpenAISafetyEvent(ctx context.Context, in OpenAISafetyRecordInput) {
	if s == nil || s.repo == nil {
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
	category := trimRunes(strings.TrimSpace(in.Category), maxModerationCategoryRunes)
	if category == "" {
		category = ContentModerationActionOpenAISafety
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
		Mode:            ContentModerationModeRiskControlLogOnly,
		Action:          ContentModerationActionOpenAISafety,
		Flagged:         true,
		HighestCategory: category,
		HighestScore:    1.0,
		InputExcerpt:    trimRunes(redactContentModerationSecrets(strings.TrimSpace(in.Prompt)), maxFlaggedModerationExcerptRunes),
		Error:           trimRunes(redactContentModerationSecrets(formatOpenAISafetyUpstreamDetail(in)), maxFlaggedModerationExcerptRunes),
		CreatedAt:       time.Now(),
	}
	if err := s.repo.CreateLog(ctx, log); err != nil {
		slog.Warn("content_moderation.openai_safety_create_log_failed", "user_id", in.UserID, "endpoint", in.Endpoint, "error", err)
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
