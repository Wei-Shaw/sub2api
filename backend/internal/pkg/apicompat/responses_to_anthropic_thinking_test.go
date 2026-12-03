package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudeRequiresAdaptiveThinking(t *testing.T) {
	for _, model := range []string{
		"claude-fable-5", "claude-fable-5-1", "claude-fable-5-2", "claude-mythos-5",
		"claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5",
		"claude-sonnet-5", "claude-sonnet-5-5", "claude-haiku-5-5",
		"us.anthropic.claude-opus-4-7-v1:0", "claude-opus-5-5-20261001", "CLAUDE-FABLE-5-2",
	} {
		assert.True(t, claudeRequiresAdaptiveThinking(model), model)
	}
	for _, model := range []string{
		"claude-opus-4-6", "claude-sonnet-4-6", "claude-opus-4-5", "claude-opus-4-1",
		"claude-opus-4-20250514", "claude-sonnet-4-5", "claude-haiku-4-5",
		"claude-3-7-sonnet-20250219", "gpt-5.5", "MiniMax-M3",
	} {
		assert.False(t, claudeRequiresAdaptiveThinking(model), model)
	}
}

func TestResponsesToAnthropicRequest_ReasoningEffortThinking(t *testing.T) {
	convert := func(t *testing.T, model, effort string) map[string]any {
		t.Helper()
		result, err := ResponsesToAnthropicRequest(&ResponsesRequest{
			Model:     model,
			Input:     json.RawMessage(`[{"role":"user","content":"hello"}]`),
			Reasoning: &ResponsesReasoning{Effort: effort},
		})
		require.NoError(t, err)
		raw, err := json.Marshal(result)
		require.NoError(t, err)
		var body map[string]any
		require.NoError(t, json.Unmarshal(raw, &body))
		return body
	}

	t.Run("adaptive_only_model_keeps_effort_without_budget", func(t *testing.T) {
		// Production 2026-12-02: haiku-5-5 chat requests with reasoning_effort
		// were converted to enabled+budget and rejected by the official API.
		body := convert(t, "claude-haiku-5-5", "medium")
		assert.Equal(t, map[string]any{"type": "adaptive"}, body["thinking"])
		assert.Equal(t, map[string]any{"effort": "medium"}, body["output_config"])

		body = convert(t, "claude-fable-5-2", "high")
		assert.Equal(t, map[string]any{"type": "adaptive"}, body["thinking"])
		assert.Equal(t, "high", body["output_config"].(map[string]any)["effort"])
	})

	t.Run("low_effort_sends_no_thinking", func(t *testing.T) {
		body := convert(t, "claude-sonnet-5", "low")
		assert.NotContains(t, body, "thinking")
		assert.Equal(t, map[string]any{"effort": "low"}, body["output_config"])
	})

	t.Run("budget_models_keep_enabled_thinking", func(t *testing.T) {
		body := convert(t, "claude-sonnet-4-5", "high")
		assert.Equal(t, map[string]any{"type": "enabled", "budget_tokens": float64(10240)}, body["thinking"])

		body = convert(t, "claude-opus-4-6", "medium")
		assert.Equal(t, map[string]any{"type": "enabled", "budget_tokens": float64(4096)}, body["thinking"])
	})
}
