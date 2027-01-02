//go:build unit

package service

import (
	"bytes"
	"log"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// captureStdLog 重定向 stdlib log 输出到 buffer,返回该 buffer;通过 t.Cleanup 还原。
// 用于断言 GetModelPricing 的 fallback warn(log.Printf)打了几次。
func captureStdLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return &buf
}

func newTestBillingService() *BillingService {
	return NewBillingService(&config.Config{}, nil)
}

func newTestBillingServiceWithOpenAILadderCatalog(t *testing.T) *BillingService {
	t.Helper()
	return NewBillingService(&config.Config{}, newStubPricingServiceFromJSON(t, openAILadderCatalogJSON))
}

func TestCalculateCost_BasicComputation(t *testing.T) {
	svc := newTestBillingService()

	// 使用 claude-sonnet-4 的回退价格：Input $3/MTok, Output $15/MTok
	tokens := UsageTokens{
		InputTokens:  1000,
		OutputTokens: 500,
	}
	cost, err := svc.CalculateCost("claude-sonnet-4", tokens, 1.0)
	require.NoError(t, err)

	// 1000 * 3e-6 = 0.003, 500 * 15e-6 = 0.0075
	expectedInput := 1000 * 3e-6
	expectedOutput := 500 * 15e-6
	require.InDelta(t, expectedInput, cost.InputCost, 1e-10)
	require.InDelta(t, expectedOutput, cost.OutputCost, 1e-10)
	require.InDelta(t, expectedInput+expectedOutput, cost.TotalCost, 1e-10)
	require.InDelta(t, expectedInput+expectedOutput, cost.ActualCost, 1e-10)
}

func TestCalculateCost_WithCacheTokens(t *testing.T) {
	svc := newTestBillingService()

	tokens := UsageTokens{
		InputTokens:         1000,
		OutputTokens:        500,
		CacheCreationTokens: 2000,
		CacheReadTokens:     3000,
	}
	cost, err := svc.CalculateCost("claude-sonnet-4", tokens, 1.0)
	require.NoError(t, err)

	expectedCacheCreation := 2000 * 3.75e-6
	expectedCacheRead := 3000 * 0.3e-6
	require.InDelta(t, expectedCacheCreation, cost.CacheCreationCost, 1e-10)
	require.InDelta(t, expectedCacheRead, cost.CacheReadCost, 1e-10)

	expectedTotal := cost.InputCost + cost.OutputCost + expectedCacheCreation + expectedCacheRead
	require.InDelta(t, expectedTotal, cost.TotalCost, 1e-10)
}

func TestCalculateCost_RateMultiplier(t *testing.T) {
	svc := newTestBillingService()

	tokens := UsageTokens{InputTokens: 1000, OutputTokens: 500}

	cost1x, err := svc.CalculateCost("claude-sonnet-4", tokens, 1.0)
	require.NoError(t, err)

	cost2x, err := svc.CalculateCost("claude-sonnet-4", tokens, 2.0)
	require.NoError(t, err)

	// TotalCost 不受倍率影响，ActualCost 翻倍
	require.InDelta(t, cost1x.TotalCost, cost2x.TotalCost, 1e-10)
	require.InDelta(t, cost1x.ActualCost*2, cost2x.ActualCost, 1e-10)
}

func TestGetModelPricing_FallbackMatchesByFamily(t *testing.T) {
	svc := newTestBillingService()

	tests := []struct {
		model         string
		expectedInput float64
	}{
		{"claude-opus-4.5-20250101", 5e-6},
		{"claude-3-opus-20240229", 15e-6},
		{"claude-sonnet-4-20250514", 3e-6},
		{"claude-3-5-sonnet-20241022", 3e-6},
		{"claude-3-5-haiku-20241022", 1e-6},
		{"claude-3-haiku-20240307", 0.25e-6},
	}

	for _, tt := range tests {
		pricing, err := svc.GetModelPricing(tt.model)
		require.NoError(t, err, "模型 %s", tt.model)
		require.InDelta(t, tt.expectedInput, pricing.InputPricePerToken, 1e-12, "模型 %s 输入价格", tt.model)
	}
}

func TestGetModelPricing_CaseInsensitive(t *testing.T) {
	svc := newTestBillingService()

	p1, err := svc.GetModelPricing("Claude-Sonnet-4")
	require.NoError(t, err)

	p2, err := svc.GetModelPricing("claude-sonnet-4")
	require.NoError(t, err)

	require.Equal(t, p1.InputPricePerToken, p2.InputPricePerToken)
}

func TestGetModelPricing_JevLatestInputOnlyAndChannelOverride(t *testing.T) {
	svc := newTestBillingService()
	pricing, err := svc.GetModelPricing("jev-latest")
	require.NoError(t, err)
	require.InDelta(t, 0.042/1_000_000, pricing.InputPricePerToken, 1e-15)
	require.Zero(t, pricing.OutputPricePerToken)

	input, output := 0.25/1_000_000, 0.5/1_000_000
	pricing, err = svc.GetModelPricingWithChannel("jev-latest", &ChannelModelPricing{InputPrice: &input, OutputPrice: &output})
	require.NoError(t, err)
	require.Equal(t, input, pricing.InputPricePerToken)
	require.Equal(t, output, pricing.OutputPricePerToken)
}

func TestGetModelPricing_JevAndClefFallback(t *testing.T) {
	svc := newTestBillingService()

	tests := []struct {
		model string
		input float64
	}{
		{"jev-latest", 0.042 / 1_000_000},
		{"jev-1.16.0", 0.042 / 1_000_000},
		{"jev-1.14.0", 0.042 / 1_000_000},
		{"jev-1.13.0", 0.042 / 1_000_000},
		{"jev-preview", 0.042 / 1_000_000},
		{"clef", 0.24 / 1_000_000},
		{"clef-2", 0.24 / 1_000_000},
		{"clef:27b", 0.24 / 1_000_000},
		{"clef-2:35b-a3b", 0.24 / 1_000_000},
	}

	for _, tt := range tests {
		pricing, err := svc.GetModelPricing(tt.model)
		require.NoError(t, err, "模型 %s", tt.model)
		require.InDelta(t, tt.input, pricing.InputPricePerToken, 1e-15, "模型 %s 输入价格", tt.model)
		require.Zero(t, pricing.OutputPricePerToken, "模型 %s 输出价格", tt.model)
	}

	// 未列出的模型仍须拒绝，避免 clef/jev 匹配过度放宽。
	for _, model := range []string{"clef-unknown", "xclef", "jev"} {
		_, err := svc.GetModelPricing(model)
		require.Error(t, err, "模型 %s 不应匹配内置回退价", model)
	}
}

// issue #3394: fallback warn 应按模型名去重,每个模型每进程最多打一条,
// 避免热路径每请求刷屏 ops_system_logs。
func TestGetModelPricing_FallbackWarnLoggedOncePerModel(t *testing.T) {
	svc := newTestBillingService()
	buf := captureStdLog(t)

	// glm-5.2 不在 LiteLLM,经 strings.Contains 命中 glm-5 兜底价 → 触发 fallback warn。
	for i := 0; i < 5; i++ {
		pricing, err := svc.GetModelPricing("glm-5.2")
		require.NoError(t, err)
		require.NotNil(t, pricing)
	}

	got := strings.Count(buf.String(), "Using fallback pricing for model: glm-5.2")
	require.Equal(t, 1, got, "同一模型的 fallback warn 应只打一条,实际日志:\n%s", buf.String())
}

// 去重按"每模型"而非全局:不同模型各打一条;大小写变体经入口 ToLower 归一,视为同一条目。
func TestGetModelPricing_FallbackWarnPerModelNotGlobal(t *testing.T) {
	svc := newTestBillingService()
	buf := captureStdLog(t)

	for i := 0; i < 3; i++ {
		_, _ = svc.GetModelPricing("glm-5.2")
		_, _ = svc.GetModelPricing("GLM-5.2") // 与上一行同模型(ToLower 后),去重后不再打
		_, _ = svc.GetModelPricing("glm-4.6")
	}

	out := buf.String()
	require.Equal(t, 1, strings.Count(out, "model: glm-5.2"), out)
	require.Equal(t, 1, strings.Count(out, "model: glm-4.6"), out)
	require.Equal(t, 0, strings.Count(out, "model: GLM-5.2"), out) // 大写经 ToLower 归一,不应单独成行
}

// 回归:glm-5.2 必须命中自己的兜底价,不能被 strings.Contains("glm-5") 抢成 glm-5 价。
// 历史 bug:兜底表缺 glm-5.2 条目,使用记录按 $1.00/$3.20 计费,比官方 $1.40/$4.40 少收约 27%。
func TestGetModelPricing_GLM52UsesOwnPrice(t *testing.T) {
	svc := newTestBillingService()

	got, err := svc.GetModelPricing("glm-5.2")
	require.NoError(t, err)
	require.NotNil(t, got)

	// 官方 z.ai 口径:与 glm-5.1 同价(见 TestGetFallbackPricing_FamilyMatching)。
	require.InDelta(t, 1.4e-6, got.InputPricePerToken, 1e-12)
	require.InDelta(t, 4.4e-6, got.OutputPricePerToken, 1e-12)
	require.InDelta(t, 0.26e-6, got.CacheReadPricePerToken, 1e-12)
}

// 回归:glm-5.4 必须命中自己的兜底价,不能被 strings.Contains("glm-5") 抢成 glm-5 价。
// 历史 bug:兜底表缺 glm-5.4 条目,使用记录按 $1.00/$3.20 计费,比官方 $1.40/$4.40 少收约 29%/27%。
func TestGetModelPricing_GLM54UsesOwnPrice(t *testing.T) {
	svc := newTestBillingService()

	got, err := svc.GetModelPricing("glm-5.4")
	require.NoError(t, err)
	require.NotNil(t, got)

	// 官方 z.ai 口径:与 glm-5.1–5.3 同价(见 TestGetFallbackPricing_FamilyMatching)。
	require.InDelta(t, 1.4e-6, got.InputPricePerToken, 1e-12)
	require.InDelta(t, 4.4e-6, got.OutputPricePerToken, 1e-12)
	require.InDelta(t, 0.26e-6, got.CacheReadPricePerToken, 1e-12)
}

// 回归:glm-5.3-flashx 必须命中自己的兜底价,不能被 strings.Contains("glm-5.3-flash") 抢成 flash 价。
// 历史 bug:兜底表缺 glm-5.3-flashx 条目,使用记录按 $0.15/$0.50 计费,比官方 $0.37/$1.25 少收约 60%。
func TestGetModelPricing_GLM53FlashXUsesOwnPrice(t *testing.T) {
	svc := newTestBillingService()

	got, err := svc.GetModelPricing("glm-5.3-flashx")
	require.NoError(t, err)
	require.NotNil(t, got)

	// 官方 z.ai 口径:GLM-5.3-FlashX 列表价(见 TestGetFallbackPricing_FamilyMatching)。
	require.InDelta(t, 0.37e-6, got.InputPricePerToken, 1e-12)
	require.InDelta(t, 1.25e-6, got.OutputPricePerToken, 1e-12)
	require.InDelta(t, 0.075e-6, got.CacheReadPricePerToken, 1e-12)
}

func TestGetModelPricing_CNProviderFallbackRates(t *testing.T) {
	svc := newTestBillingService()
	for _, tt := range []struct {
		model                string
		input, output, cache float64
	}{
		{"glm-4.5v", 0.60e-6, 1.80e-6, 0.11e-6},
		{"glm-4.6v", 0.30e-6, 0.90e-6, 0.05e-6},
		{"glm-4.6v-flash", 0, 0, 0},
		{"zhipu/GLM-4.6V-FlashX", 0.04e-6, 0.40e-6, 0.004e-6},
		{"glm-5.3-flashx-legal", 0.37e-6, 1.25e-6, 0.075e-6},
		{"kimi-k2.7-code", 0.95e-6, 4e-6, 0.19e-6},
		{"kimi-k2.7-code-highspeed", 1.90e-6, 8e-6, 0.38e-6},
		{"kimi-for-coding-highspeed", 1.90e-6, 8e-6, 0.38e-6},
		{"MiniMax-M4", 0.80e-6, 3.10e-6, 0.05e-6},
		{"minimax/MiniMax-M4-Highspeed", 1.60e-6, 6.20e-6, 0.10e-6},
	} {
		t.Run(tt.model, func(t *testing.T) {
			pricing, err := svc.GetModelPricing(tt.model)
			require.NoError(t, err)
			require.InDelta(t, tt.input, pricing.InputPricePerToken, 1e-12)
			require.InDelta(t, tt.output, pricing.OutputPricePerToken, 1e-12)
			require.InDelta(t, tt.cache, pricing.CacheReadPricePerToken, 1e-12)
		})
	}
}

func TestGetModelPricing_KimiK3SeriesFallbackRates(t *testing.T) {
	svc := newTestBillingService()
	for _, tt := range []struct {
		model                                  string
		input, output, cacheRead, cacheWrite1h float64
	}{
		{"kimi-k3", 3e-6, 15e-6, 0.30e-6, 6e-6},
		{"kimi-k3.1-pro", 2e-6, 10e-6, 0.20e-6, 4e-6},
		{"k3.1-pro", 2e-6, 10e-6, 0.20e-6, 4e-6},
		{"kimi/KIMI-K3.1-PRO-HIGHSPEED", 4e-6, 20e-6, 0.20e-6, 8e-6},
		{"k3.1-pro-highspeed", 4e-6, 20e-6, 0.20e-6, 8e-6},
	} {
		t.Run(tt.model, func(t *testing.T) {
			cost, err := svc.CalculateCost(tt.model, UsageTokens{
				InputTokens: 100, OutputTokens: 20, CacheReadTokens: 50,
				CacheCreationTokens: 30, CacheCreation5mTokens: 10, CacheCreation1hTokens: 20,
			}, 1)
			require.NoError(t, err)
			require.InDelta(t, 100*tt.input, cost.InputCost, 1e-12)
			require.InDelta(t, 20*tt.output, cost.OutputCost, 1e-12)
			require.InDelta(t, 50*tt.cacheRead, cost.CacheReadCost, 1e-12)
			require.InDelta(t, 10*tt.input+20*tt.cacheWrite1h, cost.CacheCreationCost, 1e-12)
		})
	}
	_, err := svc.GetModelPricing("kimi-k3.1-pro-preview")
	require.ErrorIs(t, err, ErrModelPricingUnavailable)
}

func TestGetModelPricing_UnknownClaudeModelFallsBackToSonnet(t *testing.T) {
	svc := newTestBillingService()

	// 不包含 opus/sonnet/haiku 关键词的 Claude 模型会走默认 Sonnet 价格
	pricing, err := svc.GetModelPricing("claude-unknown-model")
	require.NoError(t, err)
	require.InDelta(t, 3e-6, pricing.InputPricePerToken, 1e-12)
}

func TestGetModelPricing_UnknownOpenAIModelReturnsError(t *testing.T) {
	svc := newTestBillingService()

	pricing, err := svc.GetModelPricing("gpt-unknown-model")
	require.Error(t, err)
	require.Nil(t, pricing)
	require.Contains(t, err.Error(), "pricing not found")
}

