//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesToAnthropicTopLevelAutoCache(t *testing.T) {
	const input = `"input":[{"role":"user","content":"one"},{"role":"assistant","content":"two"},{"role":"user","content":"three"}]`
	const messages = `"messages":[{"role":"user","content":"one"},{"role":"assistant","content":"two"},{"role":"user","content":"three"}]`

	forward := map[string]func(*testing.T, *Account, []byte) []byte{
		"anthropic platform": func(t *testing.T, account *Account, body []byte) []byte {
			upstream := chatMetaStreamUpstream()
			svc := &GatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			_, err := svc.ForwardAsResponses(context.Background(), chatMetaContext(body), account, body, nil)
			require.NoError(t, err)
			return upstream.lastBody
		},
		"native anthropic endpoint": func(t *testing.T, account *Account, body []byte) []byte {
			upstream := chatMetaStreamUpstream()
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			_, err := svc.Forward(context.Background(), chatMetaContext(body), account, body)
			require.NoError(t, err)
			return upstream.lastBody
		},
	}
	accounts := map[string]*Account{
		"anthropic platform": {
			ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test"},
		},
		"native anthropic endpoint": nativeAnthropicTestAccount(),
	}

	for path, send := range forward {
		for _, tt := range []struct {
			name string
			body string
			want string
		}{
			{"input", `{"model":"claude-opus-5-5",` + input + `,"stream":true}`, `{"type":"ephemeral"}`},
			{"not streaming", `{"model":"claude-opus-5-5",` + input + `}`, `{"type":"ephemeral"}`},
			{"legacy messages", `{"model":"claude-opus-5-5",` + messages + `,"stream":true}`, `{"type":"ephemeral"}`},
			{"client ttl", `{"model":"claude-opus-5-5","cache_control":{"type":"ephemeral","ttl":"1h"},` + input + `}`, `{"type":"ephemeral","ttl":"1h"}`},
			{"client null", `{"model":"claude-opus-5-5","cache_control":null,` + input + `}`, ""},
			{"client false", `{"model":"claude-opus-5-5","cache_control":false,` + input + `}`, ""},
			{"client false with legacy messages", `{"model":"claude-opus-5-5","cache_control":false,` + messages + `}`, ""},
			{"other model family", `{"model":"glm-4.7",` + input + `}`, ""},
		} {
			t.Run(path+"/"+tt.name, func(t *testing.T) {
				upstreamBody := send(t, accounts[path], []byte(tt.body))
				require.Len(t, gjson.GetBytes(upstreamBody, "messages").Array(), 3, string(upstreamBody))
				require.Equal(t, tt.want, gjson.GetBytes(upstreamBody, "cache_control").Raw, string(upstreamBody))
			})
		}
	}

	t.Run("oauth account", func(t *testing.T) {
		upstreamBody := forward["anthropic platform"](t, &Account{
			ID: 2, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "test-token", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)},
		}, []byte(`{"model":"claude-opus-5-5",`+input+`}`))
		require.NotEmpty(t, upstreamBody)
		require.False(t, gjson.GetBytes(upstreamBody, "cache_control").Exists(), string(upstreamBody))
	})
}
