//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// 每个模型各自的「思考强度 / 流式」（2026-12-11 主人要求）。
//
// 现场需求：同一条 codex-官方0.1折 里，gpt-5.5 要 low + 非流式，gpt-6.1-sol 要 high + 流式。
// 渠道级只有一份 body_override，所以覆盖必须落在「单个模型」这一层。
func TestApplyModelProbeOverrides(t *testing.T) {
	base := []byte(`{"model":"gpt-5.5","input":"hi","stream":false,"reasoning":{"effort":"low"}}`)

	got, err := applyModelProbeOverrides(MonitorProviderOpenAI, base, &CheckOptions{
		ReasoningEffort: "high",
		StreamMode:      "stream",
	})
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(got, &payload))
	require.Equal(t, true, payload["stream"], "流式覆盖要生效")
	reasoning, _ := payload["reasoning"].(map[string]any)
	require.Equal(t, "high", reasoning["effort"], "思考强度覆盖要生效")
	require.Equal(t, "gpt-5.5", payload["model"], "别把 model 改掉")
	require.Equal(t, "hi", payload["input"], "别把提示词改掉")

	t.Run("空串不覆盖：完全跟随渠道", func(t *testing.T) {
		out, err := applyModelProbeOverrides(MonitorProviderOpenAI, base, &CheckOptions{})
		require.NoError(t, err)
		require.JSONEq(t, string(base), string(out))
	})

	t.Run("只覆盖流式，思考强度保持渠道值", func(t *testing.T) {
		out, err := applyModelProbeOverrides(MonitorProviderOpenAI, base, &CheckOptions{StreamMode: "non_stream"})
		require.NoError(t, err)
		var p map[string]any
		require.NoError(t, json.Unmarshal(out, &p))
		require.Equal(t, false, p["stream"])
		r, _ := p["reasoning"].(map[string]any)
		require.Equal(t, "low", r["effort"])
	})

	t.Run("非 OpenAI 兼容协议不硬塞 reasoning.effort", func(t *testing.T) {
		anthropicBody := []byte(`{"model":"claude-x","messages":[],"stream":false}`)
		out, err := applyModelProbeOverrides(MonitorProviderAnthropic, anthropicBody, &CheckOptions{
			ReasoningEffort: "high",
			StreamMode:      "stream",
		})
		require.NoError(t, err)
		var p map[string]any
		require.NoError(t, json.Unmarshal(out, &p))
		require.Equal(t, true, p["stream"], "流式对所有协议都套")
		require.NotContains(t, p, "reasoning", "Anthropic 的思考不是这个结构，不能塞")
	})
}