func TestGetModelPricing_OpenAIGPT54Fallback(t *testing.T) {
	svc := newTestBillingService()

	pricing, err := svc.GetModelPricing("gpt-5.4")
	require.NoError(t, err)
	require.NotNil(t, pricing)
	require.InDelta(t, 2.5e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 15e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 0.25e-6, pricing.CacheReadPricePerToken, 1e-12)
	// 静态兜底价不携带长上下文阶梯：阶梯一律由目录数据（above_272k 折算）驱动。
	require.Zero(t, pricing.LongContextInputThreshold)
	require.Zero(t, pricing.LongContextInputMultiplier)
	require.Zero(t, pricing.LongContextOutputMultiplier)
}

func TestGetModelPricing_CatalogAboveTierFieldsDriveLongContext(t *testing.T) {
	svc := newTestBillingServiceWithOpenAILadderCatalog(t)

	pricing, err := svc.GetModelPricing("gpt-5.4")
	require.NoError(t, err)
	require.Equal(t, 272000, pricing.LongContextInputThreshold)
	require.InDelta(t, 2.0, pricing.LongContextInputMultiplier, 1e-12)
	require.InDelta(t, 1.5, pricing.LongContextOutputMultiplier, 1e-12)
	require.False(t, pricing.LongContextThresholdInclusive, "openai 阈值语义为严格大于")
}

func TestGetModelPricing_OpenAICompactAliasesFallback(t *testing.T) {
	svc := newTestBillingService()

	tests := []struct {
		model       string
		inputPrice  float64
		outputPrice float64
		cacheRead   float64
		longContext int
	}{
		{model: "gpt5.5", inputPrice: 5e-6, outputPrice: 30e-6, cacheRead: 0.5e-6, longContext: 0},
		{model: "openai/gpt5.4", inputPrice: 2.5e-6, outputPrice: 15e-6, cacheRead: 0.25e-6, longContext: 0},
		{model: "gpt5.4-mini", inputPrice: 7.5e-7, outputPrice: 4.5e-6, cacheRead: 7.5e-8, longContext: 0},
		{model: "gpt5.3codexspark", inputPrice: 1.5e-6, outputPrice: 12e-6, cacheRead: 0.15e-6, longContext: 0},
	}

	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			pricing, err := svc.GetModelPricing(tt.model)
			require.NoError(t, err)
			require.NotNil(t, pricing)
			require.InDelta(t, tt.inputPrice, pricing.InputPricePerToken, 1e-12)
			require.InDelta(t, tt.outputPrice, pricing.OutputPricePerToken, 1e-12)
			require.InDelta(t, tt.cacheRead, pricing.CacheReadPricePerToken, 1e-12)
			require.Equal(t, tt.longContext, pricing.LongContextInputThreshold)
		})
	}
}

func TestGetModelPricing_OpenAIGPT54MiniFallback(t *testing.T) {
	svc := newTestBillingService()

	pricing, err := svc.GetModelPricing("gpt-5.4-mini")
	require.NoError(t, err)
	require.NotNil(t, pricing)
	require.InDelta(t, 7.5e-7, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 4.5e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 7.5e-8, pricing.CacheReadPricePerToken, 1e-12)
	require.Zero(t, pricing.LongContextInputThreshold)
}

func TestCalculateCost_OpenAIGPT54LongContextAppliesWholeSessionMultipliers(t *testing.T) {
	svc := newTestBillingServiceWithOpenAILadderCatalog(t)

	tokens := UsageTokens{
		InputTokens:  300000,
		OutputTokens: 4000,
	}

	cost, err := svc.CalculateCost("gpt-5.4-2026-03-05", tokens, 1.0)
	require.NoError(t, err)

	expectedInput := float64(tokens.InputTokens) * 2.5e-6 * 2.0
	expectedOutput := float64(tokens.OutputTokens) * 15e-6 * 1.5
	require.InDelta(t, expectedInput, cost.InputCost, 1e-10)
	require.InDelta(t, expectedOutput, cost.OutputCost, 1e-10)
	require.InDelta(t, expectedInput+expectedOutput, cost.TotalCost, 1e-10)
	require.InDelta(t, expectedInput+expectedOutput, cost.ActualCost, 1e-10)
	require.True(t, cost.LongContextBillingApplied)
}

func TestCalculateCost_OpenAIGPT54LongContextMarkerRequiresActualCostIncrease(t *testing.T) {
	svc := newTestBillingServiceWithOpenAILadderCatalog(t)

	cost, err := svc.CalculateCost("gpt-5.4-2026-03-05", UsageTokens{InputTokens: 300000}, 0)

	require.NoError(t, err)
	require.Zero(t, cost.ActualCost)
	require.False(t, cost.LongContextBillingApplied)
}

func TestCalculateCost_OpenAIGPT55ProUsesGPT55PricingPolicy(t *testing.T) {
	svc := newTestBillingServiceWithOpenAILadderCatalog(t)

	tokens := UsageTokens{
		InputTokens:  300000,
		OutputTokens: 4000,
	}

	cost, err := svc.CalculateCost("gpt-5.5-pro", tokens, 1.0)
	require.NoError(t, err)

	expectedInput := float64(tokens.InputTokens) * 30e-6 * 2.0
	expectedOutput := float64(tokens.OutputTokens) * 180e-6 * 1.5
	require.InDelta(t, expectedInput, cost.InputCost, 1e-10)
	require.InDelta(t, expectedOutput, cost.OutputCost, 1e-10)
	require.InDelta(t, expectedInput+expectedOutput, cost.TotalCost, 1e-10)
	require.InDelta(t, expectedInput+expectedOutput, cost.ActualCost, 1e-10)
}

func TestFallbackPricing_OpenAIGPT55UsesOfficialPrices(t *testing.T) {
	svc := newTestBillingService()

	pricing, err := svc.GetModelPricing("gpt-5.5")
	require.NoError(t, err)
	require.InDelta(t, 5e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 30e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 0.5e-6, pricing.CacheReadPricePerToken, 1e-12)
	require.InDelta(t, 5e-6, pricing.CacheCreationPricePerToken, 1e-12)
	require.InDelta(t, 12.5e-6, pricing.InputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 75e-6, pricing.OutputPricePerTokenPriority, 1e-12)
}

func TestFallbackPricing_OpenAIGPT55ProUsesOfficialPrices(t *testing.T) {
	svc := newTestBillingService()

	pricing, err := svc.GetModelPricing("gpt-5.5-pro")
	require.NoError(t, err)
	require.InDelta(t, 30e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 180e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 30e-6, pricing.CacheReadPricePerToken, 1e-12)
	require.InDelta(t, 30e-6, pricing.CacheCreationPricePerToken, 1e-12)
	require.Zero(t, pricing.InputPricePerTokenPriority)
	require.Zero(t, pricing.OutputPricePerTokenPriority)
}

// 回归测试 #2293：长上下文计费触发时，cache_read_tokens 也应应用 LongContextInputMultiplier。
// 修复前：CacheReadCost = tokens * 0.25e-6 （漏乘倍率，少计费用）。
// 修复后：CacheReadCost = tokens * 0.25e-6 * LongContextInputMultiplier(=2.0)。
func TestCalculateCost_OpenAIGPT54LongContextAppliesMultiplierToCacheRead(t *testing.T) {
	svc := newTestBillingServiceWithOpenAILadderCatalog(t)

	// InputTokens + CacheReadTokens = 1000 + 300000 = 301000 > 272000 阈值
	tokens := UsageTokens{
		InputTokens:     1000,
		CacheReadTokens: 300000,
		OutputTokens:    1000,
	}

	cost, err := svc.CalculateCost("gpt-5.4-2026-03-05", tokens, 1.0)
	require.NoError(t, err)

	expectedInput := float64(tokens.InputTokens) * 2.5e-6 * 2.0
	expectedOutput := float64(tokens.OutputTokens) * 15e-6 * 1.5
	expectedCacheRead := float64(tokens.CacheReadTokens) * 0.25e-6 * 2.0

	require.InDelta(t, expectedInput, cost.InputCost, 1e-10)
	require.InDelta(t, expectedOutput, cost.OutputCost, 1e-10)
	require.InDelta(t, expectedCacheRead, cost.CacheReadCost, 1e-10,
		"cache_read_cost should be scaled by LongContextInputMultiplier when long-context pricing applies (issue #2293)")

	expectedTotal := expectedInput + expectedOutput + expectedCacheRead
	require.InDelta(t, expectedTotal, cost.TotalCost, 1e-10)
	require.InDelta(t, expectedTotal, cost.ActualCost, 1e-10)
}

// 阴性测试：未触发长上下文时，cache_read_price 不应被错误地乘以倍率。
func TestCalculateCost_OpenAIGPT54NoLongContextKeepsCacheReadAtBasePrice(t *testing.T) {
	svc := newTestBillingServiceWithOpenAILadderCatalog(t)

	// InputTokens + CacheReadTokens = 1000 + 100000 = 101000 < 272000 阈值，不触发长上下文
	tokens := UsageTokens{
		InputTokens:     1000,
		CacheReadTokens: 100000,
		OutputTokens:    1000,
	}

	cost, err := svc.CalculateCost("gpt-5.4-2026-03-05", tokens, 1.0)
	require.NoError(t, err)

	expectedCacheRead := float64(tokens.CacheReadTokens) * 0.25e-6
	require.InDelta(t, expectedCacheRead, cost.CacheReadCost, 1e-10,
		"cache_read_cost should remain at base price when below long-context threshold")
}

// 回归测试 #2816 follow-up：长上下文计费触发时，cache_creation_tokens 也应应用
// LongContextInputMultiplier。computeCacheCreationCost 直接读取 pricing.* 价格，
// 不经过 computeTokenBreakdown 内的 inputPrice / cacheReadPrice 倍率修改，因此
// 修复前 cache_creation 部分会按基础价计算，少计费用约 50%（默认倍率 2.0）。
func TestCalculateCost_OpenAIGPT54LongContextAppliesMultiplierToCacheCreation(t *testing.T) {
	svc := newTestBillingServiceWithOpenAILadderCatalog(t)

	// InputTokens + CacheReadTokens = 1000 + 300000 = 301000 > 272000 阈值
	tokens := UsageTokens{
		InputTokens:         1000,
		CacheReadTokens:     300000,
		CacheCreationTokens: 10000,
		OutputTokens:        1000,
	}

	cost, err := svc.CalculateCost("gpt-5.4-2026-03-05", tokens, 1.0)
	require.NoError(t, err)

	// gpt-5.4 fallback: CacheCreationPricePerToken = 2.5e-6, LongContextInputMultiplier = 2.0
	expectedCacheCreation := float64(tokens.CacheCreationTokens) * 2.5e-6 * 2.0
	require.InDelta(t, expectedCacheCreation, cost.CacheCreationCost, 1e-10,
		"cache_creation_cost should be scaled by LongContextInputMultiplier when long-context pricing applies")
}

// 阴性测试：未触发长上下文时，cache_creation_price 不应被错误地乘以倍率。
func TestCalculateCost_OpenAIGPT54NoLongContextKeepsCacheCreationAtBasePrice(t *testing.T) {
	svc := newTestBillingServiceWithOpenAILadderCatalog(t)

	// InputTokens + CacheReadTokens = 1000 + 100000 = 101000 < 272000 阈值，不触发长上下文
	tokens := UsageTokens{
		InputTokens:         1000,
		CacheReadTokens:     100000,
		CacheCreationTokens: 10000,
		OutputTokens:        1000,
	}

	cost, err := svc.CalculateCost("gpt-5.4-2026-03-05", tokens, 1.0)
	require.NoError(t, err)

	expectedCacheCreation := float64(tokens.CacheCreationTokens) * 2.5e-6
	require.InDelta(t, expectedCacheCreation, cost.CacheCreationCost, 1e-10,
		"cache_creation_cost should remain at base price when below long-context threshold")
}

// 覆盖 5m / 1h ephemeral 分类计费路径：长上下文触发时两档价格都应被倍率缩放。
// 使用手工构造的 pricing（参考 TestCalculateCost_SupportsCacheBreakdown 的写法）
// 以便同时控制 SupportsCacheBreakdown + 长上下文阈值。
func TestCalculateCost_LongContextAppliesMultiplierToCacheCreation5mAnd1h(t *testing.T) {
	svc := &BillingService{
		cfg: &config.Config{},
		fallbackPrices: map[string]*ModelPricing{
			"claude-sonnet-4": {
				InputPricePerToken:          3e-6,
				OutputPricePerToken:         15e-6,
				CacheReadPricePerToken:      0.3e-6,
				SupportsCacheBreakdown:      true,
				CacheCreation5mPrice:        4e-6,
				CacheCreation1hPrice:        5e-6,
				LongContextInputThreshold:   272000,
				LongContextInputMultiplier:  2.0,
				LongContextOutputMultiplier: 1.5,
			},
		},
	}

	// InputTokens + CacheReadTokens = 1000 + 300000 = 301000 > 272000 阈值
	tokens := UsageTokens{
		InputTokens:           1000,
		CacheReadTokens:       300000,
		CacheCreation5mTokens: 8000,
		CacheCreation1hTokens: 4000,
		OutputTokens:          1000,
	}

	cost, err := svc.CalculateCost("claude-sonnet-4", tokens, 1.0)
	require.NoError(t, err)

	expected5m := float64(tokens.CacheCreation5mTokens) * 4e-6 * 2.0
	expected1h := float64(tokens.CacheCreation1hTokens) * 5e-6 * 2.0
	require.InDelta(t, expected5m+expected1h, cost.CacheCreationCost, 1e-10,
		"both 5m and 1h cache_creation prices should be scaled by LongContextInputMultiplier")
}

