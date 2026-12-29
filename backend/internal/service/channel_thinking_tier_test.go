//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelPricingMatchesThinkingTierToBaseModel(t *testing.T) {
	ctx := context.Background()
	newService := func(platform, pricedPlatform string, restrict bool) (*GatewayService, *openAIRecordUsageLogRepoStub, *Group) {
		group := &Group{ID: 1, Platform: platform, RateMultiplier: 1}
		channelService := newTestChannelService(makeStandardRepo(Channel{
			ID:             1,
			Status:         StatusActive,
			GroupIDs:       []int64{group.ID},
			RestrictModels: restrict,
			ModelPricing: []ChannelModelPricing{
				{Platform: pricedPlatform, Models: []string{"gemini-4-neon", "gemini-3.8-flash", "claude-opus-5.5"}, InputPrice: testPtrFloat64(7e-3)},
				{Platform: pricedPlatform, Models: []string{"gemini-4-neon-high"}, InputPrice: testPtrFloat64(9e-3)},
				{Platform: pricedPlatform, Models: []string{"gemini-3.8-flash-l*"}, InputPrice: testPtrFloat64(8e-3)},
			},
		}, map[int64]string{group.ID: platform}))
		usage := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newGatewayRecordUsageServiceForTest(usage, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
		svc.channelService = channelService
		svc.resolver = NewModelPricingResolver(channelService, svc.billingService)
		return svc, usage, group
	}

	for model, price := range map[string]float64{
		"gemini-4-neon":           7e-3,
		"gemini-4-neon-xhigh":     7e-3,
		"Gemini-4-Neon-Low":       7e-3,
		"gemini-3.8-flash-tiered": 7e-3,
		"claude-opus-5-5-high":    7e-3,
		"gemini-4-neon-high":      9e-3,
		"gemini-3.8-flash-low":    8e-3,
	} {
		t.Run(model, func(t *testing.T) {
			for _, platform := range []string{PlatformAntigravity, PlatformGemini} {
				svc, _, group := newService(platform, platform, true)
				require.False(t, svc.checkChannelPricingRestriction(ctx, &group.ID, model), platform)
			}
		})
		t.Run(model+" unrestricted cost", func(t *testing.T) {
			svc, usage, group := newService(PlatformAntigravity, PlatformAntigravity, false)

			require.NoError(t, svc.RecordUsage(ctx, &RecordUsageInput{
				Result:  &ForwardResult{RequestID: model, Model: model, UpstreamModel: model, Usage: ClaudeUsage{InputTokens: 1000}},
				APIKey:  &APIKey{ID: 1, GroupID: &group.ID, Group: group},
				User:    &User{ID: 1},
				Account: &Account{ID: 1, Platform: PlatformAntigravity, Type: AccountTypeOAuth},
			}))
			require.Equal(t, model, usage.lastLog.Model)
			require.InDelta(t, 1000*price, usage.lastLog.TotalCost, 1e-9)
		})
	}

	for _, model := range []string{"gemini-4-carbon-high", "gemini-4-neon-preview", "gemini-4-neon-high-low"} {
		t.Run(model, func(t *testing.T) {
			svc, _, group := newService(PlatformAntigravity, PlatformAntigravity, true)
			require.True(t, svc.checkChannelPricingRestriction(ctx, &group.ID, model))
		})
	}

	t.Run("composite alias", func(t *testing.T) {
		svc, _, group := newService(PlatformComposite, PlatformAntigravity, true)
		apiKey := &APIKey{ID: 1, GroupID: &group.ID, Group: group}
		for _, alias := range []string{"gemini-4-neon-xhigh", "gemini-4-neon-xhigh:cloud"} {
			require.Equal(t, alias, svc.compositeBillableModel(ctx, apiKey, alias, "gemini-3-flash"))
		}
	})
}
