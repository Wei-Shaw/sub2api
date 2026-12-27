package service

import (
	"path/filepath"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestGeminiOfflineTokenPrices(t *testing.T) {
	cfg := &config.Config{}
	svc := NewPricingService(cfg, nil)
	require.NoError(t, svc.loadPricingData(filepath.Join("..", "..", "resources", "model-pricing", "model_prices_and_context_window.json")))
	for _, tc := range []struct {
		model                string
		input, output, cache float64
	}{
		{"gemini-helium", 1.5, 7.5, 0.075},
		{"models/gemini-4-helium", 1.5, 7.5, 0.075},
		{"gemini-4-helium-eap", 1.5, 7.5, 0.075},
		{"gemini-helium-high", 1.5, 7.5, 0.075},
		{"gemini-4-helium-medium", 1.5, 7.5, 0.075},
		{"gemini-4-neon", 3, 15, 0.15},
		{"gemini-4-neon-low", 3, 15, 0.15},
		{"gemini-4-neon-xhigh", 3, 15, 0.15},
		{"gemini-4-neon-minimal", 3, 15, 0.15},
		{"gemini-4-neon-max", 3, 15, 0.15},
		{"gemini-4-carbon-xhigh", 4, 20, 0.2},
		{"gemini-helium-xhigh", 1.5, 7.5, 0.075},
		{"gemini-4-helium-xhigh", 1.5, 7.5, 0.075},
		{"gemini-3.5-flash-lite", 0.3, 2.5, 0.03},
	} {
		t.Run(tc.model, func(t *testing.T) {
			require.NotNil(t, svc.GetIdentifiedModelPricing(tc.model))
			for _, catalog := range []*PricingService{svc, nil} {
				p, err := NewBillingService(cfg, catalog).GetModelPricing(tc.model)
				require.NoError(t, err)
				require.InDelta(t, tc.input, p.InputPricePerToken*1e6, 1e-10)
				require.InDelta(t, tc.output, p.OutputPricePerToken*1e6, 1e-10)
				require.InDelta(t, tc.cache, p.CacheReadPricePerToken*1e6, 1e-10)
				require.InDelta(t, tc.input*1.8, p.InputPricePerTokenPriority*1e6, 1e-10)
				require.InDelta(t, tc.output*1.8, p.OutputPricePerTokenPriority*1e6, 1e-10)
				require.InDelta(t, tc.cache*1.8, p.CacheReadPricePerTokenPriority*1e6, 1e-10)
			}
		})
	}
}

func TestGeminiRoutePriceOnlyWhenExactCardMissing(t *testing.T) {
	for name, target := range map[string]string{
		"gemini-4-helium":                "gemini-helium",
		"gemini-4-helium-eap":            "gemini-helium",
		"gemini-pro-agent":               "gemini-3.1-pro-preview",
		"gemini-3-pro-high":              "gemini-3-pro-preview",
		"gemini-3-pro-low":               "gemini-3-pro-preview",
		"gemini-2.5-flash-thinking":      "gemini-2.5-flash",
		"gemini-2.5-flash-image-preview": "gemini-2.5-flash-image",
	} {
		base := &LiteLLMModelPricing{InputCostPerToken: 2e-6}
		exact := &LiteLLMModelPricing{InputCostPerToken: 3e-6}
		svc := &PricingService{pricingData: map[string]*LiteLLMModelPricing{target: base}}
		require.Same(t, base, svc.GetIdentifiedModelPricing(name), name)
		svc.pricingData[name] = exact
		require.Same(t, exact, svc.GetIdentifiedModelPricing("models/"+name), name)
		require.Nil(t, svc.GetIdentifiedModelPricing(name+"-unknown"), name)
	}
}

func TestGeminiThinkingTierAliasesIncludeXHighAndHydrogen(t *testing.T) {
	cfg := &config.Config{}
	svc := NewPricingService(cfg, nil)
	require.NoError(t, svc.loadPricingData(filepath.Join("..", "..", "resources", "model-pricing", "model_prices_and_context_window.json")))

	for _, variant := range []string{
		"gemini-4-neon-xhigh",
		"gemini-4-carbon-xhigh",
		"gemini-4-argon-xhigh",
		"gemini-4-hydrogen-low",
		"gemini-4-hydrogen-medium",
		"gemini-4-hydrogen-high",
		"gemini-4-hydrogen-xhigh",
		"gemini-4-hydrogen-max",
		"gemini-helium-xhigh",
		"gemini-4-helium-xhigh",
		"gemini-3.8-flash-xhigh",
	} {
		t.Run(variant, func(t *testing.T) {
			if variant != "gemini-3.8-flash-xhigh" {
				require.NotNil(t, svc.GetIdentifiedModelPricing(variant), "catalog should identify %s", variant)
			}
			for _, catalog := range []*PricingService{svc, nil} {
				p, err := NewBillingService(cfg, catalog).GetModelPricing(variant)
				require.NoError(t, err)
				require.NotNil(t, p)
				require.Greater(t, p.InputPricePerToken, 0.0)
				require.Greater(t, p.OutputPricePerToken, 0.0)
			}
		})
	}
}