func TestGetFallbackPricing_FamilyMatching(t *testing.T) {
	svc := newTestBillingService()

	floatPtr := func(v float64) *float64 { return &v }

	// expectedOutput / expectedCacheRead 为 nil 时跳过该字段断言（保持与原有用例兼容）。
	tests := []struct {
		name              string
		model             string
		expectedInput     float64
		expectedOutput    *float64
		expectedCacheRead *float64
		expectNilPricing  bool
	}{
		{name: "empty model", model: "   ", expectNilPricing: true},
		{name: "claude opus 4.6", model: "claude-opus-4.6-20260201", expectedInput: 5e-6},
		{name: "claude opus 4.5 alt separator", model: "claude-opus-4-5-20260101", expectedInput: 5e-6},
		{name: "claude generic model fallback sonnet", model: "claude-foo-bar", expectedInput: 3e-6},
		{name: "gemini explicit fallback", model: "gemini-3-1-pro", expectedInput: 2e-6},
		{name: "gemini unknown no fallback", model: "gemini-2.0-pro", expectNilPricing: true},
		{name: "openai gpt5.4", model: "gpt-5.4", expectedInput: 2.5e-6},
		{name: "openai gpt5.4 mini", model: "gpt-5.4-mini", expectedInput: 7.5e-7},
		{name: "openai gpt5.3 codex", model: "gpt-5.3-codex", expectedInput: 1.5e-6},
		{name: "openai gpt5.3 codex spark", model: "gpt-5.3-codex-spark", expectedInput: 1.5e-6},
		{name: "openai legacy gpt5.1 falls back to gpt5.4", model: "gpt-5.1", expectedInput: 2.5e-6},
		{name: "openai legacy gpt5.1 codex falls back to gpt5.3 codex", model: "gpt-5.1-codex", expectedInput: 1.5e-6},
		{name: "openai legacy codex mini latest falls back to gpt5.3 codex", model: "codex-mini-latest", expectedInput: 1.5e-6},
		{name: "openai unknown no fallback", model: "gpt-unknown-model", expectNilPricing: true},
		{
			name:              "deepseek v4 pro",
			model:             "deepseek-v4-pro",
			expectedInput:     6.6e-7,
			expectedOutput:    floatPtr(1.98e-6),
			expectedCacheRead: floatPtr(2.2e-8),
		},
		{
			name:              "deepseek v4 flash",
			model:             "deepseek-v4-flash",
			expectedInput:     1.5e-7,
			expectedOutput:    floatPtr(6e-7),
			expectedCacheRead: floatPtr(3e-9),
		},
		{
			// deepseek-flash（= V4.1-Flash 新名）经前缀兜底同样命中 flash 价卡。
			name:              "deepseek flash v41 name maps to flash",
			model:             "deepseek-flash",
			expectedInput:     1.5e-7,
			expectedOutput:    floatPtr(6e-7),
			expectedCacheRead: floatPtr(3e-9),
		},
		{
			name:              "deepseek v4 flash vision exp",
			model:             "deepseek-v4-flash-vision-exp",
			expectedInput:     1.5e-7,
			expectedOutput:    floatPtr(6e-7),
			expectedCacheRead: floatPtr(3e-9),
		},
		{
			// deepseek-chat / deepseek-reasoner 已停止服务，统一按 flash 价兜底。
			name:              "deepseek chat discontinued maps to flash",
			model:             "deepseek-chat",
			expectedInput:     1.5e-7,
			expectedOutput:    floatPtr(6e-7),
			expectedCacheRead: floatPtr(3e-9),
		},
		{
			name:              "deepseek reasoner discontinued maps to flash",
			model:             "deepseek-reasoner",
			expectedInput:     1.5e-7,
			expectedOutput:    floatPtr(6e-7),
			expectedCacheRead: floatPtr(3e-9),
		},
		{
			name:              "unknown deepseek maps to flash",
			model:             "deepseek-foo",
			expectedInput:     1.5e-7,
			expectedOutput:    floatPtr(6e-7),
			expectedCacheRead: floatPtr(3e-9),
		},

		// ---- 智谱 GLM（z.ai USD 口径）----
		{
			name:              "glm 5.4 flagship",
			model:             "glm-5.4",
			expectedInput:     1.4e-6,
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 5.4 uppercase",
			model:             "GLM-5.4",
			expectedInput:     1.4e-6,
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 5.3 flagship",
			model:             "glm-5.3",
			expectedInput:     1.4e-6,
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 5.3 flashx",
			model:             "glm-5.3-flashx",
			expectedInput:     0.37e-6,
			expectedOutput:    floatPtr(1.25e-6),
			expectedCacheRead: floatPtr(0.075e-6),
		},
		{
			name:              "glm 5.3 flash",
			model:             "glm-5.3-flash",
			expectedInput:     0.15e-6,
			expectedOutput:    floatPtr(0.5e-6),
			expectedCacheRead: floatPtr(0.03e-6),
		},
		{
			name:              "glm 5.2 flagship",
			model:             "glm-5.2",
			expectedInput:     1.4e-6,
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 5.1 flagship",
			model:             "glm-5.1",
			expectedInput:     1.4e-6,
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 5 base",
			model:             "glm-5",
			expectedInput:     1e-6,
			expectedOutput:    floatPtr(3.2e-6),
			expectedCacheRead: floatPtr(0.2e-6),
		},
		{
			name:              "glm 5 turbo",
			model:             "glm-5-turbo",
			expectedInput:     1.2e-6,
			expectedOutput:    floatPtr(4e-6),
			expectedCacheRead: floatPtr(0.24e-6),
		},
		{
			name:              "glm 4.7",
			model:             "glm-4.7",
			expectedInput:     0.6e-6,
			expectedOutput:    floatPtr(2.2e-6),
			expectedCacheRead: floatPtr(0.11e-6),
		},
		{
			name:              "glm 4.6",
			model:             "glm-4.6",
			expectedInput:     0.6e-6,
			expectedOutput:    floatPtr(2.2e-6),
			expectedCacheRead: floatPtr(0.11e-6),
		},
		{
			name:              "glm 4.5",
			model:             "glm-4.5",
			expectedInput:     0.6e-6,
			expectedOutput:    floatPtr(2.2e-6),
			expectedCacheRead: floatPtr(0.11e-6),
		},
		{
			name:              "glm 4.5-x premium",
			model:             "glm-4.5-x",
			expectedInput:     2.2e-6,
			expectedOutput:    floatPtr(8.9e-6),
			expectedCacheRead: floatPtr(0.45e-6),
		},
		{
			name:              "glm 4.5-air lightweight",
			model:             "glm-4.5-air",
			expectedInput:     0.2e-6,
			expectedOutput:    floatPtr(1.1e-6),
			expectedCacheRead: floatPtr(0.03e-6),
		},
		{
			name:              "glm 4.7-flashx",
			model:             "glm-4.7-flashx",
			expectedInput:     0.07e-6,
			expectedOutput:    floatPtr(0.4e-6),
			expectedCacheRead: floatPtr(0.01e-6),
		},
		{
			name:              "glm 4.5-flash free tier",
			model:             "glm-4.5-flash",
			expectedInput:     0, // Free tier on z.ai
			expectedOutput:    floatPtr(0),
			expectedCacheRead: floatPtr(0),
		},
		{
			name:              "glm 4.7-flash free tier",
			model:             "glm-4.7-flash",
			expectedInput:     0,
			expectedOutput:    floatPtr(0),
			expectedCacheRead: floatPtr(0),
		},
		{
			name:           "glm 4-32b legacy",
			model:          "glm-4-32b-0414-128k",
			expectedInput:  0.1e-6,
			expectedOutput: floatPtr(0.1e-6),
		},
		// 关键：5.1 / 5.2 / 5.3 / 5.4 必须先于 5 匹配（避免被 glm-5 抢走）
		{
			name:              "glm 5.4 vs glm 5 ordering (verbatim 5.4)",
			model:             "glm-5.4",
			expectedInput:     1.4e-6, // = glm-5.4 价格（不是 glm-5 的 1e-6）
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 5.3-flash vs glm 5.3 ordering (verbatim 5.3-flash)",
			model:             "glm-5.3-flash",
			expectedInput:     0.15e-6, // = glm-5.3-flash 价格（不是 glm-5.3 的 1.4e-6，更不是 glm-5 的 1e-6）
			expectedOutput:    floatPtr(0.5e-6),
			expectedCacheRead: floatPtr(0.03e-6),
		},
		{
			name:              "glm 5.3 flashx vs flash ordering",
			model:             "GLM-5.3-FlashX",
			expectedInput:     0.37e-6, // = glm-5.3-flashx 价格（不是 glm-5.3-flash 的 0.15e-6，更不是 glm-5 的 1e-6）
			expectedOutput:    floatPtr(1.25e-6),
			expectedCacheRead: floatPtr(0.075e-6),
		},
		{
			name:              "glm 5.3 flash no space alias stays flash",
			model:             "glm-5.3flash",
			expectedInput:     0.15e-6, // 无空格别名仍解析为 glm-5.3-flash，不得被新分支抢走
			expectedOutput:    floatPtr(0.5e-6),
			expectedCacheRead: floatPtr(0.03e-6),
		},
		{
			name:              "glm 5.3 vs glm 5 ordering (verbatim 5.3)",
			model:             "glm-5.3",
			expectedInput:     1.4e-6, // = glm-5.3 价格（不是 glm-5 的 1e-6）
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 5.1 vs glm 5 ordering (verbatim 5.1)",
			model:             "glm-5.1",
			expectedInput:     1.4e-6, // = glm-5.1 价格
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 5.2 vs glm 5 ordering (verbatim 5.2)",
			model:             "glm-5.2",
			expectedInput:     1.4e-6, // = glm-5.2 价格（不是 glm-5 的 1e-6）
			expectedOutput:    floatPtr(4.4e-6),
			expectedCacheRead: floatPtr(0.26e-6),
		},
		{
			name:              "glm 4.5-air vs glm 4.5 ordering",
			model:             "glm-4.5-air",
			expectedInput:     0.2e-6, // = glm-4.5-air 价格（不是 glm-4.5 的 0.6e-6）
			expectedOutput:    floatPtr(1.1e-6),
			expectedCacheRead: floatPtr(0.03e-6),
		},

		// ---- 月之暗面 Kimi ----
		{
			name:              "kimi k3 flagship",
			model:             "kimi-k3",
			expectedInput:     3e-6,
			expectedOutput:    floatPtr(15e-6),
			expectedCacheRead: floatPtr(0.30e-6),
		},
		{
			name:              "kimi code bare alias k3",
			model:             "k3",
			expectedInput:     3e-6,
			expectedOutput:    floatPtr(15e-6),
			expectedCacheRead: floatPtr(0.30e-6),
		},
		{
			name:              "kimi code bare alias k3-256k",
			model:             "k3-256k",
			expectedInput:     3e-6,
			expectedOutput:    floatPtr(15e-6),
			expectedCacheRead: floatPtr(0.30e-6),
		},
		{
			name:              "kimi k3 path suffix moonshot",
			model:             "moonshot/kimi-k3",
			expectedInput:     3e-6,
			expectedOutput:    floatPtr(15e-6),
			expectedCacheRead: floatPtr(0.30e-6),
		},
		{
			name:              "kimi code bare path suffix",
			model:             "kimi-code/k3",
			expectedInput:     3e-6,
			expectedOutput:    floatPtr(15e-6),
			expectedCacheRead: floatPtr(0.30e-6),
		},
		{
			name:              "kimi k2.6 flagship",
			model:             "kimi-k2.6",
			expectedInput:     0.95e-6,
			expectedOutput:    floatPtr(4e-6),
			expectedCacheRead: floatPtr(0.16e-6),
		},
		{
			name:              "kimi for coding explicit alias",
			model:             "kimi-for-coding",
			expectedInput:     0.95e-6,
			expectedOutput:    floatPtr(4e-6),
			expectedCacheRead: floatPtr(0.15e-6),
		},
		{
			name:              "kimi k2.5",
			model:             "kimi-k2.5",
			expectedInput:     0.60e-6,
			expectedOutput:    floatPtr(3e-6),
			expectedCacheRead: floatPtr(0.098e-6),
		},
		{
			name:              "kimi k2-thinking",
			model:             "kimi-k2-thinking",
			expectedInput:     0.56e-6,
			expectedOutput:    floatPtr(2.24e-6),
			expectedCacheRead: floatPtr(0.14e-6),
		},
		{
			name:              "kimi k2 base",
			model:             "kimi-k2",
			expectedInput:     0.56e-6,
			expectedOutput:    floatPtr(2.24e-6),
			expectedCacheRead: floatPtr(0.14e-6),
		},
		// 关键：k2.6 / k2.5 / k2-thinking 必须先于 k2 匹配
		{
			name:              "kimi k2.6 vs k2 ordering",
			model:             "kimi-k2.6",
			expectedInput:     0.95e-6, // = k2.6 不是 k2 的 0.56e-6
			expectedOutput:    floatPtr(4e-6),
			expectedCacheRead: floatPtr(0.16e-6),
		},
		{
			name:              "kimi k2 thinking hyphenated variant",
			model:             "kimi-k2-thinking-preview",
			expectedInput:     0.56e-6,
			expectedOutput:    floatPtr(2.24e-6),
			expectedCacheRead: floatPtr(0.14e-6),
		},

		// ---- MiniMax M 系列 ----
		{
			name:              "minimax m3",
			model:             "minimax-m3",
			expectedInput:     0.60e-6,
			expectedOutput:    floatPtr(2.40e-6),
			expectedCacheRead: floatPtr(0.12e-6),
		},
		{
			name:              "minimax m3 long ctx boundary keep standard tier",
			model:             "minimax-m3-long", // 仍按 standard tier (≤512K)
			expectedInput:     0.60e-6,
			expectedOutput:    floatPtr(2.40e-6),
			expectedCacheRead: floatPtr(0.12e-6),
		},
		{
			name:              "minimax m2.7",
			model:             "minimax-m2.7",
			expectedInput:     0.30e-6,
			expectedOutput:    floatPtr(1.20e-6),
			expectedCacheRead: floatPtr(0.06e-6),
		},
		{
			name:              "minimax m2.7 highspeed",
			model:             "minimax-m2.7-highspeed",
			expectedInput:     0.60e-6,
			expectedOutput:    floatPtr(2.40e-6),
			expectedCacheRead: floatPtr(0.06e-6),
		},
		{
			name:              "minimax m2.5",
			model:             "minimax-m2.5",
			expectedInput:     0.30e-6,
			expectedOutput:    floatPtr(1.20e-6),
			expectedCacheRead: floatPtr(0.03e-6),
		},
		{
			name:              "minimax m2 legacy",
			model:             "minimax-m2",
			expectedInput:     0.30e-6,
			expectedOutput:    floatPtr(1.20e-6),
			expectedCacheRead: floatPtr(0.03e-6),
		},

		// ---- 硅基流动 Qwen3-Embedding 系列（纯文本向量化，仅输入计费）----
		{
			name:           "qwen3 embedding 8b vendor prefix",
			model:          "Qwen/Qwen3-Embedding-8B",
			expectedInput:  0.04e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "qwen3 embedding 8b bare",
			model:          "qwen3-embedding-8b",
			expectedInput:  0.04e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "qwen3 embedding 4b vendor prefix",
			model:          "Qwen/Qwen3-Embedding-4B",
			expectedInput:  0.02e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "qwen3 embedding 0.6b vendor prefix",
			model:          "Qwen/Qwen3-Embedding-0.6B",
			expectedInput:  0.01e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "qwen3 embedding 0.6b dash alias",
			model:          "qwen3-embedding-0-6b",
			expectedInput:  0.01e-6,
			expectedOutput: floatPtr(0),
		},

		// ---- 硅基流动 Qwen3-Reranker 系列（文本重排序，仅输入计费）----
		{
			name:           "qwen3 reranker 8b vendor prefix",
			model:          "Qwen/Qwen3-Reranker-8B",
			expectedInput:  0.04e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "qwen3 reranker 8b bare",
			model:          "qwen3-reranker-8b",
			expectedInput:  0.04e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "qwen3 reranker 4b vendor prefix",
			model:          "Qwen/Qwen3-Reranker-4B",
			expectedInput:  0.02e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "qwen3 reranker 0.6b vendor prefix",
			model:          "Qwen/Qwen3-Reranker-0.6B",
			expectedInput:  0.01e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "qwen3 reranker 0.6b dash alias",
			model:          "qwen3-reranker-0-6b",
			expectedInput:  0.01e-6,
			expectedOutput: floatPtr(0),
		},

		// ---- 阿里百炼 文本重排序（text-rerank）----
		{
			name:           "bailian text rerank input only",
			model:          "qwen3.7-text-rerank",
			expectedInput:  0.069e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "bailian text rerank dash alias",
			model:          "Qwen3-7-Text-Rerank",
			expectedInput:  0.069e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "bailian text rerank versioned alias",
			model:          "qwen3.7-text-rerank-2026-01-15",
			expectedInput:  0.069e-6,
			expectedOutput: floatPtr(0),
		},

		// ---- 阿里百炼 文本向量化（text-embedding）----
		{
			name:           "bailian text embedding input only",
			model:          "qwen3.7-text-embedding",
			expectedInput:  0.069e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "bailian text embedding dash alias",
			model:          "Qwen3-7-Text-Embedding",
			expectedInput:  0.069e-6,
			expectedOutput: floatPtr(0),
		},
		{
			// 关键：flash 名含标准版子串，须命中 flash 价而非标准价（most-specific-first）。
			name:           "bailian text embedding flash input only",
			model:          "qwen3.7-text-embedding-flash",
			expectedInput:  0.01736e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:           "bailian text embedding flash versioned alias",
			model:          "qwen3.7-text-embedding-flash-2026-01-15",
			expectedInput:  0.01736e-6,
			expectedOutput: floatPtr(0),
		},

		// ---- 火山方舟 豆包 Embedding（多模态向量化）----
		{
			name:           "doubao embedding vision text rate",
			model:          "doubao-embedding-vision",
			expectedInput:  0.098e-6,
			expectedOutput: floatPtr(0),
		},
		{
			name:          "doubao embedding vision versioned alias",
			model:         "doubao-embedding-vision-251215",
			expectedInput: 0.098e-6,
		},

		// ---- 负向用例 ----
		{name: "qwen unknown no fallback", model: "qwen-max", expectNilPricing: true},
		// qwen3-embedding 仅白名单 8b / 4b / 0.6b 三个官方档位；未知档位不回退。
		{name: "qwen3 embedding unknown size no fallback", model: "Qwen/Qwen3-Embedding-2B", expectNilPricing: true},
		// qwen3-reranker 同样仅白名单 8b / 4b / 0.6b；qwen3-vl-reranker-8b 与 bge-reranker 不在白名单，不回退。
		{name: "qwen3 reranker unknown size no fallback", model: "Qwen/Qwen3-Reranker-2B", expectNilPricing: true},
		// doubao-pro / doubao-embedding（纯文本）不在白名单，不回退；仅 doubao-embedding-vision 显式命中。
		{name: "doubao unknown no fallback", model: "doubao-pro", expectNilPricing: true},
		{name: "doubao text embedding no fallback", model: "doubao-embedding-text-240515", expectNilPricing: true},
		{name: "hunyuan unknown no fallback", model: "hunyuan-t1", expectNilPricing: true},
		{name: "moonshot v1 not covered", model: "moonshot-v1-8k", expectNilPricing: true},
		// bare k3 仅精确/后缀匹配：相似未知型号不得因含 "k3" 误命中。
		{name: "k3-like unknown no fallback", model: "foo-k3-bar", expectNilPricing: true},
		// 路径最后一段不是 /k3：foo-k3 不得因 HasSuffix("/k3") 或 Contains 误命中。
		{name: "path segment not bare k3 no fallback", model: "vendor/foo-k3", expectNilPricing: true},
		// kimi-k3 非 Contains：kimi-k30 / 内嵌 foo-kimi-k3-bar 不得误命中。
		{name: "kimi-k30 unknown no fallback", model: "kimi-k30", expectNilPricing: true},
		{name: "embedded kimi-k3 unknown no fallback", model: "foo-kimi-k3-bar", expectNilPricing: true},
		// kimi-k3[1m] 是 Claude Code 上下文选择语法，不是 Kimi API 模型 ID，不命中 fallback。
		{name: "kimi-k3[1m] not an API model id no fallback", model: "kimi-k3[1m]", expectNilPricing: true},
		{name: "path kimi-k3[1m] not an API model id no fallback", model: "moonshot/kimi-k3[1m]", expectNilPricing: true},
		// kimi-k2-0905 / kimi-k2-0711 官方未公布独立价，走 kimi-k2 隐性回退（接受）——
		// 如未来官方公布独立价，需在 getFallbackPricing 加显式分支。
		{
			name:              "kimi k2-0905-preview implicit fallback to k2",
			model:             "kimi-k2-0905-preview",
			expectedInput:     0.56e-6,
			expectedOutput:    floatPtr(2.24e-6),
			expectedCacheRead: floatPtr(0.14e-6),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pricing := svc.getFallbackPricing(tt.model)
			if tt.expectNilPricing {
				require.Nil(t, pricing)
				return
			}
			require.NotNil(t, pricing)
			require.InDelta(t, tt.expectedInput, pricing.InputPricePerToken, 1e-12)
			if tt.expectedOutput != nil {
				require.InDelta(t, *tt.expectedOutput, pricing.OutputPricePerToken, 1e-12,
					"OutputPricePerToken mismatch for %s", tt.model)
			}
			if tt.expectedCacheRead != nil {
				require.InDelta(t, *tt.expectedCacheRead, pricing.CacheReadPricePerToken, 1e-14,
					"CacheReadPricePerToken mismatch for %s", tt.model)
			}
		})
	}
}

