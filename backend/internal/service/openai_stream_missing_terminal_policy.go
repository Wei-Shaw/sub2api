package service

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

const openAIStreamMissingTerminalMessage = "OpenAI stream ended before a terminal event"

// applyOpenAIStreamMissingTerminalPolicy reports a pre-output stream that ended
// without a terminal event to the standard OpenAI upstream error path. The
// upstream already returned HTTP 200 for this attempt, so the policy sees a
// synthetic 502: custom_error_codes and temp_unschedulable_rules can match this
// transport failure the same way they match a real upstream error, and OpenAI
// API-key accounts also enter the existing 5xx transient-failure bookkeeping.
// Post-output disconnects keep using the proxy stream circuit.
func (s *OpenAIGatewayService) applyOpenAIStreamMissingTerminalPolicy(ctx context.Context, account *Account, model, message string) {
	if s == nil || s.rateLimitService == nil || account == nil {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	message = sanitizeUpstreamErrorMessage(strings.TrimSpace(message))
	if message == "" {
		message = openAIStreamMissingTerminalMessage
	}
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"type":    "upstream_error",
			"message": message,
		},
	})
	if err != nil {
		return
	}
	s.handleOpenAIAccountUpstreamError(ctx, account, http.StatusBadGateway, nil, body, model)
}
