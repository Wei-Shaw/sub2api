package repository

import (
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// openAIHeaderTimeoutWarning reports a configured generic response-header
// timeout that the OpenAI profile silently discards. It intentionally does not
// treat gateway.openai_first_output_timeout_seconds as a full substitute: that
// deadline only covers native streaming Responses, not passthrough, WebSocket,
// or non-streaming requests.
func openAIHeaderTimeoutWarning(cfg *config.Config) (string, bool) {
	if cfg == nil || cfg.Gateway.ResponseHeaderTimeout <= 0 || cfg.Gateway.OpenAIResponseHeaderTimeout > 0 {
		return "", false
	}
	return "openai profile ignores gateway.response_header_timeout; set gateway.openai_response_header_timeout to bound response-header waits for all OpenAI requests (gateway.openai_first_output_timeout_seconds only covers native streaming Responses)", true
}

func warnOpenAIHeaderTimeout(cfg *config.Config) {
	msg, ok := openAIHeaderTimeoutWarning(cfg)
	if !ok {
		return
	}
	slog.Warn(msg,
		"response_header_timeout", cfg.Gateway.ResponseHeaderTimeout,
		"openai_response_header_timeout", cfg.Gateway.OpenAIResponseHeaderTimeout,
		"openai_first_output_timeout_seconds", cfg.Gateway.OpenAIFirstOutputTimeoutSeconds,
	)
}