// 硅基流动 Qwen3-Embedding 系列（纯文本向量化）：只按输入计费，输出价为 0。
// 验证 GetModelPricing 能解出带厂商前缀 / 裸名 / 0.6B 连字符别名的拼法。
func TestGetModelPricing_Qwen3EmbeddingFallback(t *testing.T) {
	svc := newTestBillingService()

	tests := []struct {
		model string
		input float64
	}{
		{model: "Qwen/Qwen3-Embedding-8B", input: 0.04e-6},
		{model: "qwen3-embedding-8b", input: 0.04e-6},
		{model: "Qwen/Qwen3-Embedding-4B", input: 0.02e-6},
		{model: "Qwen/Qwen3-Embedding-0.6B", input: 0.01e-6},
		{model: "qwen3-embedding-0-6b", input: 0.01e-6},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			pricing, err := svc.GetModelPricing(tt.model)
			require.NoError(t, err, "model %s should resolve fallback pricing", tt.model)
			require.NotNil(t, pricing)
			require.InDelta(t, tt.input, pricing.InputPricePerToken, 1e-12, "input rate for %s", tt.model)
			require.Zero(t, pricing.OutputPricePerToken, "embedding has no output cost for %s", tt.model)
		})
	}
}

// 硅基流动 Qwen3-Reranker 系列（文本重排序）：只按输入计费，输出价为 0。
// 验证 GetModelPricing 能解出带厂商前缀 / 裸名 / 0.6B 连字符别名的拼法。
func TestGetModelPricing_Qwen3RerankerFallback(t *testing.T) {
	svc := newTestBillingService()

	tests := []struct {
		model string
		input float64
	}{
		{model: "Qwen/Qwen3-Reranker-8B", input: 0.04e-6},
		{model: "qwen3-reranker-8b", input: 0.04e-6},
		{model: "Qwen/Qwen3-Reranker-4B", input: 0.02e-6},
		{model: "Qwen/Qwen3-Reranker-0.6B", input: 0.01e-6},
		{model: "qwen3-reranker-0-6b", input: 0.01e-6},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			pricing, err := svc.GetModelPricing(tt.model)
			require.NoError(t, err, "model %s should resolve fallback pricing", tt.model)
			require.NotNil(t, pricing)
			require.InDelta(t, tt.input, pricing.InputPricePerToken, 1e-12, "input rate for %s", tt.model)
			require.Zero(t, pricing.OutputPricePerToken, "rerank has no output cost for %s", tt.model)
		})
	}
}

// doubao-embedding-vision 是首个图文不同价的 embedding：文本 ¥0.7/MTok、图片 ¥1.8/MTok。
// 验证回退表同时携带文本与图片两档单价，且能被带版本后缀 / 大小写别名命中。
func TestGetModelPricing_DoubaoEmbeddingVisionImageInputRate(t *testing.T) {
	svc := newTestBillingService()

	for _, model := range []string{
		"doubao-embedding-vision",
		"doubao-embedding-vision-251215",
		"Doubao-Embedding-Vision",
	} {
		pricing, err := svc.GetModelPricing(model)
		require.NoError(t, err, "model %s should resolve fallback pricing", model)
		require.NotNil(t, pricing)
		require.InDelta(t, 0.098e-6, pricing.InputPricePerToken, 1e-12, "text input rate for %s", model)
		require.InDelta(t, 0.252e-6, pricing.ImageInputPricePerToken, 1e-12, "image input rate for %s", model)
		require.Zero(t, pricing.OutputPricePerToken, "embedding has no output cost for %s", model)
	}
}

// 验证双档计费：InputCost = 文本token×文本价（不含图片），ImageInputCost = 图片token×图片价；
// 且 ImageInputTokens=0 时走原单价路径，ImageInputTokens>InputTokens 时不负计文本。
func TestCalculateCost_DoubaoEmbeddingVisionDifferentialInput(t *testing.T) {
	svc := newTestBillingService()

	// 图文混合：prompt_tokens=1340，其中 image_tokens=28、text_tokens=1312。
	mixed := UsageTokens{InputTokens: 1340, ImageInputTokens: 28}
	cost, err := svc.CalculateCost("doubao-embedding-vision", mixed, 1.0)
	require.NoError(t, err)
	wantText := float64(1312) * 0.098e-6
	wantImage := float64(28) * 0.252e-6
	require.InDelta(t, wantText, cost.InputCost, 1e-15, "InputCost 仅计文本输入")
	require.InDelta(t, wantImage, cost.ImageInputCost, 1e-15, "ImageInputCost 单独计图片输入")
	require.InDelta(t, wantText+wantImage, cost.TotalCost, 1e-15, "TotalCost 口径不变")
	require.Zero(t, cost.OutputCost)

	// 纯文本：全部按文本档计费，与原单价路径一致，无图片输入费用。
	textOnly := UsageTokens{InputTokens: 1340}
	costText, err := svc.CalculateCost("doubao-embedding-vision", textOnly, 1.0)
	require.NoError(t, err)
	require.InDelta(t, float64(1340)*0.098e-6, costText.InputCost, 1e-15)
	require.Zero(t, costText.ImageInputCost)

	// 健壮性：ImageInputTokens 超过 InputTokens 时，文本置 0、计费 token 不超过 InputTokens。
	weird := UsageTokens{InputTokens: 10, ImageInputTokens: 50}
	costWeird, err := svc.CalculateCost("doubao-embedding-vision", weird, 1.0)
	require.NoError(t, err)
	require.Zero(t, costWeird.InputCost, "全为图片输入时文本费用为 0")
	require.InDelta(t, float64(10)*0.252e-6, costWeird.ImageInputCost, 1e-15)
	require.InDelta(t, float64(10)*0.252e-6, costWeird.TotalCost, 1e-15)
}

// 复现 issue #4386：gpt-image-2 /v1/images/edits 带 1 张输入图。
// 上游 usage：input_tokens=371（image_tokens=352 + text_tokens=19），
// output_tokens=439（全部图片输出）。官方定价：文本输入 $5/1M、图片输入 $8/1M、
// 文本输出 $10/1M、图片输出 $30/1M。修复前图片输入被并入文本价，单次偏低 ~6.6%。
func TestComputeTokenBreakdown_GptImage2ImageEditIssue4386(t *testing.T) {
	svc := newTestBillingService()

	pricing := &ModelPricing{
		InputPricePerToken:       5e-6,
		ImageInputPricePerToken:  8e-6,
		OutputPricePerToken:      10e-6,
		ImageOutputPricePerToken: 30e-6,
		ImageOutputPriceExplicit: true,
	}
	tokens := UsageTokens{
		InputTokens:       371,
		ImageInputTokens:  352,
		OutputTokens:      439,
		ImageOutputTokens: 439,
	}

	cost := svc.computeTokenBreakdown(pricing, tokens, 1.0, "", false)

	wantTextInput := float64(19) * 5e-6     // 0.000095
	wantImageInput := float64(352) * 8e-6   // 0.002816
	wantImageOutput := float64(439) * 30e-6 // 0.013170
	require.InDelta(t, wantTextInput, cost.InputCost, 1e-15, "InputCost 仅含文本输入")
	require.InDelta(t, wantImageInput, cost.ImageInputCost, 1e-15, "图片输入按 $8/1M 独立计费")
	require.Zero(t, cost.OutputCost, "输出全部为图片，文本输出费用为 0")
	require.InDelta(t, wantImageOutput, cost.ImageOutputCost, 1e-15)
	require.InDelta(t, 0.016081, cost.TotalCost, 1e-9, "总额应为 $0.016081（修复前为 $0.015025）")
}
func TestCalculateImageCost(t *testing.T) {
	svc := newTestBillingService()

	price := 0.134
	cfg := &ImagePriceConfig{Price1K: &price}
	cost := svc.CalculateImageCost("gpt-image-1", "1K", 3, cfg, 1.0)

	require.InDelta(t, 0.134*3, cost.TotalCost, 1e-10)
	require.InDelta(t, 0.134*3, cost.ActualCost, 1e-10)
}

func TestCalculateVideoCostUsesSeparateConfig(t *testing.T) {
	svc := newTestBillingService()

	imagePrice := 0.4
	videoPrice := 0.08
	imageCost := svc.CalculateImageCost("grok-imagine-video", "2K", 1, &ImagePriceConfig{Price2K: &imagePrice}, 1.0)
	videoCost := svc.CalculateVideoCost("grok-imagine-video", "480p", 1, 10, &VideoPriceConfig{Price480P: &videoPrice}, 0.5)

	require.InDelta(t, 0.4, imageCost.TotalCost, 1e-10)
	require.InDelta(t, 0.8, videoCost.TotalCost, 1e-10)
	require.InDelta(t, 0.4, videoCost.ActualCost, 1e-10)
	require.Equal(t, string(BillingModeVideo), videoCost.BillingMode)
}

func TestCalculateVideoCostBillsPerSecond(t *testing.T) {
	svc := newTestBillingService()

	oneSecond := svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 1, nil, 1.0)
	fifteenSeconds := svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 15, nil, 1.0)
	// duration <=0 时按上游默认 8 秒计费，超出上限按 15 秒收敛。
	defaultDuration := svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 0, nil, 1.0)
	clampedDuration := svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 999, nil, 1.0)

	require.InDelta(t, 0.07, oneSecond.TotalCost, 1e-10)
	require.InDelta(t, 0.07*15, fifteenSeconds.TotalCost, 1e-10)
	require.InDelta(t, 0.07*8, defaultDuration.TotalCost, 1e-10)
	require.InDelta(t, 0.07*15, clampedDuration.TotalCost, 1e-10)
}

func TestCalculateGrokImagineImageCostUsesDefaultRateCard(t *testing.T) {
	svc := newTestBillingService()

	standard1K := svc.CalculateImageCost("grok-imagine-image", "1K", 1, nil, 1.0)
	standard2K := svc.CalculateImageCost("grok-imagine-image", "2K", 1, nil, 1.0)
	quality1K := svc.CalculateImageCost("grok-imagine-image-quality", "1K", 1, nil, 1.0)
	quality2K := svc.CalculateImageCost("grok-imagine-image-quality", "2K", 1, nil, 1.0)

	require.InDelta(t, 0.02, standard1K.TotalCost, 1e-10)
	require.InDelta(t, 0.02, standard2K.TotalCost, 1e-10)
	require.InDelta(t, 0.05, quality1K.TotalCost, 1e-10)
	require.InDelta(t, 0.07, quality2K.TotalCost, 1e-10)
}

func TestCalculateGrokImagineVideoCostUsesDefaultRateCard(t *testing.T) {
	svc := newTestBillingService()

	// 默认价目为 xAI 官方每秒价格，按 1 秒时长验证每秒单价。
	standard480P := svc.CalculateVideoCost("grok-imagine-video", "480p", 1, 1, nil, 1.0)
	standard720P := svc.CalculateVideoCost("grok-imagine-video", "720p", 1, 1, nil, 1.0)
	video15_480P := svc.CalculateVideoCost("grok-imagine-video-1.5", "480p", 1, 1, nil, 1.0)
	video15_720P := svc.CalculateVideoCost("grok-imagine-video-1.5", "720p", 1, 1, nil, 1.0)
	video15_1080P := svc.CalculateVideoCost("grok-imagine-video-1.5", "1080p", 1, 1, nil, 1.0)

	require.InDelta(t, 0.05, standard480P.TotalCost, 1e-10)
	require.InDelta(t, 0.07, standard720P.TotalCost, 1e-10)
	require.InDelta(t, 0.08, video15_480P.TotalCost, 1e-10)
	require.InDelta(t, 0.14, video15_720P.TotalCost, 1e-10)
	require.InDelta(t, 0.25, video15_1080P.TotalCost, 1e-10)
}

