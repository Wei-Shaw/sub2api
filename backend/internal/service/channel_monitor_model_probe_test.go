//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 这一组只测纯函数：不连库、不联网。

func TestSuccessRatePercentSeparatesNoSampleFromAllFailed(t *testing.T) {
	// 一次都没探过：给 nil，前端才能显示「—」而不是 0%。
	require.Nil(t, successRatePercent(0, 0))
	// 探了但全挂：给 0，这是真的 0%，必须能区分出来。
	rate := successRatePercent(0, 5)
	require.NotNil(t, rate)
	require.InDelta(t, 0.0, *rate, 0.001)
	// degraded 也算成功，所以 1 次成功 1 次失败 = 50%。
	require.InDelta(t, 50.0, *successRatePercent(1, 2), 0.001)
	require.InDelta(t, 100.0, *successRatePercent(3, 3), 0.001)
}

func TestUnionMonitorModelsKeepsConfigOrderAndDedupes(t *testing.T) {
	m := &ChannelMonitor{
		PrimaryModel: "a",
		ExtraModels:  []string{"b", "a", ""},
		ModelProbes:  []ModelProbe{{Model: "c"}, {Model: "b"}},
	}
	require.Equal(t, []string{"a", "b", "c"}, unionMonitorModels(m))
}

func TestBuildModelProbeHealthCoversEveryModelSet(t *testing.T) {
	checkedAt := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	m := &ChannelMonitor{
		PrimaryModel: "primary",
		ExtraModels:  []string{"extra"},
		ModelProbes:  []ModelProbe{{Model: "extra"}, {Model: "probe-only"}},
	}
	aggregates := []ModelHealthAggregate{
		{Model: "primary", Status: MonitorStatusFailed, Total: 4, OK: 1, CheckedAt: checkedAt},
		{Model: "probe-only", Status: MonitorStatusOperational, Total: 2, OK: 2, CheckedAt: checkedAt},
	}

	health := buildModelProbeHealth(m, aggregates)
	require.Len(t, health, 3, "primary + extra + 只在探针里出现的模型，三行都要有")

	byModel := make(map[string]ModelProbeHealth, len(health))
	for _, h := range health {
		byModel[h.Model] = h
	}

	primary := byModel["primary"]
	require.Equal(t, MonitorStatusFailed, primary.Status)
	require.False(t, primary.HasCustomProbe)
	require.NotNil(t, primary.SuccessRate)
	require.InDelta(t, 25.0, *primary.SuccessRate, 0.001)
	require.Equal(t, 4, primary.SampleCount)

	extra := byModel["extra"]
	require.True(t, extra.HasCustomProbe, "专属探针里出现的模型要标出来")
	require.Equal(t, "", extra.Status, "没有历史时状态是空串（未知）")
	require.Nil(t, extra.SuccessRate, "没有样本时成功率是 nil，不能是 0")
	require.Zero(t, extra.SampleCount)
	require.Nil(t, extra.CheckedAt)

	probeOnly := byModel["probe-only"]
	require.True(t, probeOnly.HasCustomProbe)
	require.Equal(t, MonitorStatusOperational, probeOnly.Status)
	require.NotNil(t, probeOnly.CheckedAt)
}

func TestNormalizeModelProbesTrimsAndDedupes(t *testing.T) {
	in := []ModelProbe{
		{Model: "  gpt-5.4  ", Provider: " openai ", Endpoint: "https://api.openai.com/"},
		{Model: "gpt-5.4", Provider: "anthropic"}, // 同名只留第一条
		{Model: "   "},
		{Model: "claude-4"},
	}
	out := normalizeModelProbes(in)
	require.Len(t, out, 2)
	require.Equal(t, "gpt-5.4", out[0].Model)
	require.Equal(t, "openai", out[0].Provider)
	require.Equal(t, "https://api.openai.com", out[0].Endpoint, "末尾斜杠要去掉")
	require.Equal(t, "claude-4", out[1].Model)
	require.Empty(t, normalizeModelProbes(nil))
}

func TestValidateModelProbesRejectsUnknownModelAndBadEndpoint(t *testing.T) {
	ok := []ModelProbe{{Model: "gpt-5.4", Endpoint: "https://api.openai.com"}}
	require.NoError(t, validateModelProbes(MonitorProviderOpenAI, "gpt-5.4", nil, ok))

	unknown := []ModelProbe{{Model: "not-in-monitor"}}
	require.Equal(t, ErrChannelMonitorModelProbeUnknownModel,
		validateModelProbes(MonitorProviderOpenAI, "gpt-5.4", nil, unknown))

	badProvider := []ModelProbe{{Model: "gpt-5.4", Provider: "nope"}}
	require.Equal(t, ErrChannelMonitorModelProbeInvalidProvider,
		validateModelProbes(MonitorProviderOpenAI, "gpt-5.4", nil, badProvider))

	plainHTTP := []ModelProbe{{Model: "gpt-5.4", Endpoint: "http://api.openai.com"}}
	require.Equal(t, ErrChannelMonitorModelProbeEndpointScheme,
		validateModelProbes(MonitorProviderOpenAI, "gpt-5.4", nil, plainHTTP))

	withQuery := []ModelProbe{{Model: "gpt-5.4", Endpoint: "https://api.openai.com?x=1"}}
	require.Equal(t, ErrChannelMonitorModelProbeInvalidEndpoint,
		validateModelProbes(MonitorProviderOpenAI, "gpt-5.4", nil, withQuery))
}

func TestDefaultPlatformForProviderFallsBackToProvider(t *testing.T) {
	require.Equal(t, "openai", defaultPlatformForProvider("openai", ""))
	require.Equal(t, "google", defaultPlatformForProvider("gemini", "google"))
	require.Equal(t, "deepseek", defaultPlatformForProvider("deepseek", "  "))
}
