package repository

import (
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// openAIHeaderTimeoutWarning reports a configured generic response-header
// timeout that the OpenAI profile silently discards. It intentionally does not
// treat gateway.openai_first_output_timeout_seconds as a full substitute: that
// deadline covers native streaming Responses and WS passthrough first output,
// but not the WebSocket handshake or non-streaming/HTTP-passthrough header waits.
func openAIHeaderTimeoutWarning(cfg *config.Config) (string, bool) {
	if cfg == nil || cfg.Gateway.ResponseHeaderTimeout <= 0 || cfg.Gateway.OpenAIResponseHeaderTimeout > 0 {
		return "", false
	}
	return "gateway.response_header_timeout is not inherited by the OpenAI profile (stock defaults: generic 600, OpenAI 0); set gateway.openai_response_header_timeout to bound response-header waits on the OpenAI HTTP transport (gateway.openai_first_output_timeout_seconds covers native streaming Responses and WS passthrough first output, but not the WebSocket handshake or non-streaming/HTTP-passthrough header waits)", true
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