func TestIsModelSupported(t *testing.T) {
	svc := newTestBillingService()

	require.True(t, svc.IsModelSupported("claude-sonnet-4"))
	require.True(t, svc.IsModelSupported("Claude-Opus-4.5"))
	require.True(t, svc.IsModelSupported("claude-3-haiku"))
	require.False(t, svc.IsModelSupported("gpt-4o"))
	require.False(t, svc.IsModelSupported("gemini-pro"))
}

func TestCalculateCost_ZeroTokens(t *testing.T) {
	svc := newTestBillingService()

	cost, err := svc.CalculateCost("claude-sonnet-4", UsageTokens{}, 1.0)
	require.NoError(t, err)
	require.Equal(t, 0.0, cost.TotalCost)
	require.Equal(t, 0.0, cost.ActualCost)
}

func TestCalculateCostWithConfig(t *testing.T) {
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1.5
	svc := NewBillingService(cfg, nil)

	tokens := UsageTokens{InputTokens: 1000, OutputTokens: 500}
	cost, err := svc.CalculateCostWithConfig("claude-sonnet-4", tokens)
	require.NoError(t, err)

	expected, _ := svc.CalculateCost("claude-sonnet-4", tokens, 1.5)
	require.InDelta(t, expected.ActualCost, cost.ActualCost, 1e-10)
}

func TestCalculateCostWithConfig_ZeroMultiplier(t *testing.T) {
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 0
	svc := NewBillingService(cfg, nil)

	tokens := UsageTokens{InputTokens: 1000}
	cost, err := svc.CalculateCostWithConfig("claude-sonnet-4", tokens)
	require.NoError(t, err)

	// 倍率 <=0 时默认 1.0
	expected, _ := svc.CalculateCost("claude-sonnet-4", tokens, 1.0)
	require.InDelta(t, expected.ActualCost, cost.ActualCost, 1e-10)
}

func TestGetEstimatedCost(t *testing.T) {
	svc := newTestBillingService()

	est, err := svc.GetEstimatedCost("claude-sonnet-4", 1000, 500)
	require.NoError(t, err)
	require.True(t, est > 0)
}

func TestListSupportedModels(t *testing.T) {
	svc := newTestBillingService()

	models := svc.ListSupportedModels()
	require.NotEmpty(t, models)
	require.GreaterOrEqual(t, len(models), 6)
}

func TestGetPricingServiceStatus_NilService(t *testing.T) {
	svc := newTestBillingService()

	status := svc.GetPricingServiceStatus()
	require.NotNil(t, status)
	require.Equal(t, "using fallback", status["last_updated"])
}

func TestForceUpdatePricing_NilService(t *testing.T) {
	svc := newTestBillingService()

	err := svc.ForceUpdatePricing()
	require.Error(t, err)
	require.Contains(t, err.Error(), "not initialized")
}

func TestGetModelPricing_Grok45OfficialFallback(t *testing.T) {
	svc := newTestBillingService()

	for _, model := range []string{"grok-4.5", "grok-4.5-latest"} {
		model := model
		t.Run(model, func(t *testing.T) {
			pricing, err := svc.GetModelPricing(model)
			require.NoError(t, err)
			require.InDelta(t, 2e-6, pricing.InputPricePerToken, 1e-12)
			require.InDelta(t, 6e-6, pricing.OutputPricePerToken, 1e-12)
			require.InDelta(t, 0.3e-6, pricing.CacheReadPricePerToken, 1e-12)
			require.False(t, pricing.SupportsCacheBreakdown)
		})
	}
}

func TestGetModelPricing_GrokBareAliasesUseGrok46(t *testing.T) {
	svc := newTestBillingService()
	for _, model := range []string{"grok", "grok-latest"} {
		pricing, err := svc.GetModelPricing(model)
		require.NoError(t, err)
		require.InDelta(t, 2e-6, pricing.InputPricePerToken, 1e-12)
		require.InDelta(t, 0.5e-6, pricing.CacheReadPricePerToken, 1e-12)
		require.InDelta(t, 6e-6, pricing.OutputPricePerToken, 1e-12)
	}
}

func TestGetModelPricing_Grok46OfficialFallback(t *testing.T) {
	svc := newTestBillingService()

	for _, model := range []string{"grok-4.6", "grok-4.6-latest"} {
		model := model
		t.Run(model, func(t *testing.T) {
			pricing, err := svc.GetModelPricing(model)
			require.NoError(t, err)
			require.InDelta(t, 2e-6, pricing.InputPricePerToken, 1e-12)
			require.InDelta(t, 6e-6, pricing.OutputPricePerToken, 1e-12)
			require.InDelta(t, 0.5e-6, pricing.CacheReadPricePerToken, 1e-12)
			require.Equal(t, 200000, pricing.LongContextInputThreshold)
			require.InDelta(t, 2.0, pricing.LongContextInputMultiplier, 1e-12)
			require.InDelta(t, 2.0, pricing.LongContextOutputMultiplier, 1e-12)
			require.False(t, pricing.SupportsCacheBreakdown)
		})
	}
}

func TestGetModelPricing_Grok47OfficialFallback(t *testing.T) {
	svc := newTestBillingService()

	for _, model := range []string{"grok-4.7", "grok-4.7-latest"} {
		model := model
		t.Run(model, func(t *testing.T) {
			pricing, err := svc.GetModelPricing(model)
			require.NoError(t, err)
			require.InDelta(t, 2e-6, pricing.InputPricePerToken, 1e-12)
			require.InDelta(t, 6e-6, pricing.OutputPricePerToken, 1e-12)
			require.InDelta(t, 0.5e-6, pricing.CacheReadPricePerToken, 1e-12)
			require.Equal(t, 200000, pricing.LongContextInputThreshold)
			require.InDelta(t, 2.0, pricing.LongContextInputMultiplier, 1e-12)
			require.InDelta(t, 2.0, pricing.LongContextOutputMultiplier, 1e-12)
			require.False(t, pricing.SupportsCacheBreakdown)
		})
	}
}

func TestGetModelPricing_Grok47FastOfficialFallback(t *testing.T) {
	svc := newTestBillingService()

	for _, model := range []string{"grok-4.7-fast", "grok-4.7-build-fast", "GROK-4.7-FAST"} {
		model := model
		t.Run(model, func(t *testing.T) {
			pricing, err := svc.GetModelPricing(model)
			require.NoError(t, err)
			require.InDelta(t, 4e-6, pricing.InputPricePerToken, 1e-12)
			require.InDelta(t, 12e-6, pricing.OutputPricePerToken, 1e-12)
			require.InDelta(t, 1e-6, pricing.CacheReadPricePerToken, 1e-12)
			require.Equal(t, 200000, pricing.LongContextInputThreshold)
			require.True(t, pricing.LongContextThresholdInclusive)
			require.InDelta(t, 1.5, pricing.LongContextInputMultiplier, 1e-12)
			require.InDelta(t, 1.5, pricing.LongContextOutputMultiplier, 1e-12)
			require.False(t, pricing.SupportsCacheBreakdown)
		})
	}
	require.True(t, svc.HasIdentifiedTokenPricing("grok-4.7-fast"))
}

// Issue #8119: Grok 4.7 Fast used to inherit the unknown-Grok card and bill at
// the standard grok-4.7 rate.
func TestCalculateCost_Grok47FastUsesFastCard(t *testing.T) {
	svc := newTestBillingService()

	short := UsageTokens{InputTokens: 100_000, CacheReadTokens: 50_000, OutputTokens: 10_000}
	standard, err := svc.CalculateCost("grok-4.7", short, 1)
	require.NoError(t, err)
	fast, err := svc.CalculateCost("grok-4.7-fast", short, 1)
	require.NoError(t, err)
	require.InDelta(t, 0.4, fast.InputCost, 1e-12)
	require.InDelta(t, 0.05, fast.CacheReadCost, 1e-12)
	require.InDelta(t, 0.12, fast.OutputCost, 1e-12)
	require.False(t, fast.LongContextBillingApplied)
	// Below 200k the Fast card is exactly twice the standard card.
	require.InDelta(t, standard.TotalCost*2, fast.TotalCost, 1e-12)

	// Reaching 200k prompt tokens moves the whole request to $6 / $1.50 / $18.
	long := UsageTokens{InputTokens: 150_000, CacheReadTokens: 50_000, OutputTokens: 10_000}
	standardLong, err := svc.CalculateCost("grok-4.7", long, 1)
	require.NoError(t, err)
	fastLong, err := svc.CalculateCost("grok-4.7-fast", long, 1)
	require.NoError(t, err)
	require.True(t, fastLong.LongContextBillingApplied)
	require.InDelta(t, 0.9, fastLong.InputCost, 1e-12)
	require.InDelta(t, 0.075, fastLong.CacheReadCost, 1e-12)
	require.InDelta(t, 0.18, fastLong.OutputCost, 1e-12)
	// Long-context Fast is 1.5x the standard long-context card.
	require.InDelta(t, standardLong.TotalCost*1.5, fastLong.TotalCost, 1e-12)
}

func TestGetModelPricing_GrokOfficialFamilyCards(t *testing.T) {
	svc := newTestBillingService()
	for _, tc := range []struct {
		model                 string
		input, cached, output float64
	}{
		{"grok-4.3", 1.25e-6, 0.2e-6, 2.5e-6},
		{"grok-4.20-0309-reasoning", 1.25e-6, 0.2e-6, 2.5e-6},
		{"grok-build-0.1", 1e-6, 0.2e-6, 2e-6},
	} {
		p, err := svc.GetModelPricing(tc.model)
		require.NoError(t, err, tc.model)
		require.InDelta(t, tc.input, p.InputPricePerToken, 1e-12)
		require.InDelta(t, tc.cached, p.CacheReadPricePerToken, 1e-12)
		require.InDelta(t, tc.output, p.OutputPricePerToken, 1e-12)
		require.Equal(t, 200000, p.LongContextInputThreshold)
	}
}

func TestCalculateCostUnified_GroupLongContextToggleUsesPresetLadder(t *testing.T) {
	svc := newTestBillingService()
	resolver := NewModelPricingResolver(nil, svc)
	tokens := UsageTokens{InputTokens: 250000, OutputTokens: 1000}

	off := &Group{LongContextPricingEnabled: false}
	disabled, err := svc.CalculateCostUnified(CostInput{
		Model: "grok-4.5", Group: off, Tokens: tokens, RateMultiplier: 1, Resolver: resolver,
	})
	require.NoError(t, err)

	on := &Group{LongContextPricingEnabled: true}
	enabled, err := svc.CalculateCostUnified(CostInput{
		Model: "grok-4.5", Group: on, Tokens: tokens, RateMultiplier: 1, Resolver: resolver,
	})
	require.NoError(t, err)

	require.False(t, disabled.LongContextBillingApplied)
	require.True(t, enabled.LongContextBillingApplied)
	require.InDelta(t, disabled.InputCost*2, enabled.InputCost, 1e-12)
	require.InDelta(t, disabled.OutputCost*2, enabled.OutputCost, 1e-12)
}

func TestGetModelPricing_UnknownGrokTextFallsBackToGrok46(t *testing.T) {
	svc := newTestBillingService()
	baseline, err := svc.GetModelPricing("grok-4.6")
	require.NoError(t, err)

	for _, model := range []string{"grok-5", "grok-5-latest", "x-ai/grok-7", "grok-4.7-beta"} {
		pricing, err := svc.GetModelPricing(model)
		require.NoError(t, err, "model %s", model)
		require.InDelta(t, baseline.InputPricePerToken, pricing.InputPricePerToken, 1e-12, model)
		require.InDelta(t, baseline.OutputPricePerToken, pricing.OutputPricePerToken, 1e-12, model)
		require.InDelta(t, baseline.CacheReadPricePerToken, pricing.CacheReadPricePerToken, 1e-12, model)
	}

	// Per-unit media ids must not inherit the text card just because they carry
	// a version number; they are billed by the image/video/audio paths instead.
	for _, model := range []string{"grok-2-image-1212", "grok-2-audio", "grok-5-video", "x-ai/grok-6-image"} {
		require.False(t, isGrokUnknownTextFamilyModel(model), "model %s", model)
	}
	// Multimodal chat models stay token billed.
	require.True(t, isGrokUnknownTextFamilyModel("grok-2-vision-1212"))

	for _, model := range []string{
		"grok-imagine-image-3.0",
		"grok-imagine-video-2",
		"grok-voice-latest",
		"grok-web-search",
		"grok-x-search",
		"grok-speech-1",
	} {
		_, err := svc.GetModelPricing(model)
		require.Error(t, err, "non-text grok family %s must not inherit grok-4.5 token rates", model)
		require.ErrorIs(t, err, ErrModelPricingUnavailable)
	}

	// Known cards stay on their own rate, not the 4.5 family floor.
	build, err := svc.GetModelPricing("grok-build-0.1")
	require.NoError(t, err)
	require.InDelta(t, 1e-6, build.InputPricePerToken, 1e-12)
}

func TestGetModelPricing_GrokCatalogFallbacks(t *testing.T) {
	svc := newTestBillingService()

	tests := []struct {
		name      string
		models    []string
		input     float64
		cacheRead float64
		output    float64
	}{
		{
			name: "Grok 4.3 family",
			models: []string{
				"grok-4.3",
				"grok-4.20-0309-reasoning",
				"grok-4.20-0309-non-reasoning",
				"grok-4.20-multi-agent-0309",
				"grok-4.20-reasoning",
				"grok-4.20-non-reasoning",
			},
			input:     1.25e-6,
			cacheRead: 0.2e-6,
			output:    2.5e-6,
		},
		{
			name: "Grok coding and Composer family",
			models: []string{
				"grok-build",
				"grok-build-0.1",
				"grok-composer",
				"grok-composer-2.5-fast",
				"composer-2.5",
			},
			input:     1e-6,
			cacheRead: 0.2e-6,
			output:    2e-6,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, model := range tt.models {
				pricing, err := svc.GetModelPricing(model)
				require.NoError(t, err, "model %s", model)
				require.InDelta(t, tt.input, pricing.InputPricePerToken, 1e-12, "model %s input", model)
				require.InDelta(t, tt.cacheRead, pricing.CacheReadPricePerToken, 1e-12, "model %s cached input", model)
				require.InDelta(t, tt.output, pricing.OutputPricePerToken, 1e-12, "model %s output", model)
			}
		})
	}
}

