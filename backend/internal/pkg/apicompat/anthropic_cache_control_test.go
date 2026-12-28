package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnthropicRequest_TopLevelCacheControlJSON(t *testing.T) {
	t.Run("omitted when nil", func(t *testing.T) {
		req := AnthropicRequest{
			Model:     "claude-opus-5-5",
			MaxTokens: 1024,
			Messages:  []AnthropicMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		}
		raw, err := json.Marshal(req)
		require.NoError(t, err)
		require.NotContains(t, string(raw), `"cache_control"`)
	})

	t.Run("round-trips top-level cache_control", func(t *testing.T) {
		req := AnthropicRequest{
			Model:        "claude-opus-5-5",
			MaxTokens:    1024,
			Messages:     []AnthropicMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
			CacheControl: &AnthropicCacheControl{Type: "ephemeral", TTL: "1h"},
		}
		raw, err := json.Marshal(req)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"cache_control":{"type":"ephemeral","ttl":"1h"}`)

		var decoded AnthropicRequest
		require.NoError(t, json.Unmarshal(raw, &decoded))
		require.NotNil(t, decoded.CacheControl)
		require.Equal(t, "ephemeral", decoded.CacheControl.Type)
		require.Equal(t, "1h", decoded.CacheControl.TTL)
	})
}
