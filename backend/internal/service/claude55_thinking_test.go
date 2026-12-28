package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAdaptThinkingToClaude55_EnabledToAdaptive(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "anthropic/claude-opus-5-5"} {
		body := []byte(`{"model":"` + model + `","thinking":{"type":"enabled","budget_tokens":10000},"messages":[]}`)
		out := adaptThinkingToClaude55(body, model)
		require.Equal(t, "adaptive", gjson.GetBytes(out, "thinking.type").String(), model)
		require.False(t, gjson.GetBytes(out, "thinking.budget_tokens").Exists(), model)
	}
}

func TestAdaptThinkingToClaude55_DisabledOnOpusRemovesThinking(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","thinking":{"type":"disabled"},"messages":[]}`)
	out := adaptThinkingToClaude55(body, "claude-opus-5-5")
	require.False(t, gjson.GetBytes(out, "thinking").Exists())
}

func TestAdaptThinkingToClaude55_DisabledOnSonnetBecomesBetweenTools(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-5-5","thinking":{"type":"disabled"},"messages":[]}`)
	out := adaptThinkingToClaude55(body, "claude-sonnet-5-5")
	require.Equal(t, "between_tools", gjson.GetBytes(out, "thinking.type").String())
}

func TestAdaptThinkingToClaude55_AdaptivePassthrough(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","thinking":{"type":"adaptive"},"messages":[]}`)
	out := adaptThinkingToClaude55(body, "claude-opus-5-5")
	require.Equal(t, "adaptive", gjson.GetBytes(out, "thinking.type").String())
}

func TestAdaptThinkingToClaude55_NonClaude55NoOp(t *testing.T) {
	body := []byte(`{"model":"claude-opus-4-6","thinking":{"type":"enabled","budget_tokens":5000},"messages":[]}`)
	out := adaptThinkingToClaude55(body, "claude-opus-4-6")
	require.Equal(t, "enabled", gjson.GetBytes(out, "thinking.type").String())
	require.Equal(t, int64(5000), gjson.GetBytes(out, "thinking.budget_tokens").Int())
}

func TestNormalizeLegacyThinkingPreservesOtherModels(t *testing.T) {
	for _, model := range []string{"claude-haiku-5-5", "claude-opus-5-6", "claude-opus-4-6"} {
		for _, mode := range []string{"enabled", "disabled"} {
			body := []byte(`{"thinking":{"type":"` + mode + `","budget_tokens":1024}}`)
			require.Equal(t, body, normalizeLegacyThinking(body, model), model)
		}
	}
}