func TestCalculateCost_SupportsCacheBreakdown(t *testing.T) {
	svc := &BillingService{
		cfg: &config.Config{},
		fallbackPrices: map[string]*ModelPricing{
			"claude-sonnet-4": {
				InputPricePerToken:     3e-6,
				OutputPricePerToken:    15e-6,
				SupportsCacheBreakdown: true,
				CacheCreation5mPrice:   4e-6, // per token
				CacheCreation1hPrice:   5e-6, // per token
			},
		},
	}

	tokens := UsageTokens{
		InputTokens:           1000,
		OutputTokens:          500,
		CacheCreation5mTokens: 100000,
		CacheCreation1hTokens: 50000,
	}
	cost, err := svc.CalculateCost("claude-sonnet-4", tokens, 1.0)
	require.NoError(t, err)

	expected5m := float64(tokens.CacheCreation5mTokens) * 4e-6
	expected1h := float64(tokens.CacheCreation1hTokens) * 5e-6
	require.InDelta(t, expected5m+expected1h, cost.CacheCreationCost, 1e-10)
}

func TestComputeCacheCreationCost_CapsContradictoryBreakdownAtAggregate(t *testing.T) {
	svc := &BillingService{}
	pricing := &ModelPricing{
		SupportsCacheBreakdown: true,
		CacheCreation5mPrice:   1,
		CacheCreation1hPrice:   1,
	}

	tokens := UsageTokens{
		CacheCreationTokens:   463184,
		CacheCreation5mTokens: 463184,
		CacheCreation1hTokens: 463184,
	}

	cost := svc.computeCacheCreationCost(pricing, tokens, 0, 1)
	require.Equal(t, float64(tokens.CacheCreationTokens), cost,
		"billed cache-creation token equivalent must not exceed the positive aggregate")
}

func TestNormalizeCacheCreationBreakdown_BillingSafetyInvariant(t *testing.T) {
	tests := []struct {
		name   string
		tokens UsageTokens
		want5m int
		want1h int
	}{
		{
			name:   "preserves ratio when capping",
			tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: 90, CacheCreation1hTokens: 60},
			want5m: 60,
			want1h: 40,
		},
		{
			name:   "details below aggregate unchanged",
			tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: 30, CacheCreation1hTokens: 60},
			want5m: 30,
			want1h: 60,
		},
		{
			name:   "absent 5m detail unchanged",
			tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation1hTokens: 60},
			want5m: 0,
			want1h: 60,
		},
		{
			name:   "absent 1h detail unchanged",
			tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: 30},
			want5m: 30,
			want1h: 0,
		},
		{
			name:   "negative detail clamped",
			tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: -50, CacheCreation1hTokens: 60},
			want5m: 0,
			want1h: 60,
		},
		{
			name:   "negative detail cannot hide oversized positive detail",
			tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: -50, CacheCreation1hTokens: 150},
			want5m: 0,
			want1h: 100,
		},
		{
			name:   "integer boundary details capped without overflow",
			tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: int(^uint(0) >> 1), CacheCreation1hTokens: int(^uint(0) >> 1)},
			want5m: 50,
			want1h: 50,
		},
		{
			name:   "integer boundary aggregate avoids float conversion overflow",
			tokens: UsageTokens{CacheCreationTokens: int(^uint(0) >> 1), CacheCreation5mTokens: int(^uint(0) >> 1), CacheCreation1hTokens: 1},
			want5m: int(^uint(0) >> 1),
			want1h: 0,
		},
		{
			name:   "zero aggregate unchanged",
			tokens: UsageTokens{CacheCreation5mTokens: 90, CacheCreation1hTokens: 60},
			want5m: 90,
			want1h: 60,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got5m, got1h := normalizeCacheCreationBreakdown(tt.tokens)
			require.Equal(t, tt.want5m, got5m)
			require.Equal(t, tt.want1h, got1h)
		})
	}
}

func TestComputeCacheCreationCost_MissingDetailUses5mFallback(t *testing.T) {
	svc := &BillingService{}
	pricing := &ModelPricing{SupportsCacheBreakdown: true, CacheCreation5mPrice: 0.002, CacheCreation1hPrice: 0.004}
	for _, test := range []struct {
		name     string
		tokens   UsageTokens
		wantCost float64
	}{
		{"5m start then aggregate only delta", UsageTokens{CacheCreationTokens: 11000, CacheCreation5mTokens: 3000}, 22},
		{"1h detail does not imply 1h remainder", UsageTokens{CacheCreationTokens: 11000, CacheCreation1hTokens: 3000}, 28},
		{"mixed detail does not imply proportional remainder", UsageTokens{CacheCreationTokens: 11000, CacheCreation5mTokens: 1000, CacheCreation1hTokens: 2000}, 26},
		{"zero details", UsageTokens{CacheCreationTokens: 11000}, 22},
		{"negative detail", UsageTokens{CacheCreationTokens: 11000, CacheCreation5mTokens: -1, CacheCreation1hTokens: 3000}, 28},
		{"ratio cap retained", UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: 50, CacheCreation1hTokens: 200}, 0.36},
		{"synthetic already normalized detail only", UsageTokens{CacheCreation5mTokens: 20, CacheCreation1hTokens: 30}, 0.16},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := test.tokens
			for _, multiplier := range []float64{1, 2} {
				require.InDelta(t, test.wantCost*multiplier, svc.computeCacheCreationCost(pricing, test.tokens, 0, multiplier), 1e-12)
			}
			require.Equal(t, before, test.tokens)
			standard := *pricing
			standard.SupportsCacheBreakdown = false
			require.InDelta(t, float64(test.tokens.CacheCreationTokens)*0.003, svc.computeCacheCreationCost(&standard, test.tokens, 0.003, 1), 1e-12)
		})
	}
}

func TestComputeCacheCreationCost_PreservesZeroDetailFallback(t *testing.T) {
	svc := &BillingService{}
	pricing := &ModelPricing{
		SupportsCacheBreakdown: true,
		CacheCreation5mPrice:   4e-6,
		CacheCreation1hPrice:   5e-6,
	}

	tests := []struct {
		name   string
		tokens UsageTokens
	}{
		{name: "zero details", tokens: UsageTokens{CacheCreationTokens: 100}},
		{name: "one negative detail", tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: -25}},
		{name: "both negative details", tokens: UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: -25, CacheCreation1hTokens: -75}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cost := svc.computeCacheCreationCost(pricing, tt.tokens, 0, 1)
			require.InDelta(t, 100*4e-6, cost, 1e-12)
		})
	}
}

func TestCalculateCost_LargeTokenCount(t *testing.T) {
	svc := newTestBillingService()

	tokens := UsageTokens{
		InputTokens:  1_000_000,
		OutputTokens: 1_000_000,
	}
	cost, err := svc.CalculateCost("claude-sonnet-4", tokens, 1.0)
	require.NoError(t, err)

	// Input: 1M * 3e-6 = $3, Output: 1M * 15e-6 = $15
	require.InDelta(t, 3.0, cost.InputCost, 1e-6)
	require.InDelta(t, 15.0, cost.OutputCost, 1e-6)
	require.False(t, math.IsNaN(cost.TotalCost))
	require.False(t, math.IsInf(cost.TotalCost, 0))
}

func TestServiceTierCostMultiplier(t *testing.T) {
	require.InDelta(t, 2.0, serviceTierCostMultiplier("priority"), 1e-12)
	require.InDelta(t, 2.0, serviceTierCostMultiplier(" Priority "), 1e-12)
	require.InDelta(t, 2.0, serviceTierCostMultiplier("ultrafast"), 1e-12)
	require.InDelta(t, 0.5, serviceTierCostMultiplier("flex"), 1e-12)
	require.InDelta(t, 1.0, serviceTierCostMultiplier(""), 1e-12)
	require.InDelta(t, 1.0, serviceTierCostMultiplier("default"), 1e-12)
}

func TestCalculateCostWithServiceTier_OpenAIPriorityUsesPriorityPricing(t *testing.T) {
	svc := newTestBillingService()
	tokens := UsageTokens{InputTokens: 100, OutputTokens: 50, CacheReadTokens: 20}

	baseCost, err := svc.CalculateCost("gpt-5.1-codex", tokens, 1.0)
	require.NoError(t, err)

	priorityCost, err := svc.CalculateCostWithServiceTier("gpt-5.1-codex", tokens, 1.0, "priority")
	require.NoError(t, err)

	require.InDelta(t, baseCost.InputCost*2, priorityCost.InputCost, 1e-10)
	require.InDelta(t, baseCost.OutputCost*2, priorityCost.OutputCost, 1e-10)
	require.InDelta(t, baseCost.CacheReadCost*2, priorityCost.CacheReadCost, 1e-10)
	require.InDelta(t, baseCost.TotalCost*2, priorityCost.TotalCost, 1e-10)
}

func TestCalculateCostWithServiceTier_FlexAppliesHalfMultiplier(t *testing.T) {
	svc := newTestBillingService()
	tokens := UsageTokens{InputTokens: 100, OutputTokens: 50, CacheCreationTokens: 40, CacheReadTokens: 20}

	baseCost, err := svc.CalculateCost("gpt-5.4", tokens, 1.0)
	require.NoError(t, err)

	flexCost, err := svc.CalculateCostWithServiceTier("gpt-5.4", tokens, 1.0, "flex")
	require.NoError(t, err)

	require.InDelta(t, baseCost.InputCost*0.5, flexCost.InputCost, 1e-10)
	require.InDelta(t, baseCost.OutputCost*0.5, flexCost.OutputCost, 1e-10)
	require.InDelta(t, baseCost.CacheCreationCost*0.5, flexCost.CacheCreationCost, 1e-10)
	require.InDelta(t, baseCost.CacheReadCost*0.5, flexCost.CacheReadCost, 1e-10)
	require.InDelta(t, baseCost.TotalCost*0.5, flexCost.TotalCost, 1e-10)
}

func TestCalculateCostWithServiceTier_Gpt54MiniPriorityFallsBackToTierMultiplier(t *testing.T) {
	svc := newTestBillingService()
	tokens := UsageTokens{InputTokens: 120, OutputTokens: 30, CacheCreationTokens: 12, CacheReadTokens: 8}

	baseCost, err := svc.CalculateCost("gpt-5.4-mini", tokens, 1.0)
	require.NoError(t, err)

	priorityCost, err := svc.CalculateCostWithServiceTier("gpt-5.4-mini", tokens, 1.0, "priority")
	require.NoError(t, err)

	require.InDelta(t, baseCost.InputCost*2, priorityCost.InputCost, 1e-10)
	require.InDelta(t, baseCost.OutputCost*2, priorityCost.OutputCost, 1e-10)
	require.InDelta(t, baseCost.CacheCreationCost*2, priorityCost.CacheCreationCost, 1e-10)
	require.InDelta(t, baseCost.CacheReadCost*2, priorityCost.CacheReadCost, 1e-10)
	require.InDelta(t, baseCost.TotalCost*2, priorityCost.TotalCost, 1e-10)
}

func TestCalculateCostWithServiceTier_Gpt54NanoFlexAppliesHalfMultiplier(t *testing.T) {
	svc := newTestBillingService()
	tokens := UsageTokens{InputTokens: 100, OutputTokens: 50, CacheCreationTokens: 40, CacheReadTokens: 20}

	baseCost, err := svc.CalculateCost("gpt-5.4-nano", tokens, 1.0)
	require.NoError(t, err)

	flexCost, err := svc.CalculateCostWithServiceTier("gpt-5.4-nano", tokens, 1.0, "flex")
	require.NoError(t, err)

	require.InDelta(t, baseCost.InputCost*0.5, flexCost.InputCost, 1e-10)
	require.InDelta(t, baseCost.OutputCost*0.5, flexCost.OutputCost, 1e-10)
	require.InDelta(t, baseCost.CacheCreationCost*0.5, flexCost.CacheCreationCost, 1e-10)
	require.InDelta(t, baseCost.CacheReadCost*0.5, flexCost.CacheReadCost, 1e-10)
	require.InDelta(t, baseCost.TotalCost*0.5, flexCost.TotalCost, 1e-10)
}

func TestCalculateCostWithServiceTier_PriorityFallsBackToTierMultiplierWithoutExplicitPriorityPrice(t *testing.T) {
	svc := newTestBillingService()
	tokens := UsageTokens{InputTokens: 120, OutputTokens: 30, CacheCreationTokens: 12, CacheReadTokens: 8}

	baseCost, err := svc.CalculateCost("claude-sonnet-4", tokens, 1.0)
	require.NoError(t, err)

	priorityCost, err := svc.CalculateCostWithServiceTier("claude-sonnet-4", tokens, 1.0, "priority")
	require.NoError(t, err)

	require.InDelta(t, baseCost.InputCost*2, priorityCost.InputCost, 1e-10)
	require.InDelta(t, baseCost.OutputCost*2, priorityCost.OutputCost, 1e-10)
	require.InDelta(t, baseCost.CacheCreationCost*2, priorityCost.CacheCreationCost, 1e-10)
	require.InDelta(t, baseCost.CacheReadCost*2, priorityCost.CacheReadCost, 1e-10)
	require.InDelta(t, baseCost.TotalCost*2, priorityCost.TotalCost, 1e-10)
}

func TestBillingServiceGetModelPricing_UsesDynamicPriorityFields(t *testing.T) {
	pricingSvc := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.4": {
				InputCostPerToken:               2.5e-6,
				InputCostPerTokenPriority:       5e-6,
				OutputCostPerToken:              15e-6,
				OutputCostPerTokenPriority:      30e-6,
				CacheCreationInputTokenCost:     2.5e-6,
				CacheReadInputTokenCost:         0.25e-6,
				CacheReadInputTokenCostPriority: 0.5e-6,
				LongContextInputTokenThreshold:  272000,
				LongContextInputCostMultiplier:  2.0,
				LongContextOutputCostMultiplier: 1.5,
			},
		},
	}
	svc := NewBillingService(&config.Config{}, pricingSvc)

	pricing, err := svc.GetModelPricing("gpt-5.4")
	require.NoError(t, err)
	require.InDelta(t, 2.5e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 5e-6, pricing.InputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 15e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 30e-6, pricing.OutputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 0.25e-6, pricing.CacheReadPricePerToken, 1e-12)
	require.InDelta(t, 0.5e-6, pricing.CacheReadPricePerTokenPriority, 1e-12)
	require.Equal(t, 272000, pricing.LongContextInputThreshold)
	require.InDelta(t, 2.0, pricing.LongContextInputMultiplier, 1e-12)
	require.InDelta(t, 1.5, pricing.LongContextOutputMultiplier, 1e-12)
}

func TestBillingServiceGetModelPricing_OpenAIFallbackGpt52Variants(t *testing.T) {
	svc := newTestBillingService()

	gpt52, err := svc.GetModelPricing("gpt-5.2")
	require.NoError(t, err)
	require.NotNil(t, gpt52)
	require.InDelta(t, 1.75e-6, gpt52.InputPricePerToken, 1e-12)
	require.InDelta(t, 3.5e-6, gpt52.InputPricePerTokenPriority, 1e-12)

	gpt52Codex, err := svc.GetModelPricing("gpt-5.2-codex")
	require.NoError(t, err)
	require.NotNil(t, gpt52Codex)
	require.InDelta(t, 1.75e-6, gpt52Codex.InputPricePerToken, 1e-12)
	require.InDelta(t, 3.5e-6, gpt52Codex.InputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 28e-6, gpt52Codex.OutputPricePerTokenPriority, 1e-12)
}

