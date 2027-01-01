//go:build unit

package service

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

var (
	bundledPricingOnce sync.Once
	bundledPricingSvc  *PricingService
	bundledPricingErr  error
)

func loadBundledPricingServiceForBatchImageTest(t *testing.T) *PricingService {
	t.Helper()
	bundledPricingOnce.Do(func() {
		svc := &PricingService{
			cfg:         &config.Config{},
			pricingData: make(map[string]*LiteLLMModelPricing),
		}
		path := filepath.Join("..", "..", "resources", "model-pricing", "model_prices_and_context_window.json")
		bundledPricingErr = svc.loadPricingData(path)
		bundledPricingSvc = svc
	})
	require.NoError(t, bundledPricingErr)
	return bundledPricingSvc
}

func newRealBatchImagePricingResolverForTest(
	t *testing.T,
	pricingSvc *PricingService,
	groups map[int64]*Group,
	channels []Channel,
	apiKeys map[int64]*APIKey,
) *BatchImageModelPricingResolver {
	t.Helper()
	groupRepo := &publicBatchImageGroupRepo{groups: groups}
	var channelSvc *ChannelService
	if len(channels) > 0 || len(groups) > 0 {
		repo := &mockChannelRepository{
			listAllFn: func(_ context.Context) ([]Channel, error) {
				return channels, nil
			},
			getGroupPlatformsFn: func(_ context.Context, ids []int64) (map[int64]string, error) {
				out := make(map[int64]string, len(ids))
				for _, id := range ids {
					if g, ok := groups[id]; ok && g != nil {
						out[id] = g.Platform
					} else {
						out[id] = PlatformGemini
					}
				}
				return out, nil
			},
		}
		channelSvc = NewChannelService(repo, nil, nil, nil, nil)
	}
	billingSvc := NewBillingService(&config.Config{}, pricingSvc)
	modelResolver := NewModelPricingResolver(channelSvc, billingSvc)
	return &BatchImageModelPricingResolver{
		Resolver:   modelResolver,
		APIKeyRepo: &fakeBatchImageAPIKeyLookup{keys: apiKeys},
		GroupRepo:  groupRepo,
	}
}

type fakeBatchImageAPIKeyLookup struct {
	keys map[int64]*APIKey
}

func (f *fakeBatchImageAPIKeyLookup) GetByID(_ context.Context, id int64) (*APIKey, error) {
	if f == nil || f.keys == nil {
		return nil, ErrAPIKeyNotFound
	}
	if key, ok := f.keys[id]; ok && key != nil {
		return key, nil
	}
	return nil, ErrAPIKeyNotFound
}

// TestBatchImagePricing_PoC_UsesPerImageCatalogAndGroupPricesNotPerToken reproduces
// the reported vulnerability scenarios ("empty", "model", "fixed" groups) end-to-end
// against the real bundled LiteLLM pricing catalog.
func TestBatchImagePricing_PoC_UsesPerImageCatalogAndGroupPricesNotPerToken(t *testing.T) {
	ctx := context.Background()
	pricingSvc := loadBundledPricingServiceForBatchImageTest(t)

	const (
		emptyGroupID = int64(10)
		modelGroupID = int64(20)
		fixedGroupID = int64(30)
	)
	groupModelOverride := 0.08
	fixed1KPrice := 0.039
	groups := map[int64]*Group{
		emptyGroupID: {
			ID:                           emptyGroupID,
			Platform:                     PlatformGemini,
			RateMultiplier:               1,
			AllowImageGeneration:         true,
			AllowBatchImageGeneration:    true,
			BatchImageDiscountMultiplier: 0.5,
			BatchImageHoldMultiplier:     0.6,
		},
		modelGroupID: {
			ID:                           modelGroupID,
			Platform:                     PlatformGemini,
			RateMultiplier:               1,
			AllowImageGeneration:         true,
			AllowBatchImageGeneration:    true,
			BatchImageDiscountMultiplier: 0.5,
			BatchImageHoldMultiplier:     0.6,
			ModelPricing: []ChannelModelPricing{{
				Platform:        PlatformGemini,
				Models:          []string{"gemini-2.5-flash-image"},
				BillingMode:     BillingModeImage,
				PerRequestPrice: &groupModelOverride,
			}},
		},
		fixedGroupID: {
			ID:                           fixedGroupID,
			Platform:                     PlatformGemini,
			RateMultiplier:               1,
			AllowImageGeneration:         true,
			AllowBatchImageGeneration:    true,
			ImagePrice1K:                 &fixed1KPrice,
			BatchImageDiscountMultiplier: 0.5,
			BatchImageHoldMultiplier:     0.6,
		},
	}

	realPricing := newRealBatchImagePricingResolverForTest(t, pricingSvc, groups, nil, nil)

	tests := []struct {
		name           string
		groupID        int64
		model          string
		itemCount      int
		wantBaseUnit   float64
		wantHoldAmount float64
		wantActualCost float64
	}{
		{
			name:           "empty group gemini-2.5-flash-image bills output_cost_per_image 0.039 not token 0.00003",
			groupID:        emptyGroupID,
			model:          "gemini-2.5-flash-image",
			itemCount:      100,
			wantBaseUnit:   0.039,
			wantHoldAmount: 2.34,
			wantActualCost: 1.95,
		},
		{
			name:           "empty group gemini-3-pro-image bills output_cost_per_image 0.134 not token 0.00012",
			groupID:        emptyGroupID,
			model:          "gemini-3-pro-image",
			itemCount:      100,
			wantBaseUnit:   0.134,
			wantHoldAmount: 8.04,
			wantActualCost: 6.70,
		},
		{
			name:           "empty group gemini-3.1-flash-image bills output_cost_per_image 0.0672 not token 0.00006",
			groupID:        emptyGroupID,
			model:          "gemini-3.1-flash-image",
			itemCount:      100,
			wantBaseUnit:   0.0672,
			wantHoldAmount: 4.032,
			wantActualCost: 3.36,
		},
		{
			name:           "empty group image-only model without image token price resolves output_cost_per_image",
			groupID:        emptyGroupID,
			model:          "gemini-2.0-flash-exp-image-generation",
			itemCount:      10,
			wantBaseUnit:   0.034,
			wantHoldAmount: 0.204,
			wantActualCost: 0.17,
		},
		{
			name:           "model group applies per-model image price configured on group",
			groupID:        modelGroupID,
			model:          "gemini-2.5-flash-image",
			itemCount:      100,
			wantBaseUnit:   0.08,
			wantHoldAmount: 4.80,
			wantActualCost: 4.00,
		},
		{
			name:           "fixed group applies image_price_1k configured on group",
			groupID:        fixedGroupID,
			model:          "gemini-2.5-flash-image",
			itemCount:      100,
			wantBaseUnit:   0.039,
			wantHoldAmount: 2.34,
			wantActualCost: 1.95,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newFakeBatchImageRepository()
			queue := &publicBatchImageQueue{}
			items := make([]BatchImageSubmitItem, tt.itemCount)
			resultLines := make([]string, tt.itemCount)
			for i := 0; i < tt.itemCount; i++ {
				cid := fmt.Sprintf("c%d", i)
				items[i] = BatchImageSubmitItem{CustomID: cid, Prompt: "a cat"}
				resultLines[i] = fmt.Sprintf(`{"key":%q,"response":{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"c21va2UtcG5n"}}]}}]}}`, cid)
			}
			provider := &batchImageSmokeProvider{
				name:   BatchImageProviderGeminiAPI,
				states: []BatchProviderInternalState{BatchProviderStateSucceeded},
				result: joinJSONLLines(resultLines),
			}
			accountRepo := &publicBatchImageAccountRepo{accounts: []Account{testBatchImageAccount(101, AccountTypeAPIKey)}}
			cfg := &config.Config{BatchImage: config.BatchImageConfig{
				Enabled:                 true,
				MaxItemsPerJobDefault:   200,
				MaxOutputImagesPerJob:   200,
				MaxPromptCharsPerItem:   8000,
				DefaultResponseMimeType: "image/png",
				DefaultImageSize:        "1K",
			}}
			registry := NewBatchImageProviderRegistry(provider)
			billing := &fakeBatchImageBillingRepo{}
			usageLogs := &openAIRecordUsageLogRepoStub{}

			publicSvc := &BatchImagePublicService{
				Repo:             repo,
				AccountRepo:      accountRepo,
				GroupRepo:        &publicBatchImageGroupRepo{groups: groups},
				Queue:            queue,
				ProviderRegistry: registry,
				Pricing:          realPricing,
				BillingRepo:      billing,
				Config:           cfg,
			}
			processor := &BatchImagePipelineProcessor{
				ProviderProcessor: &BatchImageProviderProcessor{
					Repo:             repo,
					ProviderRegistry: registry,
					AccountResolver:  &fakeBatchImageAccountResolver{account: &accountRepo.accounts[0]},
					BillingRepo:      billing,
				},
				SettlementService: &BatchImageSettlementService{
					Repo:         repo,
					BillingRepo:  billing,
					UsageLogRepo: usageLogs,
					Pricing:      realPricing,
					Config:       cfg,
				},
			}

			gid := tt.groupID
			submitted, err := publicSvc.Submit(ctx, BatchImageOwner{
				UserID:   11,
				APIKeyID: 22,
				GroupID:  &gid,
			}, BatchImageSubmitRequest{
				Model: tt.model,
				Items: items,
			}, "")
			require.NoError(t, err)
			require.InDelta(t, tt.wantActualCost, submitted.EstimatedCost, 1e-9)
			require.InDelta(t, tt.wantHoldAmount, submitted.HoldAmount, 1e-9)
			require.Len(t, billing.reserves, 1)
			require.InDelta(t, tt.wantHoldAmount, billing.reserves[0].HoldAmount, 1e-9)
			require.InDelta(t, tt.wantBaseUnit, repo.jobs[submitted.ID].BaseUnitPrice, 1e-9)

			// Index + Settle
			_, err = processor.Process(ctx, submitted.ID)
			require.NoError(t, err)
			settleRes, err := processor.Process(ctx, submitted.ID)
			require.NoError(t, err)
			require.True(t, settleRes.Terminal)

			require.Len(t, billing.captures, 1)
			require.InDelta(t, tt.wantHoldAmount, billing.captures[0].HoldAmount, 1e-9)
			require.InDelta(t, tt.wantActualCost, billing.captures[0].ActualAmount, 1e-9)
			require.NotNil(t, usageLogs.lastLog)
			wantTotalCost := float64(tt.itemCount) * tt.wantBaseUnit
			require.InDelta(t, wantTotalCost, usageLogs.lastLog.TotalCost, 1e-9)
			require.InDelta(t, wantTotalCost, usageLogs.lastLog.ImageOutputCost, 1e-9)
			require.InDelta(t, tt.wantActualCost, usageLogs.lastLog.ActualCost, 1e-9)
			require.InDelta(t, 0.5, usageLogs.lastLog.RateMultiplier, 1e-9)
			require.NotNil(t, usageLogs.lastLog.AccountStatsCost)
			require.InDelta(t, wantTotalCost*0.5, *usageLogs.lastLog.AccountStatsCost, 1e-9)
			require.Equal(t, "gemini:batchGenerateContent", batchImageDerefString(usageLogs.lastLog.UpstreamEndpoint))
			require.Equal(t, tt.itemCount, usageLogs.lastLog.ImageCount)
		})
	}
}

