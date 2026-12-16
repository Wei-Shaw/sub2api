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

// 「切回跟随渠道后，探测还在用旧请求体」（2026-12-11 线上问题）。
//
// 事故形态：某个模型先配了专属请求体（body_override 里 effort=high），
// 后来把「请求体处理」改回「跟随渠道」—— 界面显示跟随，探测却继续发 high。
// 根因是库里那行还留着旧 JSON，而探测侧只按 mode 判断要不要用它。
// 两道防线都要钉住：
//  1. normalizeModelProbes 在 mode 为空/off 时必须把 body_override 清成 nil（不再落库）；
//  2. 探测侧 mode 为空时**绝不能**用这行自己的 body（成对生效）。
func TestModelProbeBodyOverride_ResetWhenFollowingChannel(t *testing.T) {
	probes := normalizeModelProbes([]ModelProbe{
		{
			Model:            "gpt-5.6-luna",
			BodyOverrideMode: "", // 跟随渠道
			BodyOverride:     map[string]any{"reasoning": map[string]any{"effort": "high"}},
		},
		{
			Model:            "gpt-5.6-sol",
			BodyOverrideMode: MonitorBodyOverrideModeOff, // 默认
			BodyOverride:     map[string]any{"stream": true},
		},
		{
			Model:            "gpt-6.2-sol",
			BodyOverrideMode: MonitorBodyOverrideModeReply,
			BodyOverride:     map[string]any{"stream": true},
		},
	})

	require.Len(t, probes, 3)
	require.Nil(t, probes[0].BodyOverride, "跟随渠道：不许留下旧 JSON")
	require.Nil(t, probes[1].BodyOverride, "默认(off)：同样不该带自己的 JSON")
	require.NotNil(t, probes[2].BodyOverride, "真的配了 reply 的模型要保住自己的 JSON")
}

// 「覆盖(replace) 模式必须把当前模型名写回请求体」（2026-12-11 线上问题）。
//
// 现场：管理员把某个模型的请求体处理改成「覆盖」，贴了一份不带 model 的 JSON，
// 上游直接 400「缺少必填字段」，而探针只报「探测失败」。
// 修法：replace 也调 withForcedReplyModel —— JSON 里有 model 就覆盖，没有就补。
func TestForcedModel_AppliestoReplaceMode(t *testing.T) {
	adapter := providerAdapters[MonitorProviderOpenAI]
	noModel := map[string]any{"input": "hi", "instructions": "be brief", "stream": true}

	body, err := buildRequestBody(adapter, MonitorProviderOpenAI, "responses", "gpt-5.6-luna", "ignored", &CheckOptions{
		BodyOverrideMode: MonitorBodyOverrideModeReplace,
		BodyOverride:     noModel,
	})
	require.NoError(t, err)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(body, &payload))
	require.Equal(t, "gpt-5.6-luna", payload["model"], "覆盖模式也要补上 model")
	require.Equal(t, "hi", payload["input"], "其余字段照抄")
	require.Equal(t, true, payload["stream"])

	// JSON 里写了别的模型名 → 必须被改成当前模型（改名后不会打错模型）。
	withWrongModel := map[string]any{"model": "some-other-model", "input": "hi", "instructions": "be brief"}
	body, err = buildRequestBody(adapter, MonitorProviderOpenAI, "responses", "gpt-5.6-luna", "ignored", &CheckOptions{
		BodyOverrideMode: MonitorBodyOverrideModeReplace,
		BodyOverride:     withWrongModel,
	})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(body, &payload))
	require.Equal(t, "gpt-5.6-luna", payload["model"], "JSON 里的旧模型名要被覆盖")
}