func TestCalculateCostWithServiceTier_PriorityFallsBackToTierMultiplierWhenExplicitPriceMissing(t *testing.T) {
	svc := NewBillingService(&config.Config{}, &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"custom-no-priority": {
				InputCostPerToken:           1e-6,
				OutputCostPerToken:          2e-6,
				CacheCreationInputTokenCost: 0.5e-6,
				CacheReadInputTokenCost:     0.25e-6,
			},
		},
	})
	tokens := UsageTokens{InputTokens: 100, OutputTokens: 50, CacheCreationTokens: 40, CacheReadTokens: 20}

	baseCost, err := svc.CalculateCost("custom-no-priority", tokens, 1.0)
	require.NoError(t, err)

	priorityCost, err := svc.CalculateCostWithServiceTier("custom-no-priority", tokens, 1.0, "priority")
	require.NoError(t, err)

	require.InDelta(t, baseCost.InputCost*2, priorityCost.InputCost, 1e-10)
	require.InDelta(t, baseCost.OutputCost*2, priorityCost.OutputCost, 1e-10)
	require.InDelta(t, baseCost.CacheCreationCost*2, priorityCost.CacheCreationCost, 1e-10)
	require.InDelta(t, baseCost.CacheReadCost*2, priorityCost.CacheReadCost, 1e-10)
	require.InDelta(t, baseCost.TotalCost*2, priorityCost.TotalCost, 1e-10)
}

func TestGetModelPricing_OpenAIGpt52FallbacksExposePriorityPrices(t *testing.T) {
	svc := newTestBillingService()

	gpt52, err := svc.GetModelPricing("gpt-5.2")
	require.NoError(t, err)
	require.InDelta(t, 1.75e-6, gpt52.InputPricePerToken, 1e-12)
	require.InDelta(t, 3.5e-6, gpt52.InputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 14e-6, gpt52.OutputPricePerToken, 1e-12)
	require.InDelta(t, 28e-6, gpt52.OutputPricePerTokenPriority, 1e-12)

	gpt52Codex, err := svc.GetModelPricing("gpt-5.2-codex")
	require.NoError(t, err)
	require.InDelta(t, 1.75e-6, gpt52Codex.InputPricePerToken, 1e-12)
	require.InDelta(t, 3.5e-6, gpt52Codex.InputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 14e-6, gpt52Codex.OutputPricePerToken, 1e-12)
	require.InDelta(t, 28e-6, gpt52Codex.OutputPricePerTokenPriority, 1e-12)
}

func TestGetModelPricing_MapsDynamicPriorityFieldsIntoBillingPricing(t *testing.T) {
	svc := NewBillingService(&config.Config{}, &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"dynamic-tier-model": {
				InputCostPerToken:                   1e-6,
				InputCostPerTokenPriority:           2e-6,
				OutputCostPerToken:                  3e-6,
				OutputCostPerTokenPriority:          6e-6,
				CacheCreationInputTokenCost:         4e-6,
				CacheCreationInputTokenCostAbove1hr: 5e-6,
				CacheReadInputTokenCost:             7e-7,
				CacheReadInputTokenCostPriority:     8e-7,
				LongContextInputTokenThreshold:      999,
				LongContextInputCostMultiplier:      1.5,
				LongContextOutputCostMultiplier:     1.25,
			},
		},
	})

	pricing, err := svc.GetModelPricing("dynamic-tier-model")
	require.NoError(t, err)
	require.InDelta(t, 1e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 2e-6, pricing.InputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 3e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 6e-6, pricing.OutputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 4e-6, pricing.CacheCreation5mPrice, 1e-12)
	require.InDelta(t, 5e-6, pricing.CacheCreation1hPrice, 1e-12)
	require.True(t, pricing.SupportsCacheBreakdown)
	require.InDelta(t, 7e-7, pricing.CacheReadPricePerToken, 1e-12)
	require.InDelta(t, 8e-7, pricing.CacheReadPricePerTokenPriority, 1e-12)
	require.Equal(t, 999, pricing.LongContextInputThreshold)
	require.InDelta(t, 1.5, pricing.LongContextInputMultiplier, 1e-12)
	require.InDelta(t, 1.25, pricing.LongContextOutputMultiplier, 1e-12)
}

// ---------------------------------------------------------------------------
// GetModelPricingWithChannel
// ---------------------------------------------------------------------------

func TestGetModelPricingWithChannel_NilChannelPricing_ReturnsOriginal(t *testing.T) {
	svc := newTestBillingService()

	pricing, err := svc.GetModelPricingWithChannel("claude-sonnet-4", nil)
	require.NoError(t, err)
	require.NotNil(t, pricing)

	// Should be identical to GetModelPricing
	original, err := svc.GetModelPricing("claude-sonnet-4")
	require.NoError(t, err)
	require.InDelta(t, original.InputPricePerToken, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, original.OutputPricePerToken, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, original.CacheCreationPricePerToken, pricing.CacheCreationPricePerToken, 1e-12)
	require.InDelta(t, original.CacheReadPricePerToken, pricing.CacheReadPricePerToken, 1e-12)
}

func TestGetModelPricingWithChannel_OverrideInputPriceOnly(t *testing.T) {
	svc := newTestBillingService()

	chPricing := &ChannelModelPricing{
		InputPrice: testPtrFloat64(99e-6),
	}
	pricing, err := svc.GetModelPricingWithChannel("claude-sonnet-4", chPricing)
	require.NoError(t, err)

	// InputPrice overridden. claude-sonnet-4 has no catalog priority price, so
	// the priority slot is zeroed and serviceTierCostMultiplier owns the surcharge.
	require.InDelta(t, 99e-6, pricing.InputPricePerToken, 1e-12)
	require.Zero(t, pricing.InputPricePerTokenPriority)

	// OutputPrice unchanged (claude-sonnet-4 fallback = 15e-6)
	require.InDelta(t, 15e-6, pricing.OutputPricePerToken, 1e-12)
}

func TestGetModelPricingWithChannel_OverrideOutputPriceOnly(t *testing.T) {
	svc := newTestBillingService()

	chPricing := &ChannelModelPricing{
		OutputPrice: testPtrFloat64(88e-6),
	}
	pricing, err := svc.GetModelPricingWithChannel("claude-sonnet-4", chPricing)
	require.NoError(t, err)

	// OutputPrice overridden; no catalog priority price to scale, so the slot is zeroed.
	require.InDelta(t, 88e-6, pricing.OutputPricePerToken, 1e-12)
	require.Zero(t, pricing.OutputPricePerTokenPriority)

	// InputPrice unchanged (claude-sonnet-4 fallback = 3e-6)
	require.InDelta(t, 3e-6, pricing.InputPricePerToken, 1e-12)
}

func TestGetModelPricingWithChannel_OverrideAllFields(t *testing.T) {
	svc := newTestBillingService()

	chPricing := &ChannelModelPricing{
		InputPrice:       testPtrFloat64(10e-6),
		OutputPrice:      testPtrFloat64(20e-6),
		CacheWritePrice:  testPtrFloat64(5e-6),
		CacheReadPrice:   testPtrFloat64(1e-6),
		ImageOutputPrice: testPtrFloat64(50e-6),
	}
	pricing, err := svc.GetModelPricingWithChannel("claude-sonnet-4", chPricing)
	require.NoError(t, err)

	require.InDelta(t, 10e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 20e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 5e-6, pricing.CacheCreationPricePerToken, 1e-12)
	require.InDelta(t, 5e-6, pricing.CacheCreation5mPrice, 1e-12)
	require.InDelta(t, 5e-6, pricing.CacheCreation1hPrice, 1e-12)
	require.InDelta(t, 1e-6, pricing.CacheReadPricePerToken, 1e-12)
	require.InDelta(t, 50e-6, pricing.ImageOutputPricePerToken, 1e-12)

	// claude-sonnet-4 carries no catalog Fast/Priority tier, so every priority
	// slot stays zero and computeTokenBreakdown falls back to the 2x default.
	require.Zero(t, pricing.InputPricePerTokenPriority)
	require.Zero(t, pricing.OutputPricePerTokenPriority)
	require.Zero(t, pricing.CacheReadPricePerTokenPriority)
}

func TestGetModelPricingWithChannel_CacheWritePriceAffects5mAnd1h(t *testing.T) {
	svc := newTestBillingService()

	chPricing := &ChannelModelPricing{
		CacheWritePrice: testPtrFloat64(7e-6),
	}
	pricing, err := svc.GetModelPricingWithChannel("claude-sonnet-4", chPricing)
	require.NoError(t, err)

	// CacheWritePrice should set all three: CacheCreationPricePerToken, 5m, and 1h
	require.InDelta(t, 7e-6, pricing.CacheCreationPricePerToken, 1e-12)
	require.InDelta(t, 7e-6, pricing.CacheCreation5mPrice, 1e-12)
	require.InDelta(t, 7e-6, pricing.CacheCreation1hPrice, 1e-12)
}

func TestGetModelPricingWithChannel_CacheWriteTTLPricesCanDiffer(t *testing.T) {
	svc := newTestBillingService()

	pricing, err := svc.GetModelPricingWithChannel("claude-fable-5-1", &ChannelModelPricing{
		CacheWritePrice:   testPtrFloat64(13e-6),
		CacheWrite1hPrice: testPtrFloat64(21e-6),
	})
	require.NoError(t, err)
	require.True(t, pricing.SupportsCacheBreakdown)
	require.InDelta(t, 13e-6, pricing.CacheCreationPricePerToken, 1e-12)
	require.InDelta(t, 13e-6, pricing.CacheCreation5mPrice, 1e-12)
	require.InDelta(t, 21e-6, pricing.CacheCreation1hPrice, 1e-12)
}

func TestGetModelPricing_Fable51FallbackPricing(t *testing.T) {
	svc := newTestBillingService()

	pricing, err := svc.GetModelPricing("claude-fable-5-1")
	require.NoError(t, err)
	require.InDelta(t, 10e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 50e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 12.5e-6, pricing.CacheCreation5mPrice, 1e-12)
	require.InDelta(t, 20e-6, pricing.CacheCreation1hPrice, 1e-12)
	require.InDelta(t, 0.25e-6, pricing.CacheReadPricePerToken, 1e-12)
	require.Empty(t, pricing.ReasoningEffortMultipliers)
}

func TestGetModelPricingWithChannel_CacheReadPriceAffectsPriority(t *testing.T) {
	svc := newTestBillingService()

	chPricing := &ChannelModelPricing{
		CacheReadPrice: testPtrFloat64(2e-6),
	}
	pricing, err := svc.GetModelPricingWithChannel("claude-sonnet-4", chPricing)
	require.NoError(t, err)

	// CacheReadPrice sets the standard slot; the priority slot is zeroed because
	// claude-sonnet-4 has no catalog tier ratio to preserve.
	require.InDelta(t, 2e-6, pricing.CacheReadPricePerToken, 1e-12)
	require.Zero(t, pricing.CacheReadPricePerTokenPriority)
}

// 目录带 tier 价时，渠道覆盖必须按目录比例换算 priority 价，而不是归零。
func TestGetModelPricingWithChannel_PreservesCatalogPriorityRatio(t *testing.T) {
	svc := newTestBillingService()

	// gpt-5.4 目录价：input 2.5/5（2x），output 15/30（2x）。
	pricing, err := svc.GetModelPricingWithChannel("gpt-5.4", &ChannelModelPricing{
		InputPrice:  testPtrFloat64(4e-6),
		OutputPrice: testPtrFloat64(30e-6),
	})
	require.NoError(t, err)

	require.InDelta(t, 4e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 8e-6, pricing.InputPricePerTokenPriority, 1e-12)
	require.InDelta(t, 30e-6, pricing.OutputPricePerToken, 1e-12)
	require.InDelta(t, 60e-6, pricing.OutputPricePerTokenPriority, 1e-12)
}

func TestGetModelPricingWithChannel_UnknownModelReturnsError(t *testing.T) {
	svc := newTestBillingService()

	chPricing := &ChannelModelPricing{
		InputPrice: testPtrFloat64(1e-6),
	}
	pricing, err := svc.GetModelPricingWithChannel("totally-unknown-model", chPricing)
	require.Error(t, err)
	require.Nil(t, pricing)
	require.Contains(t, err.Error(), "pricing not found")
}

func TestGetModelPricingWithChannel_NilImagePricesInheritCatalog(t *testing.T) {
	svc := NewBillingService(&config.Config{}, newStubPricingServiceFromMap(map[string]*LiteLLMModelPricing{
		"gpt-image-2": {
			Mode:                    "image_generation",
			InputCostPerToken:       5e-6,
			OutputCostPerToken:      10e-6,
			InputCostPerImageToken:  8e-6,
			OutputCostPerImageToken: 30e-6,
		},
	}))

	chPricing := &ChannelModelPricing{
		InputPrice:  testPtrFloat64(6e-6),
		OutputPrice: testPtrFloat64(12e-6),
		// ImageInputPrice / ImageOutputPrice intentionally nil
	}
	pricing, err := svc.GetModelPricingWithChannel("gpt-image-2", chPricing)
	require.NoError(t, err)

	require.InDelta(t, 6e-6, pricing.InputPricePerToken, 1e-12)
	require.InDelta(t, 30e-6, pricing.ImageOutputPricePerToken, 1e-12)
	require.False(t, pricing.ImageOutputPriceExplicit)
	require.InDelta(t, 8e-6, pricing.ImageInputPricePerToken, 1e-12)
}

func TestGetModelPricingWithChannel_ExplicitImagePricesOverrideCatalog(t *testing.T) {
	svc := NewBillingService(&config.Config{}, newStubPricingServiceFromMap(map[string]*LiteLLMModelPricing{
		"gpt-image-2": {
			Mode:                    "image_generation",
			InputCostPerToken:       5e-6,
			InputCostPerImageToken:  8e-6,
			OutputCostPerImageToken: 30e-6,
		},
	}))

	pricing, err := svc.GetModelPricingWithChannel("gpt-image-2", &ChannelModelPricing{
		ImageInputPrice:  testPtrFloat64(9e-6),
		ImageOutputPrice: testPtrFloat64(0),
	})
	require.NoError(t, err)
	require.Equal(t, 0.0, pricing.ImageOutputPricePerToken)
	require.True(t, pricing.ImageOutputPriceExplicit, "显式 0 仍表示图片输出免费")
	require.InDelta(t, 9e-6, pricing.ImageInputPricePerToken, 1e-12)
}

func TestComputeTokenBreakdown_ExplicitZeroImagePrice_NoFallback(t *testing.T) {
	svc := newTestBillingService()

	pricing := &ModelPricing{
		InputPricePerToken:       3e-6,
		OutputPricePerToken:      15e-6,
		ImageOutputPricePerToken: 0,
		ImageOutputPriceExplicit: true,
	}
	tokens := UsageTokens{
		InputTokens:       100,
		OutputTokens:      200,
		ImageOutputTokens: 50,
	}
	bd := svc.computeTokenBreakdown(pricing, tokens, 1.0, "", false)

	// ImageOutputTokens should NOT fall back to outputPrice
	require.Equal(t, 0.0, bd.ImageOutputCost)
	// textOutputTokens = 200 - 50 = 150
	require.InDelta(t, 150*15e-6, bd.OutputCost, 1e-12)
}

func TestComputeTokenBreakdown_NonExplicitZeroImagePrice_FallsBackToOutput(t *testing.T) {
	svc := newTestBillingService()

	pricing := &ModelPricing{
		InputPricePerToken:       3e-6,
		OutputPricePerToken:      15e-6,
		ImageOutputPricePerToken: 0,
		ImageOutputPriceExplicit: false,
	}
	tokens := UsageTokens{
		InputTokens:       100,
		OutputTokens:      200,
		ImageOutputTokens: 50,
	}
	bd := svc.computeTokenBreakdown(pricing, tokens, 1.0, "", false)

	// Should fall back to outputPrice since not explicit
	require.InDelta(t, 50*15e-6, bd.ImageOutputCost, 1e-12)
	// textOutputTokens = 200 - 50 = 150
	require.InDelta(t, 150*15e-6, bd.OutputCost, 1e-12)
}

