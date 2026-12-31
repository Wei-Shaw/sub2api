//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRecordUsageIndependentImageTokenRate(t *testing.T) {
	const groupID int64 = 32
	const model = "gpt-image-2"
	for _, tc := range []struct {
		name                                 string
		openAI, independent, peak, multiTurn bool
		rate                                 float64
	}{
		{name: "openai image edit", openAI: true, independent: true, rate: 1},
		{name: "openai mixed turns", openAI: true, independent: true, multiTurn: true, rate: 1.5},
		{name: "free image tokens", openAI: true, independent: true, rate: 0},
		{name: "peak applies to non-image charges", openAI: true, independent: true, peak: true, rate: 0.25},
		{name: "disabled keeps peak on all tokens", openAI: true, peak: true, rate: 1},
		{name: "gemini image", independent: true, rate: 1},
		{name: "gemini disabled", rate: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			platform := PlatformGemini
			if tc.openAI {
				platform = PlatformOpenAI
			}
			group := &Group{
				ID: groupID, Platform: platform, Status: StatusActive, Hydrated: true,
				RateMultiplier:       0.4,
				ImageRateIndependent: tc.independent,
				ImageRateMultiplier:  tc.rate,
			}
			if tc.peak {
				group.SubscriptionType = SubscriptionTypeSubscription
				group.PeakRateEnabled = true
				group.PeakStart, group.PeakEnd = "00:00", "23:59"
				group.PeakRateMultiplier = 2
			}
			key := &APIKey{ID: 10, GroupID: &group.ID, Group: group}
			account := &Account{ID: 11, Platform: platform, Type: AccountTypeAPIKey}
			user := &User{ID: 12}
			pricingAt := time.Date(2026, time.January, 12, 12, 0, 0, 0, time.UTC)
			resolver := newOpenAITokenImageChannelPricingResolverForTest(t, groupID, model)
			cache := resolver.channelService.cache.Load().(*channelCache)
			cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: model}] = &ChannelModelPricing{
				Models: []string{model}, BillingMode: BillingModeToken,
				InputPrice: f64p(5e-6), OutputPrice: f64p(12e-6), CacheReadPrice: f64p(2e-6),
				ImageInputPrice: f64p(8e-6), ImageOutputPrice: f64p(30e-6),
			}
			logs := &openAIRecordUsageLogRepoStub{inserted: true}
			users := &openAIRecordUsageUserRepoStub{}
			subs := &openAIRecordUsageSubRepoStub{}
			var imageInput float64
			if tc.openAI {
				svc := newOpenAIRecordUsageServiceForTest(logs, users, subs, nil)
				svc.resolver = resolver
				result := &OpenAIForwardResult{
					RequestID: "image-rate", Model: model, ImageCount: 1, ImageEndpoint: !tc.multiTurn,
					Usage: OpenAIUsage{InputTokens: 160, ImageInputTokens: 100, CacheReadInputTokens: 10, OutputTokens: 520, ImageOutputTokens: 500},
				}
				if tc.multiTurn {
					result.TurnUsages = []OpenAIUsage{
						{InputTokens: 60, CacheReadInputTokens: 10, OutputTokens: 20},
						{InputTokens: 100, ImageInputTokens: 100, OutputTokens: 500, ImageOutputTokens: 500},
					}
				}
				require.NoError(t, svc.RecordUsage(t.Context(), &OpenAIRecordUsageInput{
					Result: result, APIKey: key, User: user, Account: account, PricingAt: pricingAt,
				}))
				imageInput = 100 * 8e-6
			} else {
				svc := newGatewayRecordUsageServiceForTest(logs, users, subs)
				svc.resolver = resolver
				require.NoError(t, svc.RecordUsage(t.Context(), &RecordUsageInput{
					Result: &ForwardResult{
						RequestID: "gemini-image-rate", Model: model, ImageCount: 1, ImageEndpoint: true,
						Usage: ClaudeUsage{InputTokens: 50, CacheReadInputTokens: 10, OutputTokens: 520, ImageOutputTokens: 500},
					},
					APIKey: key, User: user, Account: account, PricingAt: pricingAt,
				}))
			}

			textCost := 50*5e-6 + 20*12e-6 + 10*2e-6
			imageCost := imageInput + 500*30e-6
			textRate := 0.4
			if tc.peak {
				textRate *= 2
			}
			imageRate := textRate
			if tc.independent {
				imageRate = tc.rate
			}
			want := textCost*textRate + imageCost*imageRate
			require.NotNil(t, logs.lastLog)
			require.InDelta(t, imageInput, logs.lastLog.ImageInputCost, 1e-12)
			require.InDelta(t, 500*30e-6, logs.lastLog.ImageOutputCost, 1e-12)
			require.InDelta(t, textCost+imageCost, logs.lastLog.TotalCost, 1e-12)
			require.InDelta(t, want, logs.lastLog.ActualCost, 1e-12)
			require.InDelta(t, want, users.lastAmount, 1e-12)
			require.InDelta(t, imageRate, logs.lastLog.RateMultiplier, 1e-12)
		})
	}
}

func TestImageTokenRateKeepsTextOnlyBillsAndIndependentZeroes(t *testing.T) {
	key := &APIKey{Group: &Group{ImageRateIndependent: true, ImageRateMultiplier: 1.5}}
	textOnly := &CostBreakdown{BillingMode: string(BillingModeToken), InputCost: 10, TotalCost: 10, ActualCost: 4}
	applyIndependentImageTokenRate(key, textOnly, 0.4, 1.5)
	require.Equal(t, 4.0, textOnly.ActualCost)
	require.Equal(t, 0.4, imageUsageRateMultiplier(key, textOnly, 0.4, 1.5))

	mixed := &CostBreakdown{
		BillingMode: string(BillingModeToken), InputCost: 2, CacheCreationCost: 3, CacheReadCost: 4,
		ImageInputCost: 1, ImageOutputCost: 3, TotalCost: 13,
	}
	applyIndependentImageTokenRate(key, mixed, 0, 1.5)
	require.Equal(t, 6.0, mixed.ActualCost)
	require.Equal(t, 13.0, mixed.TotalCost)
}
