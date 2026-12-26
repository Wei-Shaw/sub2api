package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestPricingCatalogAliases(t *testing.T) {
	cfg := &config.Config{}
	cfg.Pricing.OverrideFile = filepath.Join(t.TempDir(), "override.json")
	require.NoError(t, os.WriteFile(cfg.Pricing.OverrideFile, []byte(`{
		"gemini-helium":{"cache_read_input_token_cost":0.000000075},
		"variant":{"input_cost_per_token":0,"output_cost_per_token_priority":null}
	}`), 0o600))
	svc := NewPricingService(cfg, nil)
	data, _, err := svc.buildPricingData([]byte(`{
		"variant":{"alias_of":"gemini-4-helium"},
		"gemini-4-helium":{"alias_of":"gemini-helium"},
		"gemini-helium":{"input_cost_per_token":0.0000015,"output_cost_per_token":0.0000075,"output_cost_per_token_priority":0.0000135},
		"gpt-astra-latest":{"alias_of":"gpt-6.3-astra"},
		"gpt-6.3-astra":{"input_cost_per_token":0.000008,"output_cost_per_token":0.00004,"input_cost_per_token_above_256k_tokens":0.000016},
		"gpt-5.4":{"input_cost_per_token":0.0000025,"output_cost_per_token":0.000015},
		"image":{"output_cost_per_image":0.1},"image-alias":{"alias_of":"image"},
		"cycle-a":{"alias_of":"cycle-b"},"cycle-b":{"alias_of":"cycle-a"},
		"broken":{"alias_of":"missing"},"self":{"alias_of":"self"},
		"priced":{"alias_of":"missing","input_cost_per_token":1}
	}`))
	require.NoError(t, err)
	svc.pricingData = data
	for _, key := range []string{"cycle-a", "cycle-b", "broken", "self"} {
		require.NotContains(t, data, key)
	}
	require.Equal(t, 1.0, data["priced"].InputCostPerToken)
	require.Contains(t, data, "image-alias")
	require.True(t, data["image-alias"].TokenPricingAbsent)
	require.Contains(t, data, "variant")
	require.Equal(t, "gemini-helium", data["variant"].aliasTarget)
	require.True(t, data["variant"].priceOverrides.input)
	require.True(t, data["variant"].priceOverrides.cacheRead)
	require.Equal(t, 0.0, data["variant"].InputCostPerToken)
	require.Equal(t, 0.0, data["variant"].OutputCostPerTokenPriority)
	require.Equal(t, 7.5e-6, data["variant"].OutputCostPerToken)
	require.Equal(t, 1.5e-6, data["gemini-helium"].InputCostPerToken)
	require.Equal(t, 13.5e-6, data["gemini-helium"].OutputCostPerTokenPriority)
	billing := NewBillingService(cfg, svc)
	require.False(t, billing.HasIdentifiedTokenPricing("image-alias"))
	for alias, target := range map[string]string{"models/gemini-4-helium": "gemini-helium", "gpt-astra-latest": "gpt-6.3-astra"} {
		require.True(t, billing.HasIdentifiedPositiveTokenPricing(alias))
		a, err := billing.GetModelPricing(alias)
		require.NoError(t, err)
		b, err := billing.GetModelPricing(target)
		require.NoError(t, err)
		require.Equal(t, b.InputPricePerToken, a.InputPricePerToken)
		require.Equal(t, b.OutputPricePerToken, a.OutputPricePerToken)
		require.Equal(t, b.CacheReadPricePerToken, a.CacheReadPricePerToken)
		require.Equal(t, b.CacheCreationPricePerToken, a.CacheCreationPricePerToken)
		require.Equal(t, b.LongContextInputThreshold, a.LongContextInputThreshold)
	}
}

func TestPricingCatalogAliasDeepSeekPolicy(t *testing.T) {
	cfg := &config.Config{}
	svc := NewPricingService(cfg, nil)
	data, err := svc.parsePricingData([]byte(`{
		"deepseek-pro-latest":{"alias_of":"deepseek-v4-pro"},
		"deepseek-v4-pro":{"input_cost_per_token":0.00000132,"output_cost_per_token":0.00000396}
	}`))
	require.NoError(t, err)
	svc.pricingData = data
	billing := NewBillingService(cfg, svc)
	resolver := NewModelPricingResolver(nil, billing)
	for _, hour := range []int{2, 12} {
		cost := func(model string) float64 {
			v, err := billing.CalculateCostUnified(CostInput{
				Ctx: context.Background(), Model: model,
				Tokens:         UsageTokens{InputTokens: 1000, OutputTokens: 500, CacheReadTokens: 1000},
				RateMultiplier: 1, Resolver: resolver,
				PricingAt: time.Date(2026, 8, 24, hour, 0, 0, 0, time.UTC),
			})
			require.NoError(t, err)
			return v.TotalCost
		}
		require.Equal(t, cost("deepseek-v4-pro"), cost("deepseek-pro-latest"))
	}
}