func TestNewModelPricingCatalogFallbackAndContext(t *testing.T) {
	data, err := os.ReadFile("../../resources/model-pricing/model_prices_and_context_window.json")
	require.NoError(t, err)
	catalog := &PricingService{}
	catalog.pricingData, err = catalog.parsePricingData(data)
	require.NoError(t, err)
	sources := map[string]*BillingService{
		"billing fallback": newTestBillingService(),
		"pricing fallback": NewBillingService(&config.Config{}, &PricingService{pricingData: map[string]*LiteLLMModelPricing{
			"gpt-6":         {InputCostPerToken: 10e-6, OutputCostPerToken: 50e-6},
			"claude-opus-5": {InputCostPerToken: 5e-6, OutputCostPerToken: 25e-6},
		}}),
		"catalog": NewBillingService(&config.Config{}, catalog),
	}
	for source, svc := range sources {
		for _, tc := range []struct {
			model                      string
			input, output, write, read float64
		}{
			{"gpt-6.1-sol", 2e-6, 10e-6, 2.5e-6, 0.1e-6},
			{"gpt-6.1-terra", 1e-6, 5e-6, 1.25e-6, 0.05e-6},
			{"openai/gpt-6.1-terra-max", 1e-6, 5e-6, 1.25e-6, 0.05e-6},
			{"gpt-6-sol", 2e-6, 10e-6, 2.5e-6, 0.2e-6},
			{"gpt-6-luna", 0.1e-6, 0.5e-6, 0.125e-6, 0.01e-6},
		} {
			t.Run(source+"/"+tc.model, func(t *testing.T) {
				for _, n := range []int{271999, 272000, 272001} {
					for tier, mult := range map[string]float64{"": 1, "priority": 2, "fast": 2, "flex": 0.5} {
						tokens := UsageTokens{InputTokens: n - 3000, CacheReadTokens: 2000, CacheCreationTokens: 1000, OutputTokens: 500}
						cost, err := svc.CalculateCostWithServiceTier(tc.model, tokens, 1, tier)
						require.NoError(t, err)
						im, om := 1.0, 1.0
						if n > 272000 {
							im = 2
							om = 1.5
						}
						require.InDelta(t, float64(tokens.InputTokens)*tc.input*im*mult, cost.InputCost, 1e-10)
						require.InDelta(t, 1000*tc.write*im*mult, cost.CacheCreationCost, 1e-10)
						require.InDelta(t, 2000*tc.read*im*mult, cost.CacheReadCost, 1e-10)
						require.InDelta(t, 500*tc.output*om*mult, cost.OutputCost, 1e-10)
						require.InDelta(t, cost.InputCost+cost.OutputCost+cost.CacheCreationCost+cost.CacheReadCost, cost.TotalCost, 1e-10)
						require.Equal(t, n > 272000, cost.LongContextBillingApplied)
					}
				}
			})
		}
		for _, model := range []string{
			"claude-opus-5-5", "anthropic/claude-opus-5.5",
			"claude-opus-5-6", "anthropic/claude-opus-5.6",
			"global.anthropic.claude-opus-5-6",
		} {
			t.Run(source+"/"+model, func(t *testing.T) {
				tokens := UsageTokens{InputTokens: 300000, OutputTokens: 500, CacheReadTokens: 1000, CacheCreationTokens: 1000, CacheCreation5mTokens: 400, CacheCreation1hTokens: 600}
				for tier, mult := range map[string]float64{"": 1, "fast": 2} {
					cost, err := svc.CalculateCostWithServiceTier(model, tokens, 1, tier)
					require.NoError(t, err)
					require.InDelta(t, 1.2*mult, cost.InputCost, 1e-10)
					require.InDelta(t, (400*5e-6+600*8e-6)*mult, cost.CacheCreationCost, 1e-10)
					require.InDelta(t, 1000*0.2e-6*mult, cost.CacheReadCost, 1e-10)
					require.InDelta(t, 500*20e-6*mult, cost.OutputCost, 1e-10)
					require.False(t, cost.LongContextBillingApplied)
				}
			})
		}
		for _, model := range []string{
			"claude-sonnet-5-5",
			"anthropic/claude-sonnet-5.5",
			"claude-sonnet-5-6",
			"anthropic/claude-sonnet-5.6",
			"global.anthropic.claude-sonnet-5-6",
			"us.anthropic.claude-sonnet-5-5",
		} {
			t.Run(source+"/"+model, func(t *testing.T) {
				tokens := UsageTokens{
					InputTokens: 100_000, OutputTokens: 500,
					CacheReadTokens: 1000, CacheCreationTokens: 1000,
					CacheCreation5mTokens: 400, CacheCreation1hTokens: 600,
				}
				cost, err := svc.CalculateCost(model, tokens, 1)
				require.NoError(t, err)
				require.InDelta(t, 100_000*2e-6, cost.InputCost, 1e-10)
				require.InDelta(t, 400*2.5e-6+600*4e-6, cost.CacheCreationCost, 1e-10)
				// Sonnet 5.5/5.6 cache hits cost 5% of the $2/MTok input price (#8378).
				require.InDelta(t, 1000*0.1e-6, cost.CacheReadCost, 1e-10)
				require.InDelta(t, 500*10e-6, cost.OutputCost, 1e-10)
				require.False(t, cost.LongContextBillingApplied)
			})
		}
		// Verify Antigravity thinking-tier aliases retain base 5.5/5.6 rates even
		// when PricingService is unavailable (hardcoded fallback path).
		for model, wantInput := range map[string]float64{
			"claude-opus-5-6-high":     4e-6,
			"claude-opus-5-6-medium":   4e-6,
			"claude-opus-5-5-high":     4e-6,
			"claude-sonnet-5-6-high":   2e-6,
			"claude-sonnet-5-6-low":    2e-6,
			"claude-sonnet-5-5-medium": 2e-6,
		} {
			t.Run(source+"/tier/"+model, func(t *testing.T) {
				p, err := svc.GetModelPricing(model)
				require.NoError(t, err)
				require.InDelta(t, wantInput, p.InputPricePerToken, 1e-12)
			})
		}
		// claude-haiku-5-5：prompt 超 100k tokens 整单 5x（官方定价），
		// billing/catalog/fallback 三源口径一致（issue #7919）。
		for _, model := range []string{
			"claude-haiku-5-5",
			"anthropic/claude-haiku-5.5",
		} {
			t.Run(source+"/"+model, func(t *testing.T) {
				for _, n := range []int{99999, 100000, 100001} {
					tokens := UsageTokens{
						InputTokens: n - 3000, OutputTokens: 500,
						CacheReadTokens: 2000, CacheCreationTokens: 1000,
					}
					cost, err := svc.CalculateCost(model, tokens, 1)
					require.NoError(t, err)
					im, om := 1.0, 1.0
					if n > 100000 {
						im, om = 5.0, 5.0
					}
					require.InDelta(t, float64(tokens.InputTokens)*1e-7*im, cost.InputCost, 1e-10)
					require.InDelta(t, 1000*1.25e-7*im, cost.CacheCreationCost, 1e-10)
					require.InDelta(t, 2000*1e-8*im, cost.CacheReadCost, 1e-10)
					require.InDelta(t, 500*5e-7*om, cost.OutputCost, 1e-10)
					require.InDelta(t, cost.InputCost+cost.OutputCost+cost.CacheCreationCost+cost.CacheReadCost, cost.TotalCost, 1e-10)
					require.Equal(t, n > 100000, cost.LongContextBillingApplied)
				}
			})
		}
	}
}

func TestNewModelPricingChannelOverridesAndFamilyIsolation(t *testing.T) {
	svc := newTestBillingService()
	for _, model := range []string{"gpt-6.1-sol", "gpt-6-sol", "gpt-6-luna", "claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-6"} {
		t.Run(model, func(t *testing.T) {
			zero := 0.0
			prices, err := svc.GetModelPricingWithChannel(model, &ChannelModelPricing{InputPrice: &zero, OutputPrice: &zero, CacheWritePrice: &zero, CacheReadPrice: &zero})
			require.NoError(t, err)
			cost := svc.computeTokenBreakdown(prices, UsageTokens{InputTokens: 300000, CacheReadTokens: 1000, CacheCreationTokens: 1000, OutputTokens: 1000}, 1, "priority", true)
			require.Zero(t, cost.TotalCost)
			fresh, err := svc.GetModelPricing(model)
			require.NoError(t, err)
			require.Positive(t, fresh.InputPricePerToken)
		})
	}
	prices, err := svc.GetModelPricing("claude-opus-5")
	require.NoError(t, err)
	require.Equal(t, 5e-6, prices.InputPricePerToken)
	prices, err = svc.GetModelPricing("gpt-6")
	require.NoError(t, err)
	require.Equal(t, 10e-6, prices.InputPricePerToken)
	require.Equal(t, "gpt-6-sol", normalizeKnownOpenAICodexModel("openai/gpt-6-sol-max"))
	require.Equal(t, "gpt-6-luna", normalizeKnownOpenAICodexModel("gpt-6-luna-openai-compact"))
}

func TestNewModelPricingExplicitZeroCacheWrite(t *testing.T) {
	svc := &PricingService{}
	var err error
	svc.pricingData, err = svc.parsePricingData([]byte(`{"gpt-6-sol":{"litellm_provider":"openai","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"input_cost_per_token_flex":0.000001,"cache_creation_input_token_cost":0}}`))
	require.NoError(t, err)
	billing := NewBillingService(&config.Config{}, svc)
	for _, tier := range []string{"", "priority", "flex"} {
		cost, err := billing.CalculateCostWithServiceTier("gpt-6-sol", UsageTokens{CacheCreationTokens: 1000}, 1, tier)
		require.NoError(t, err)
		require.Zero(t, cost.CacheCreationCost)
	}
}

func TestNewModelPricingAliasesRetainExplicitOverrides(t *testing.T) {
	zero := &LiteLLMModelPricing{}
	svc := &PricingService{pricingData: map[string]*LiteLLMModelPricing{
		"gpt-6.1-sol": zero, "gpt-6-sol": zero, "gpt-6-luna": zero, "claude-opus-5-5": zero,
	}}
	for _, model := range []string{"gpt-6.1-sol-max", "gpt-6-sol-max", "openai/gpt-6-luna-openai-compact", "claude-opus-5-5-thinking"} {
		require.Same(t, zero, svc.GetModelPricing(model))
	}
}

func TestAstraUltrafastPricingUsesSixTimesStandard(t *testing.T) {
	data, err := os.ReadFile("../../resources/model-pricing/model_prices_and_context_window.json")
	require.NoError(t, err)
	catalog := &PricingService{}
	catalog.pricingData, err = catalog.parsePricingData(data)
	require.NoError(t, err)
	for _, svc := range []*BillingService{newTestBillingService(), NewBillingService(&config.Config{}, &PricingService{}), NewBillingService(&config.Config{}, catalog)} {
		for _, model := range []string{"gpt-6-astra", "gpt-6", "openai/gpt-6-astra"} {
			for _, n := range []int{271999, 272000, 272001} {
				tokens := UsageTokens{InputTokens: n - 3000, CacheReadTokens: 2000, CacheCreationTokens: 1000, OutputTokens: 500}
				cost, err := svc.CalculateCostWithServiceTier(model, tokens, 1, "ultrafast")
				require.NoError(t, err)
				im, om := 1.0, 1.0
				if n > 272000 {
					im, om = 2, 1.5
				}
				require.InDelta(t, float64(n-3000)*60e-6*im, cost.InputCost, 1e-10)
				require.InDelta(t, 2000*6e-6*im, cost.CacheReadCost, 1e-10)
				require.InDelta(t, 1000*75e-6*im, cost.CacheCreationCost, 1e-10)
				require.InDelta(t, 500*300e-6*om, cost.OutputCost, 1e-10)
			}
		}
	}
	svc := newTestBillingService()
	for _, custom := range []float64{0, 1e-6} {
		fast := 3.0
		p, err := svc.GetModelPricingWithChannel("gpt-6-astra", &ChannelModelPricing{InputPrice: &custom, OutputPrice: &custom, CacheWritePrice: &custom, CacheReadPrice: &custom, FastMultiplier: &fast})
		require.NoError(t, err)
		require.Equal(t, 6.0, configuredServiceTierMultiplier("ultrafast", p))
		require.Equal(t, 3.0, configuredServiceTierMultiplier("priority", p))
		cost := svc.computeTokenBreakdown(p, UsageTokens{InputTokens: 1000, OutputTokens: 1000, CacheReadTokens: 1000, CacheCreationTokens: 1000}, 1, "ultrafast", false)
		require.InDelta(t, custom*24000, cost.TotalCost, 1e-10)
	}
	p, err := svc.GetModelPricing("gpt-6-sol")
	require.NoError(t, err)
	require.Equal(t, 2.0, configuredServiceTierMultiplier("ultrafast", p))
}

// 门控与计费共用同一判定：凡是分组会强制写入 ultrafast 的模型，都必须按 6x 计费。
func TestOpenAIUltrafastGateMatchesBilling(t *testing.T) {
	svc := newTestBillingService()
	for _, tt := range []struct {
		model string
		want  float64
	}{
		{model: "gpt-6-astra", want: 6},
		{model: "gpt-6.1-sol", want: 6},
		{model: "gpt-6.1-sol-high", want: 6},
		{model: "gpt-6.1-terra", want: 2},
		{model: "gpt-6-sol", want: 2},
		{model: "gpt-5.6-sol", want: 2},
	} {
		pricing, err := svc.GetModelPricing(tt.model)
		require.NoError(t, err, tt.model)
		require.Equal(t, tt.want, configuredServiceTierMultiplier(OpenAIFastTierUltrafast, pricing), tt.model)
		require.Equal(t, tt.want == 6, openAIModelSupportsUltrafast(tt.model), tt.model)

		// 渠道自定义价格与显式 Fast 倍率都不改变 Ultrafast 倍率。
		custom, fast := 1e-6, 3.0
		channelPricing, err := svc.GetModelPricingWithChannel(tt.model, &ChannelModelPricing{
			InputPrice: &custom, OutputPrice: &custom, FastMultiplier: &fast,
		})
		require.NoError(t, err, tt.model)
		require.Equal(t, tt.want, configuredServiceTierMultiplier(OpenAIFastTierUltrafast, channelPricing), tt.model)
	}
}

func TestGPT61SolExplicitZeroCacheWriteAcrossTiers(t *testing.T) {
	pricing := &PricingService{}
	var err error
	pricing.pricingData, err = pricing.parsePricingData([]byte(`{"gpt-6.1-sol":{"litellm_provider":"openai","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"input_cost_per_token_flex":0.000001,"cache_creation_input_token_cost":0,"cache_creation_input_token_cost_priority":0.000005}}`))
	require.NoError(t, err)
	svc := NewBillingService(&config.Config{}, pricing)
	for _, tier := range []string{"", "fast", "priority", "flex"} {
		cost, err := svc.CalculateCostWithServiceTier("openai/gpt-6.1-sol-max", UsageTokens{CacheCreationTokens: 300000}, 1, tier)
		require.NoError(t, err)
		require.Zero(t, cost.CacheCreationCost)
	}
}
