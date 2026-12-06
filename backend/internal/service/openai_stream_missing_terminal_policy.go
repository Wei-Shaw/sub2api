package service

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

const openAIStreamMissingTerminalMessage = "OpenAI stream ended before a terminal event"

// applyOpenAIStreamMissingTerminalPolicy reports a pre-output stream that ended
// without a terminal event to the account error policy. The upstream already
// returned HTTP 200 for this attempt, so the policy sees a synthetic 502:
// custom_error_codes and temp_unschedulable_rules can then match this transport
// failure the same way they match a real upstream error. Without a matching
// policy the default 502 branch only logs the event, so the account stays
// schedulable.
func (s *OpenAIGatewayService) applyOpenAIStreamMissingTerminalPolicy(ctx context.Context, account *Account, model, message string) {
	if s == nil || s.rateLimitService == nil || account == nil {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	message = strings.TrimSpace(message)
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
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	s.rateLimitService.HandleUpstreamError(stateCtx, account, http.StatusBadGateway, nil, body, model)
}
