package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAIHeaderTimeoutWarning(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *config.Config
		wantMsg bool
	}{
		{
			name: "generic timeout without OpenAI override warns",
			cfg: &config.Config{Gateway: config.GatewayConfig{
				ResponseHeaderTimeout: 600,
			}},
			wantMsg: true,
		},
		{
			name: "first-output timeout does not cover passthrough or non-streaming",
			cfg: &config.Config{Gateway: config.GatewayConfig{
				ResponseHeaderTimeout:           600,
				OpenAIFirstOutputTimeoutSeconds: 120,
			}},
			wantMsg: true,
		},
		{
			name: "OpenAI-specific knob suppresses warning",
			cfg: &config.Config{Gateway: config.GatewayConfig{
				ResponseHeaderTimeout:       600,
				OpenAIResponseHeaderTimeout: 300,
			}},
			wantMsg: false,
		},
		{
			name: "generic timeout disabled does not warn",
			cfg: &config.Config{Gateway: config.GatewayConfig{
				ResponseHeaderTimeout: 0,
			}},
			wantMsg: false,
		},
		{
			name:    "nil config does not warn",
			cfg:     nil,
			wantMsg: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, ok := openAIHeaderTimeoutWarning(tt.cfg)
			require.Equal(t, tt.wantMsg, ok)
			if !tt.wantMsg {
				require.Empty(t, msg)
				return
			}
			require.Contains(t, msg, "gateway.openai_response_header_timeout")
		})
	}
}

func TestWarnOpenAIHeaderTimeoutDoesNotPanic(t *testing.T) {
	require.NotPanics(t, func() { warnOpenAIHeaderTimeout(nil) })
	require.NotPanics(t, func() {
		warnOpenAIHeaderTimeout(&config.Config{Gateway: config.GatewayConfig{
			ResponseHeaderTimeout: 600,
		}})
	})
}