func TestBatchImageModelPricingResolver_PrecedenceAndTiers(t *testing.T) {
	ctx := context.Background()
	pricingSvc := loadBundledPricingServiceForBatchImageTest(t)

	const groupID = int64(77)

	t.Run("precedence: group model_pricing > group image_price_1k > channel model_pricing > catalog", func(t *testing.T) {
		groupModelPrice := 0.11
		group1KPrice := 0.09
		channelPrice := 0.07
		group := &Group{
			ID:                           groupID,
			Platform:                     PlatformGemini,
			RateMultiplier:               1,
			AllowImageGeneration:         true,
			AllowBatchImageGeneration:    true,
			ImagePrice1K:                 &group1KPrice,
			BatchImageDiscountMultiplier: 0.5,
			BatchImageHoldMultiplier:     0.6,
			ModelPricing: []ChannelModelPricing{{
				Platform:        PlatformGemini,
				Models:          []string{"gemini-2.5-flash-image"},
				BillingMode:     BillingModeImage,
				PerRequestPrice: &groupModelPrice,
			}},
		}
		groups := map[int64]*Group{groupID: group}
		channels := []Channel{{
			ID:       1,
			Name:     "gemini-ch",
			Status:   StatusActive,
			GroupIDs: []int64{groupID},
			ModelPricing: []ChannelModelPricing{{
				Platform:        PlatformGemini,
				Models:          []string{"gemini-2.5-flash-image", "gemini-3-pro-image"},
				BillingMode:     BillingModeImage,
				PerRequestPrice: &channelPrice,
			}},
		}}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, groups, channels, nil)

		svc := &BatchImagePublicService{
			GroupRepo: &publicBatchImageGroupRepo{groups: groups},
			Pricing:   resolver,
			Config:    &config.Config{BatchImage: config.BatchImageConfig{Enabled: true, DefaultImageSize: "1K"}},
		}
		gid := groupID
		owner := BatchImageOwner{UserID: 1, APIKeyID: 2, GroupID: &gid}

		// 1) gemini-2.5-flash-image matches group.ModelPricing (0.11) over group.ImagePrice1K (0.09) and channel (0.07)
		snap, err := svc.resolvePricingSnapshot(ctx, owner, group, BatchImageSubmitRequest{
			Model: "gemini-2.5-flash-image", ImageSize: "1K", Items: []BatchImageSubmitItem{{CustomID: "1", Prompt: "x"}},
		}, BatchImageProviderGeminiAPI, nil)
		require.NoError(t, err)
		require.InDelta(t, 0.11, snap.BaseUnitPrice, 1e-12)

		// 2) gemini-3-pro-image has no group.ModelPricing entry -> uses group.ImagePrice1K (0.09) over channel (0.07)
		snap, err = svc.resolvePricingSnapshot(ctx, owner, group, BatchImageSubmitRequest{
			Model: "gemini-3-pro-image", ImageSize: "1K", Items: []BatchImageSubmitItem{{CustomID: "1", Prompt: "x"}},
		}, BatchImageProviderGeminiAPI, nil)
		require.NoError(t, err)
		require.InDelta(t, 0.09, snap.BaseUnitPrice, 1e-12)

		// 3) Clear group.ImagePrice1K -> gemini-3-pro-image uses channel (0.07) over catalog (0.134)
		group.ImagePrice1K = nil
		snap, err = svc.resolvePricingSnapshot(ctx, owner, group, BatchImageSubmitRequest{
			Model: "gemini-3-pro-image", ImageSize: "1K", Items: []BatchImageSubmitItem{{CustomID: "1", Prompt: "x"}},
		}, BatchImageProviderGeminiAPI, nil)
		require.NoError(t, err)
		require.InDelta(t, 0.07, snap.BaseUnitPrice, 1e-12)

		// 4) Model not in group.ModelPricing or channel -> uses catalog OutputCostPerImage (0.0672)
		snap, err = svc.resolvePricingSnapshot(ctx, owner, group, BatchImageSubmitRequest{
			Model: "gemini-3.1-flash-image", ImageSize: "1K", Items: []BatchImageSubmitItem{{CustomID: "1", Prompt: "x"}},
		}, BatchImageProviderGeminiAPI, nil)
		require.NoError(t, err)
		require.InDelta(t, 0.0672, snap.BaseUnitPrice, 1e-12)
	})

	t.Run("multi-tier intervals and explicit zero free pricing", func(t *testing.T) {
		p1K := 0.045
		p2K := 0.075
		zero := 0.0
		group := &Group{
			ID:                        groupID,
			Platform:                  PlatformGemini,
			RateMultiplier:            1,
			AllowImageGeneration:      true,
			AllowBatchImageGeneration: true,
			ModelPricing: []ChannelModelPricing{
				{
					Platform:    PlatformGemini,
					Models:      []string{"gemini-2.5-flash-image"},
					BillingMode: BillingModeImage,
					Intervals: []PricingInterval{
						{TierLabel: "1k", PerRequestPrice: &p1K},
						{TierLabel: "2K", PerRequestPrice: &p2K},
					},
				},
				{
					Platform:        PlatformGemini,
					Models:          []string{"free-promo-image"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &zero,
				},
				{
					Platform:    PlatformGemini,
					Models:      []string{"gemini-3-pro-image"},
					BillingMode: BillingModeImage,
					// Only 2K tier configured on group card -> 1K must NOT charge $0 or 2K price; falls back to catalog 0.134.
					Intervals: []PricingInterval{
						{TierLabel: "2K", PerRequestPrice: &p2K},
					},
				},
			},
		}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, map[int64]*Group{groupID: group}, nil, nil)

		gid := groupID
		unit, err := resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "gemini-2.5-flash-image", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, 0.045, unit, 1e-12)

		unit, err = resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "gemini-2.5-flash-image", GroupID: &gid, Group: group, ImageSize: "2K",
		})
		require.NoError(t, err)
		require.InDelta(t, 0.075, unit, 1e-12)

		unit, err = resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "free-promo-image", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.Equal(t, 0.0, unit)

		unit, err = resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "gemini-3-pro-image", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, 0.134, unit, 1e-12)
	})

	t.Run("token-mode group or channel cards never leak token rates and do not block channel image cards", func(t *testing.T) {
		inTok := 1e-6
		outTok := 5e-6
		imgTok := 5e-5
		chImgPrice := 0.055
		group := &Group{
			ID:                        groupID,
			Platform:                  PlatformGemini,
			RateMultiplier:            1,
			AllowImageGeneration:      true,
			AllowBatchImageGeneration: true,
			ModelPricing: []ChannelModelPricing{{
				Platform:         PlatformGemini,
				Models:           []string{"*"},
				BillingMode:      BillingModeToken,
				InputPrice:       &inTok,
				OutputPrice:      &outTok,
				ImageOutputPrice: &imgTok,
			}},
		}
		channels := []Channel{{
			ID:       1,
			Name:     "ch-with-image-and-token",
			Status:   StatusActive,
			GroupIDs: []int64{groupID},
			ModelPricing: []ChannelModelPricing{
				{
					Platform:        PlatformGemini,
					Models:          []string{"gemini-2.5-flash-image"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &chImgPrice,
				},
				{
					Platform:         PlatformGemini,
					Models:           []string{"gemini-3-pro-image", "custom-token-only-model"},
					BillingMode:      BillingModeToken,
					InputPrice:       &inTok,
					OutputPrice:      &outTok,
					ImageOutputPrice: &imgTok,
				},
			},
		}}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, map[int64]*Group{groupID: group}, channels, nil)
		gid := groupID

		// Group "*" token card does not block channel BillingModeImage card
		unit, err := resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "gemini-2.5-flash-image", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, 0.055, unit, 1e-12)

		// Channel token card with ImageOutputPrice=5e-5 is ignored; falls back to catalog per-image 0.134
		unit, err = resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "gemini-3-pro-image", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, 0.134, unit, 1e-12)

		// Unpriced custom model with only token card fails closed
		_, err = resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "custom-token-only-model", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing)
	})

	t.Run("vertex and gemini resource model paths cannot bypass group or channel overrides", func(t *testing.T) {
		inTok := 1e-6
		groupPrice := 0.12
		chPrice := 0.22
		group := &Group{
			ID:                        groupID,
			Platform:                  PlatformGemini,
			RateMultiplier:            1,
			AllowImageGeneration:      true,
			AllowBatchImageGeneration: true,
			ModelPricing: []ChannelModelPricing{
				{
					Platform:    PlatformGemini,
					Models:      []string{"*"},
					BillingMode: BillingModeToken,
					InputPrice:  &inTok,
				},
				{
					Platform:        PlatformGemini,
					Models:          []string{"gemini-2.5-flash-image"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &groupPrice,
				},
			},
		}
		channels := []Channel{{
			ID:       1,
			Name:     "vertex-ch",
			Status:   StatusActive,
			GroupIDs: []int64{groupID},
			ModelPricing: []ChannelModelPricing{
				{
					Platform:    PlatformGemini,
					Models:      []string{"*"},
					BillingMode: BillingModeToken,
					InputPrice:  &inTok,
				},
				{
					Platform:        PlatformGemini,
					Models:          []string{"gemini-3-pro-image"},
					BillingMode:     BillingModePerRequest,
					PerRequestPrice: &chPrice,
				},
			},
		}}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, map[int64]*Group{groupID: group}, channels, nil)
		gid := groupID

		for _, resourceModel := range []string{
			"models/gemini-2.5-flash-image",
			"publishers/google/models/gemini-2.5-flash-image",
			"projects/demo-proj/locations/global/publishers/google/models/gemini-2.5-flash-image",
		} {
			unit, err := resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
				Provider: BatchImageProviderVertex, Model: resourceModel, GroupID: &gid, Group: group, ImageSize: "1K",
			})
			require.NoError(t, err, resourceModel)
			require.InDelta(t, 0.12, unit, 1e-12, resourceModel)
		}

		for _, resourceModel := range []string{
			"models/gemini-3-pro-image",
			"publishers/google/models/gemini-3-pro-image",
			"projects/demo-proj/locations/us-central1/publishers/google/models/gemini-3-pro-image",
		} {
			unit, err := resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
				Provider: BatchImageProviderVertex, Model: resourceModel, GroupID: &gid, Group: group, ImageSize: "1K",
			})
			require.NoError(t, err, resourceModel)
			require.InDelta(t, 0.22, unit, 1e-12, resourceModel)
		}
	})

	t.Run("rejects chat models including upstream catalog chat entries with bogus output_cost_per_image", func(t *testing.T) {
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, nil, nil, nil)

		for _, rejectedModel := range []string{
			"gemini-3.1-pro-preview",
			"gemini-3.1-pro-high",
			"gemini-3.1-pro-low",
			"gemini-3.1-pro-preview-customtools",
			"gemini-2.5-pro",
			"gemini-2.5-flash",
			"claude-sonnet-4",
			"gpt-5.4",
			"unknown-batch-image-model",
		} {
			_, err := resolver.BatchImageUnitPrice(ctx, &BatchImageJob{Model: rejectedModel})
			require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing, rejectedModel)
		}

		// Built-in gemini-nano-banana-3 works even with nil PricingService
		emptyCatalogResolver := newRealBatchImagePricingResolverForTest(t, nil, nil, nil, nil)
		unit, err := emptyCatalogResolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "publishers/google/models/gemini-nano-banana-3", ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, 0.0336, unit, 1e-12)

		// Ordinary image billing also ignores bogus chat output_cost_per_image=0.00012 and falls back to $0.134
		billingSvc := NewBillingService(&config.Config{}, pricingSvc)
		ordinary := billingSvc.CalculateImageCost("gemini-3.1-pro-preview", "1K", 1, nil, 1.0)
		require.InDelta(t, defaultImageGenerationPrice, ordinary.TotalCost, 1e-12)
	})

	t.Run("ListModels includes group/channel/catalog image models and excludes chat models even when image_price_1k is set", func(t *testing.T) {
		group1K := 0.05
		customGroupImg := 0.06
		customChannelImg := 0.07
		group := &Group{
			ID:                        groupID,
			Platform:                  PlatformGemini,
			RateMultiplier:            1,
			AllowImageGeneration:      true,
			AllowBatchImageGeneration: true,
			ImagePrice1K:              &group1K,
			ModelPricing: []ChannelModelPricing{{
				Platform:        PlatformGemini,
				Models:          []string{"custom-group-image"},
				BillingMode:     BillingModeImage,
				PerRequestPrice: &customGroupImg,
			}},
		}
		groups := map[int64]*Group{groupID: group}
		channels := []Channel{{
			ID:       1,
			Name:     "list-models-ch",
			Status:   StatusActive,
			GroupIDs: []int64{groupID},
			ModelPricing: []ChannelModelPricing{{
				Platform:        PlatformGemini,
				Models:          []string{"custom-channel-image"},
				BillingMode:     BillingModePerRequest,
				PerRequestPrice: &customChannelImg,
			}},
		}}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, groups, channels, nil)
		account := testBatchImageMappedAccount(101, AccountTypeAPIKey, map[string]any{
			"gemini-2.5-pro":                        "gemini-2.5-pro",
			"gemini-3.1-pro-preview":                "gemini-3.1-pro-preview",
			"gemini-2.5-flash-image":                "gemini-2.5-flash-image",
			"gemini-2.0-flash-exp-image-generation": "gemini-2.0-flash-exp-image-generation",
			"gemini-nano-banana-3":                  "gemini-nano-banana-3",
			"custom-group-image":                    "custom-group-image",
			"custom-channel-image":                  "custom-channel-image",
			"unpriced-custom-model":                 "unpriced-custom-model",
		})
		svc := &BatchImagePublicService{
			Repo:             newFakeBatchImageRepository(),
			AccountRepo:      &publicBatchImageAccountRepo{accounts: []Account{account}},
			GroupRepo:        &publicBatchImageGroupRepo{groups: groups},
			ProviderRegistry: NewBatchImageProviderRegistry(&publicBatchImageProvider{name: BatchImageProviderGeminiAPI}),
			Pricing:          resolver,
			Config:           &config.Config{BatchImage: config.BatchImageConfig{Enabled: true, DefaultImageSize: "1K"}},
		}

		gid := groupID
		resp, err := svc.ListModels(ctx, BatchImageOwner{UserID: 1, APIKeyID: 2, GroupID: &gid})
		require.NoError(t, err)
		gotIDs := make([]string, 0, len(resp.Data))
		for _, m := range resp.Data {
			gotIDs = append(gotIDs, m.ID)
		}
		require.Equal(t, []string{
			"custom-channel-image",
			"custom-group-image",
			"gemini-2.0-flash-exp-image-generation",
			"gemini-2.5-flash-image",
			"gemini-nano-banana-3",
		}, gotIDs)
	})

	t.Run("legacy PricingSnapshotVersion 0 settlement resolves group pricing via APIKeyRepo", func(t *testing.T) {
		legacyPrice := 0.09
		group := &Group{
			ID:                        groupID,
			Platform:                  PlatformGemini,
			AllowImageGeneration:      true,
			AllowBatchImageGeneration: true,
			ImagePrice1K:              &legacyPrice,
		}
		gid := groupID
		apiKeyID := int64(321)
		apiKeys := map[int64]*APIKey{
			apiKeyID: {ID: apiKeyID, UserID: 123, GroupID: &gid, Group: group},
		}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, map[int64]*Group{groupID: group}, nil, apiKeys)

		repo := newFakeBatchImageRepository()
		job := testSettlingBatchImageJob("imgbatch_legacy_v0")
		job.Model = "gemini-2.5-flash-image"
		job.PricingSnapshotVersion = 0
		job.SuccessCount = 2
		job.FailCount = 0
		job.ItemCount = 2
		repo.jobs[job.BatchID] = job
		billing := &fakeBatchImageBillingRepo{}
		settlement := &BatchImageSettlementService{
			Repo:        repo,
			BillingRepo: billing,
			Pricing:     resolver,
		}

		res, err := settlement.Settle(ctx, job.BatchID)
		require.NoError(t, err)
		require.InDelta(t, 0.18, res.ActualCost, 1e-12)
		require.Len(t, billing.captures, 1)
		require.InDelta(t, 0.18, billing.captures[0].ActualAmount, 1e-12)

		// Also verify GroupRepo.GetByIDLite fallback when APIKey has GroupID without hydrated Group
		unhydratedKeyID := int64(322)
		apiKeys[unhydratedKeyID] = &APIKey{ID: unhydratedKeyID, UserID: 123, GroupID: &gid, Group: nil}
		unhydratedJob := testSettlingBatchImageJob("imgbatch_legacy_v0_unhydrated")
		unhydratedJob.APIKeyID = &unhydratedKeyID
		unhydratedJob.Model = "gemini-2.5-flash-image"
		unhydratedJob.PricingSnapshotVersion = 0
		unhydratedJob.SuccessCount = 1
		unhydratedJob.FailCount = 0
		unhydratedJob.ItemCount = 1
		repo.jobs[unhydratedJob.BatchID] = unhydratedJob

		res2, err := settlement.Settle(ctx, unhydratedJob.BatchID)
		require.NoError(t, err)
		require.InDelta(t, 0.09, res2.ActualCost, 1e-12)
	})

	t.Run("exact match beats wildcard image card across resource prefixes aliases and date suffixes", func(t *testing.T) {
		wildLow := 0.04
		wildHigh := 0.30
		exactPro := 0.25
		exactFlash := 0.20
		exactBanana := 0.15
		inTok := 1e-6

		group := &Group{
			ID:                        groupID,
			Platform:                  PlatformGemini,
			RateMultiplier:            1,
			AllowImageGeneration:      true,
			AllowBatchImageGeneration: true,
			ModelPricing: []ChannelModelPricing{
				{
					Platform:        PlatformGemini,
					Models:          []string{"*"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &wildLow,
				},
				{
					Platform:        PlatformGemini,
					Models:          []string{"gemini-3-pro-image"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &exactPro,
				},
				{
					Platform:        PlatformGemini,
					Models:          []string{"gemini-2.5-flash-image"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &exactFlash,
				},
				{
					Platform:        PlatformGemini,
					Models:          []string{"gemini-nano-banana-3"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &exactBanana,
				},
			},
		}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, map[int64]*Group{groupID: group}, nil, nil)
		gid := groupID

		// Resource prefixes must hit exact gemini-3-pro-image ($0.25), NOT wildcard "*" ($0.04)
		for _, m := range []string{
			"models/gemini-3-pro-image",
			"publishers/google/models/gemini-3-pro-image",
			"google/gemini-3-pro-image",
			"projects/p/locations/global/publishers/google/models/gemini-3-pro-image",
			"gemini-3-pro-image-20260501",
		} {
			unit, err := resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
				Model: m, GroupID: &gid, Group: group, ImageSize: "1K",
			})
			require.NoError(t, err, m)
			require.InDelta(t, exactPro, unit, 1e-12, m)
		}

		// -preview alias and banana-3-* suffix must hit exact group rules ($0.20 / $0.15), NOT wildcard "*" ($0.04)
		unit, err := resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "gemini-2.5-flash-image-preview", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, exactFlash, unit, 1e-12)

		unit, err = resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "gemini-nano-banana-3-preview", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, exactBanana, unit, 1e-12)

		// Exact token card on Channel must NOT be overridden by wildcard "*" image card on Channel
		chGroupID := int64(78)
		chGroup := &Group{
			ID: chGroupID, Platform: PlatformGemini, RateMultiplier: 1,
			AllowImageGeneration: true, AllowBatchImageGeneration: true,
		}
		channels := []Channel{{
			ID: 2, Name: "wild-img-ch", Status: StatusActive, GroupIDs: []int64{chGroupID},
			ModelPricing: []ChannelModelPricing{
				{
					Platform:        PlatformGemini,
					Models:          []string{"*"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &wildHigh,
				},
				{
					Platform:        PlatformGemini,
					Models:          []string{"gemini-3-pro-image"},
					BillingMode:     BillingModeImage,
					PerRequestPrice: &exactPro,
				},
				{
					Platform:    PlatformGemini,
					Models:      []string{"gemini-2.5-flash-image"},
					BillingMode: BillingModeToken,
					InputPrice:  &inTok,
				},
			},
		}}
		chResolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, map[int64]*Group{chGroupID: chGroup}, channels, nil)

		unit, err = chResolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "publishers/google/models/gemini-3-pro-image", GroupID: &chGroupID, Group: chGroup, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, exactPro, unit, 1e-12)

		// Exact token card on gemini-2.5-flash-image falls through to catalog $0.039 for both bare and prefixed names
		for _, m := range []string{"gemini-2.5-flash-image", "publishers/google/models/gemini-2.5-flash-image", "google/gemini-2.5-flash-image"} {
			unit, err = chResolver.BatchImageUnitPrice(ctx, &BatchImageJob{
				Model: m, GroupID: &chGroupID, Group: chGroup, ImageSize: "1K",
			})
			require.NoError(t, err, m)
			require.InDelta(t, 0.039, unit, 1e-12, m)
		}
	})

	t.Run("rejects path traversal and malformed model paths in Submit and BatchImageUnitPrice", func(t *testing.T) {
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, nil, nil, nil)
		svc, _, _, _, _ := newTestBatchImagePublicService(true)
		svc.Pricing = resolver

		for _, badModel := range []string{
			"publishers/google/models/x/../gemini-3-pro-image",
			"models/x/../gemini-3-pro-image",
			"gemini-2.5-x/models/gemini-3-pro-image",
			"publishers/google/models/x/gemini-3-pro-image",
			"models/sub/gemini-3-pro-image",
			"models/",
			"publishers/google/models/",
			"gemini-2.5-flash-image?foo=bar",
			"gemini-2.5-flash-image%2f",
			"gemini-2.5-flash-image\\x",
			"gemini-2.5 flash-image",
			".",
			"-leading-dash",
		} {
			req := validBatchImageSubmitRequest()
			req.Model = badModel
			_, err := svc.Submit(ctx, testBatchImageOwner(), req, "")
			require.ErrorIs(t, err, ErrBatchImageInvalidModel, badModel)

			_, err = resolver.BatchImageUnitPrice(ctx, &BatchImageJob{Model: badModel})
			require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing, badModel)
		}

		// Public Submit also rejects arbitrary caller-supplied projects/... model paths
		req := validBatchImageSubmitRequest()
		req.Model = "projects/attacker/locations/global/publishers/google/models/gemini-2.5-flash-image"
		_, err := svc.Submit(ctx, testBatchImageOwner(), req, "")
		require.ErrorIs(t, err, ErrBatchImageInvalidModel)

		// Clean models/<id> and publishers/google/models/<id> are canonicalized to bare <id> on Submit
		for _, cleanPrefixed := range []string{
			"models/gemini-2.5-flash-image",
			"publishers/google/models/gemini-2.5-flash-image",
		} {
			req := validBatchImageSubmitRequest()
			req.Model = cleanPrefixed
			got, submitErr := svc.Submit(ctx, testBatchImageOwner(), req, "")
			require.NoError(t, submitErr, cleanPrefixed)
			require.Equal(t, "gemini-2.5-flash-image", got.Model)
		}
	})

	t.Run("enforces Channel.RestrictModels and blocks known chat models even when group image_price_1k is set", func(t *testing.T) {
		group1K := 0.05
		chFlashPrice := 0.15
		group := &Group{
			ID:                           groupID,
			Platform:                     PlatformGemini,
			RateMultiplier:               1,
			AllowImageGeneration:         true,
			AllowBatchImageGeneration:    true,
			ImagePrice1K:                 &group1K,
			BatchImageDiscountMultiplier: 0.5,
			BatchImageHoldMultiplier:     0.6,
		}
		groups := map[int64]*Group{groupID: group}
		channels := []Channel{{
			ID:             1,
			Name:           "restricted-ch",
			Status:         StatusActive,
			GroupIDs:       []int64{groupID},
			RestrictModels: true,
			ModelPricing: []ChannelModelPricing{{
				Platform:        PlatformGemini,
				Models:          []string{"gemini-2.5-flash-image"},
				BillingMode:     BillingModeImage,
				PerRequestPrice: &chFlashPrice,
			}},
		}}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, groups, channels, nil)
		svc, _, _, _, _ := newTestBatchImagePublicService(true)
		svc.GroupRepo = &publicBatchImageGroupRepo{groups: groups}
		svc.Pricing = resolver
		gid := groupID
		owner := BatchImageOwner{UserID: 11, APIKeyID: 22, GroupID: &gid}

		// Allowed model in restricted channel uses group.ImagePrice1K ($0.05)
		req := validBatchImageSubmitRequest()
		req.Model = "gemini-2.5-flash-image"
		got, err := svc.Submit(ctx, owner, req, "")
		require.NoError(t, err)
		require.InDelta(t, 0.05, got.EstimatedCost, 1e-12) // 2 items * 0.05 * 0.5

		// Disallowed model in restricted channel is rejected even when group.ImagePrice1K is set
		req.Model = "gemini-3-pro-image"
		_, err = svc.Submit(ctx, owner, req, "")
		require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing)

		// Channel.RestrictModels is ALSO enforced when BillingModelSource == "upstream" or Channel.ModelMapping remaps
		proTierPrice := 0.25
		for _, chCase := range []struct {
			name    string
			channel Channel
			rejects string
		}{
			{
				name: "billing_model_source_upstream_still_restricts",
				channel: Channel{
					ID:                 2,
					Name:               "upstream-restricted",
					Status:             StatusActive,
					GroupIDs:           []int64{groupID},
					BillingModelSource: BillingModelSourceUpstream,
					RestrictModels:     true,
					ModelPricing: []ChannelModelPricing{{
						Platform:        PlatformGemini,
						Models:          []string{"gemini-2.5-flash-image"},
						BillingMode:     BillingModeImage,
						PerRequestPrice: &chFlashPrice,
					}},
				},
				rejects: "gemini-3-pro-image",
			},
			{
				name: "channel_mapping_cannot_sneak_unrewritten_expensive_model_past_restriction",
				channel: Channel{
					ID:                 3,
					Name:               "mapped-restricted",
					Status:             StatusActive,
					GroupIDs:           []int64{groupID},
					BillingModelSource: BillingModelSourceChannelMapped,
					RestrictModels:     true,
					ModelMapping: map[string]map[string]string{
						PlatformGemini: {"gemini-3-pro-image": "gemini-2.5-flash-image"},
					},
					ModelPricing: []ChannelModelPricing{{
						Platform:        PlatformGemini,
						Models:          []string{"gemini-2.5-flash-image"},
						BillingMode:     BillingModeImage,
						PerRequestPrice: &chFlashPrice,
					}},
				},
				rejects: "gemini-3-pro-image",
			},
			{
				name: "channel_mapping_to_virtual_tier_does_not_leak_catalog_price_under_restriction",
				channel: Channel{
					ID:                 4,
					Name:               "virtual-tier-restricted",
					Status:             StatusActive,
					GroupIDs:           []int64{groupID},
					BillingModelSource: BillingModelSourceChannelMapped,
					RestrictModels:     true,
					ModelMapping: map[string]map[string]string{
						PlatformGemini: {"gemini-2.5-flash-image": "pro-tier"},
					},
					ModelPricing: []ChannelModelPricing{{
						Platform:        PlatformGemini,
						Models:          []string{"pro-tier"},
						BillingMode:     BillingModeImage,
						PerRequestPrice: &proTierPrice,
					}},
				},
				rejects: "gemini-2.5-flash-image",
			},
		} {
			t.Run(chCase.name, func(t *testing.T) {
				caseResolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, groups, []Channel{chCase.channel}, nil)
				svc.Pricing = caseResolver
				req.Model = chCase.rejects
				_, submitErr := svc.Submit(ctx, owner, req, "")
				require.ErrorIs(t, submitErr, ErrBatchImageSettlementPricingMissing)
				_, unitErr := caseResolver.BatchImageUnitPrice(ctx, &BatchImageJob{
					Model: chCase.rejects, GroupID: &gid, Group: group, ImageSize: "1K",
				})
				require.ErrorIs(t, unitErr, ErrBatchImageSettlementPricingMissing)
			})
		}

		// Now test unrestricted group with image_price_1k: rejects both catalog chat models AND unlisted Google text-chat models
		unrestrictedResolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, groups, nil, nil)
		svc.Pricing = unrestrictedResolver

		for _, chatModel := range []string{
			"gemini-2.5-pro",
			"gemini-3.1-pro-preview",
			"gemini-3.1-pro",
			"gemini-3-pro",
			"gemini-2.5-pro-preview-06-05",
			"gemini-1.5-pro",
			"gemma-3-27b-it",
			"claude-sonnet-4",
			"unpriced-custom-model",
		} {
			req.Model = chatModel
			_, err = svc.Submit(ctx, owner, req, "")
			require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing, chatModel)
		}

		// Unlisted future Gemini / Imagen image models work consistently in BOTH Submit and ListModels with group.ImagePrice1K
		for _, unlistedImgModel := range []string{"gemini-3.5-flash-image-preview", "imagen-4.0-generate-001"} {
			req.Model = unlistedImgModel
			got, err = svc.Submit(ctx, owner, req, "")
			require.NoError(t, err, unlistedImgModel)
			require.InDelta(t, 0.05, got.EstimatedCost, 1e-12, unlistedImgModel)

			unit, unitErr := unrestrictedResolver.BatchImageUnitPrice(ctx, &BatchImageJob{
				Model: unlistedImgModel, GroupID: &gid, Group: group, ImageSize: "1K",
			})
			require.NoError(t, unitErr, unlistedImgModel)
			require.InDelta(t, 0.05, unit, 1e-12, unlistedImgModel)
		}

		// Lowercase / empty ImageSize passed directly to resolvePricingSnapshot normalizes to 1K (not 2K)
		price2K := 0.99
		group.ImagePrice2K = &price2K
		for _, sz := range []string{"", "1k", "1K"} {
			snap, snapErr := svc.resolvePricingSnapshot(ctx, owner, group, BatchImageSubmitRequest{
				Model: "gemini-2.5-flash-image", ImageSize: sz, Items: []BatchImageSubmitItem{{CustomID: "1", Prompt: "x"}},
			}, BatchImageProviderGeminiAPI, nil)
			require.NoError(t, snapErr, sz)
			require.InDelta(t, 0.05, snap.BaseUnitPrice, 1e-12, sz)
		}
	})

	t.Run("untiered intervals beat fallback per_request_price and custom modeless catalog entries scale by size", func(t *testing.T) {
		customPricingSvc := &PricingService{}
		data, err := customPricingSvc.parsePricingData([]byte(`{
			"custom-override-image": {
				"output_cost_per_image": 0.04
			}
		}`))
		require.NoError(t, err)
		customPricingSvc.pricingData = data

		intervalPrice := 0.12
		fallbackPrice := 0.02
		maxTok := 10000
		group := &Group{
			ID:                        groupID,
			Platform:                  PlatformGemini,
			RateMultiplier:            1,
			AllowImageGeneration:      true,
			AllowBatchImageGeneration: true,
			ModelPricing: []ChannelModelPricing{{
				Platform:        PlatformGemini,
				Models:          []string{"untiered-interval-image"},
				BillingMode:     BillingModePerRequest,
				PerRequestPrice: &fallbackPrice,
				Intervals: []PricingInterval{
					{MinTokens: 0, MaxTokens: &maxTok, PerRequestPrice: &intervalPrice},
				},
			}},
		}
		resolver := newRealBatchImagePricingResolverForTest(t, customPricingSvc, map[int64]*Group{groupID: group}, nil, nil)
		gid := groupID

		// Untiered interval (0.12) wins over fallback PerRequestPrice (0.02)
		unit, err := resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "untiered-interval-image", GroupID: &gid, Group: group, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, 0.12, unit, 1e-12)

		// Custom override entry without "mode" (Mode == "") resolves and scales across 1K/2K/4K/8K
		for _, tc := range []struct {
			size string
			want float64
		}{
			{"1K", 0.04},
			{"2K", 0.06},
			{"4K", 0.08},
			{"8K", 0.16},
		} {
			unit, err = resolver.BatchImageUnitPrice(ctx, &BatchImageJob{
				Model: "custom-override-image", ImageSize: tc.size,
			})
			require.NoError(t, err, tc.size)
			require.InDelta(t, tc.want, unit, 1e-12, tc.size)
		}

		// Synchronous CalculateImageCost preserves multi-segment, provider-keyed, and @-versioned catalog lookups
		syncPricingSvc := &PricingService{}
		syncData, err := syncPricingSvc.parsePricingData([]byte(`{
			"gemini-2.5-flash-image": {
				"output_cost_per_image": 0.039,
				"mode": "image_generation"
			},
			"black-forest-labs/flux-1-schnell": {
				"output_cost_per_image": 0.003,
				"mode": "image_generation"
			},
			"vertex_ai/imagegeneration@006": {
				"output_cost_per_image": 0.02,
				"mode": "image_generation"
			}
		}`))
		require.NoError(t, err)
		syncPricingSvc.pricingData = syncData
		syncBilling := NewBillingService(&config.Config{}, syncPricingSvc)

		require.InDelta(t, 0.039, syncBilling.CalculateImageCost("openrouter/google/gemini-2.5-flash-image", "1K", 1, nil, 1).TotalCost, 1e-12)
		require.InDelta(t, 0.003, syncBilling.CalculateImageCost("black-forest-labs/flux-1-schnell", "1K", 1, nil, 1).TotalCost, 1e-12)
		require.InDelta(t, 0.02, syncBilling.CalculateImageCost("vertex_ai/imagegeneration@006", "1K", 1, nil, 1).TotalCost, 1e-12)

		// Single high-context untiered interval (MinTokens >= 1) does NOT override explicit PerRequestPrice
		highCtxGroup := &Group{
			ID: groupID, Platform: PlatformGemini, RateMultiplier: 1,
			AllowImageGeneration: true, AllowBatchImageGeneration: true,
			ModelPricing: []ChannelModelPricing{{
				Platform:        PlatformGemini,
				Models:          []string{"high-ctx-untiered-image"},
				BillingMode:     BillingModePerRequest,
				PerRequestPrice: &fallbackPrice, // 0.02 default
				Intervals: []PricingInterval{
					{MinTokens: 128000, PerRequestPrice: &intervalPrice}, // 0.12 only above 128k
				},
			}},
		}
		highCtxResolver := newRealBatchImagePricingResolverForTest(t, customPricingSvc, map[int64]*Group{groupID: highCtxGroup}, nil, nil)
		unit, err = highCtxResolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "high-ctx-untiered-image", GroupID: &gid, Group: highCtxGroup, ImageSize: "1K",
		})
		require.NoError(t, err)
		require.InDelta(t, fallbackPrice, unit, 1e-12)
	})

	t.Run("Group.ModelPricing cannot bypass Channel.RestrictModels and wildcard image cards reject chat models", func(t *testing.T) {
		groupCardPrice := 0.08
		wildImgPrice := 0.04
		group1K := 0.05
		chFlashPrice := 0.15

		// 1) Channel.RestrictModels blocks gemini-3-pro-image even when Group.ModelPricing has an exact or "*" image card
		restrictedGroup := &Group{
			ID: groupID, Platform: PlatformGemini, RateMultiplier: 1,
			AllowImageGeneration: true, AllowBatchImageGeneration: true,
			BatchImageDiscountMultiplier: 0.5, BatchImageHoldMultiplier: 0.6,
			ModelPricing: []ChannelModelPricing{
				{Platform: PlatformGemini, Models: []string{"gemini-3-pro-image"}, BillingMode: BillingModeImage, PerRequestPrice: &groupCardPrice},
				{Platform: PlatformGemini, Models: []string{"*"}, BillingMode: BillingModeImage, PerRequestPrice: &wildImgPrice},
			},
		}
		restrictedGroups := map[int64]*Group{groupID: restrictedGroup}
		restrictedCh := []Channel{{
			ID: 1, Name: "strict-ch", Status: StatusActive, GroupIDs: []int64{groupID}, RestrictModels: true,
			ModelPricing: []ChannelModelPricing{{
				Platform: PlatformGemini, Models: []string{"gemini-2.5-flash-image"}, BillingMode: BillingModeImage, PerRequestPrice: &chFlashPrice,
			}},
		}}
		strictResolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, restrictedGroups, restrictedCh, nil)
		svc, _, _, _, _ := newTestBatchImagePublicService(true)
		svc.GroupRepo = &publicBatchImageGroupRepo{groups: restrictedGroups}
		svc.Pricing = strictResolver
		gid := groupID
		owner := BatchImageOwner{UserID: 11, APIKeyID: 22, GroupID: &gid}

		req := validBatchImageSubmitRequest()
		req.Model = "gemini-3-pro-image"
		_, err := svc.Submit(ctx, owner, req, "")
		require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing)
		_, err = strictResolver.BatchImageUnitPrice(ctx, &BatchImageJob{
			Model: "gemini-3-pro-image", GroupID: &gid, Group: restrictedGroup, ImageSize: "1K",
		})
		require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing)

		// Allowed model in restricted channel uses Group wildcard ($0.04) since it passes restriction + eligibility
		req.Model = "gemini-2.5-flash-image"
		got, err := svc.Submit(ctx, owner, req, "")
		require.NoError(t, err)
		require.InDelta(t, 0.04, got.EstimatedCost, 1e-12) // 2 * 0.04 * 0.5

		// 2) Wildcard "*" / "gemini-*" image cards on Group or Channel (even with ImagePrice1K) reject chat/text models
		wildGroup := &Group{
			ID: groupID, Platform: PlatformGemini, RateMultiplier: 1,
			AllowImageGeneration: true, AllowBatchImageGeneration: true,
			ImagePrice1K: &group1K, BatchImageDiscountMultiplier: 0.5, BatchImageHoldMultiplier: 0.6,
			ModelPricing: []ChannelModelPricing{{
				Platform: PlatformGemini, Models: []string{"*"}, BillingMode: BillingModeImage, PerRequestPrice: &wildImgPrice,
			}},
		}
		wildGroups := map[int64]*Group{groupID: wildGroup}
		wildCh := []Channel{{
			ID: 2, Name: "wild-ch", Status: StatusActive, GroupIDs: []int64{groupID},
			ModelPricing: []ChannelModelPricing{{
				Platform: PlatformGemini, Models: []string{"gemini-*", "*"}, BillingMode: BillingModeImage, PerRequestPrice: &wildImgPrice,
			}},
		}}
		wildResolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, wildGroups, wildCh, nil)
		svc.GroupRepo = &publicBatchImageGroupRepo{groups: wildGroups}
		svc.Pricing = wildResolver

		for _, chatModel := range []string{
			"gemini-2.5-pro",
			"gemini-3.1-pro-preview",
			"gemini-3.1-pro",
			"gemini-3-pro",
			"gemma-3-27b-it",
			"claude-sonnet-4",
		} {
			req.Model = chatModel
			_, err = svc.Submit(ctx, owner, req, "")
			require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing, chatModel)
			_, err = wildResolver.BatchImageUnitPrice(ctx, &BatchImageJob{
				Model: chatModel, GroupID: &gid, Group: wildGroup, ImageSize: "1K",
			})
			require.ErrorIs(t, err, ErrBatchImageSettlementPricingMissing, chatModel)
		}
	})

	t.Run("ListModels and Submit enforce Group.ModelAllowlist and 1-to-1 model canonicalization", func(t *testing.T) {
		group := &Group{
			ID: groupID, Platform: PlatformGemini, RateMultiplier: 1,
			AllowImageGeneration: true, AllowBatchImageGeneration: true,
			BatchImageDiscountMultiplier: 0.5, BatchImageHoldMultiplier: 0.6,
			ModelAllowlist: GroupModelAllowlist{
				Enabled: true,
				Models:  []string{"gemini-2.5-flash-image"},
			},
		}
		groups := map[int64]*Group{groupID: group}
		resolver := newRealBatchImagePricingResolverForTest(t, pricingSvc, groups, nil, nil)
		account := testBatchImageMappedAccount(101, AccountTypeAPIKey, map[string]any{
			"gemini-2.5-flash-image":        "gemini-2.5-flash-image",
			"models/gemini-2.5-flash-image": "gemini-2.5-flash-image",
			"models/gemini-3.1-flash-image": "gemini-3.1-flash-image",
			"google/gemini-2.5-flash-image": "gemini-2.5-flash-image",
			"projects/p/locations/global/publishers/google/models/gemini-2.5-flash-image": "gemini-2.5-flash-image",
			"gemini-3-pro-image": "gemini-3-pro-image",
		})
		svc, _, _, _, _ := newTestBatchImagePublicService(true)
		svc.AccountRepo = &publicBatchImageAccountRepo{accounts: []Account{account}}
		svc.GroupRepo = &publicBatchImageGroupRepo{groups: groups}
		svc.Pricing = resolver
		gid := groupID
		owner := BatchImageOwner{UserID: 11, APIKeyID: 22, GroupID: &gid}

		// ListModels deduplicates canonicalized gemini-2.5-flash-image per provider, excludes disallowed gemini-3-pro-image & unsubmittable prefixes
		modelsResp, err := svc.ListModels(ctx, owner)
		require.NoError(t, err)
		require.Equal(t, []BatchImagePublicModel{
			{ID: "gemini-2.5-flash-image", Object: "image.batch.model", Provider: BatchImageProviderGeminiAPI},
			{ID: "gemini-2.5-flash-image", Object: "image.batch.model", Provider: BatchImageProviderVertex},
		}, modelsResp.Data)

		// Submit rejects model outside Group.ModelAllowlist even when submitted with resource prefix
		for _, blocked := range []string{"gemini-3-pro-image", "models/gemini-3-pro-image", "publishers/google/models/gemini-3-pro-image"} {
			req := validBatchImageSubmitRequest()
			req.Model = blocked
			_, submitErr := svc.Submit(ctx, owner, req, "")
			require.Error(t, submitErr, blocked)
			require.Contains(t, submitErr.Error(), "MODEL_NOT_ALLOWED", blocked)
		}

		// Account with ONLY prefixed "models/gemini-3.1-flash-image" (where bare "gemini-3.1-flash-image" fails account.IsModelSupported)
		// is excluded from ListModels so ListModels never advertises a model that Submit would reject
		group.ModelAllowlist.Enabled = false
		prefixedOnlyAcct := testBatchImageMappedAccount(102, AccountTypeAPIKey, map[string]any{
			"models/gemini-3.1-flash-image": "gemini-3.1-flash-image",
		})
		svc.AccountRepo = &publicBatchImageAccountRepo{accounts: []Account{prefixedOnlyAcct}}
		modelsResp, err = svc.ListModels(ctx, owner)
		require.NoError(t, err)
		require.Empty(t, modelsResp.Data)
	})

	t.Run("Vertex settlement UsageLog separates TotalCost ActualCost AccountStatsCost and non-unit multipliers", func(t *testing.T) {
		repo := newFakeBatchImageRepository()
		job := testSettlingBatchImageJob("imgbatch_vertex_accounting")
		job.Provider = BatchImageProviderVertex
		job.Model = "gemini-3-pro-image"
		job.PricingSnapshotVersion = 1
		job.ItemCount = 10
		job.SuccessCount = 10
		job.FailCount = 0
		job.BaseUnitPrice = 0.134
		job.GroupRateMultiplier = 2.0
		job.AccountRateMultiplier = 1.5
		job.BatchDiscountMultiplier = 0.5
		job.HoldMultiplier = 0.6
		// BillableUnitPrice = 0.134 * 2.0 * 1.5 * 0.5 = 0.201 -> 10 items = 2.01
		job.BillableUnitPrice = 0.201
		job.HoldUnitPrice = 0.2412
		hold := 2.412
		job.HoldAmount = &hold
		job.EstimatedCost = 2.01
		repo.jobs[job.BatchID] = job

		billing := &fakeBatchImageBillingRepo{}
		usageLogs := &openAIRecordUsageLogRepoStub{}
		settlement := &BatchImageSettlementService{
			Repo:         repo,
			BillingRepo:  billing,
			UsageLogRepo: usageLogs,
			Pricing:      newRealBatchImagePricingResolverForTest(t, pricingSvc, nil, nil, nil),
		}

		res, err := settlement.Settle(ctx, job.BatchID)
		require.NoError(t, err)
		require.InDelta(t, 2.01, res.ActualCost, 1e-12)
		require.NotNil(t, usageLogs.lastLog)
		// TotalCost = 10 * 0.134 = 1.34 (unmultiplied base cost)
		require.InDelta(t, 1.34, usageLogs.lastLog.TotalCost, 1e-12)
		// RateMultiplier = 2.0 * 1.5 * 0.5 = 1.5 -> TotalCost(1.34) * RateMultiplier(1.5) == ActualCost(2.01)
		require.InDelta(t, 1.5, usageLogs.lastLog.RateMultiplier, 1e-12)
		require.InDelta(t, 2.01, usageLogs.lastLog.ActualCost, 1e-12)
		// AccountStatsCost = 1.34 * 0.5 = 0.67 (excludes GroupRateMultiplier=2.0 and is NOT pre-multiplied by AccountRateMultiplier=1.5)
		require.NotNil(t, usageLogs.lastLog.AccountStatsCost)
		require.InDelta(t, 0.67, *usageLogs.lastLog.AccountStatsCost, 1e-12)
		require.NotNil(t, usageLogs.lastLog.AccountRateMultiplier)
		require.InDelta(t, 1.5, *usageLogs.lastLog.AccountRateMultiplier, 1e-12)
		require.Equal(t, "vertex:batchPredictionJobs", batchImageDerefString(usageLogs.lastLog.UpstreamEndpoint))
	})
}

func joinJSONLLines(lines []string) string {
	out := ""
	for _, line := range lines {
		out += line + "\n"
	}
	return out
}
