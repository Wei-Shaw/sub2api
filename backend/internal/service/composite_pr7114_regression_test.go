//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

// P0-1 回归：非 composite 的国产/OpenCode/Ollama 分组（及无具体回退模型的账号）
// 配置带显式单价的 "*" 通配卡片时，claude-* 请求必须按该显式单价入账，不得静默归零。
func TestHostedModels_WildcardExplicitRateCardBillsExplicitRateNotZero(t *testing.T) {
	catalog := `{
		"claude-sonnet-4-5": {"input_cost_per_token": 3e-06, "output_cost_per_token": 15e-06, "litellm_provider": "anthropic", "mode": "chat"},
		"qwen3.5:397b": {"input_cost_per_token": 0.60e-06, "output_cost_per_token": 3.60e-06, "litellm_provider": "ollama", "mode": "chat"}
	}`
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	bs := NewBillingService(cfg, newStubPricingServiceFromJSON(t, catalog))

	t.Run("non_composite_zhipu_per_request_wildcard_bills_per_request_rate", func(t *testing.T) {
		groupID := int64(9601)
		perReq := 0.05
		group := &Group{
			ID:             groupID,
			Platform:       PlatformZhipu,
			Status:         StatusActive,
			Hydrated:       true,
			RateMultiplier: 1,
			ModelPricing: []ChannelModelPricing{{
				Models:          []string{"*"},
				BillingMode:     BillingModePerRequest,
				PerRequestPrice: &perReq,
			}},
		}
		apiKey := &APIKey{ID: 1, GroupID: &groupID, Group: group, User: &User{ID: 1}}
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		oaSvc := &OpenAIGatewayService{
			cfg:            cfg,
			usageLogRepo:   usageRepo,
			userRepo:       &openAIRecordUsageUserRepoStub{},
			billingService: bs,
			resolver:       NewModelPricingResolver(nil, bs),
		}
		err := oaSvc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:     "zhipu_wildcard_per_req",
				Model:         "claude-sonnet-4-5",
				BillingModel:  "claude-sonnet-4-5",
				UpstreamModel: "claude-sonnet-4-5",
				Usage:         OpenAIUsage{InputTokens: 10_000, OutputTokens: 2_000},
			},
			APIKey:        apiKey,
			User:          apiKey.User,
			Account:       &Account{ID: 21, Platform: PlatformZhipu, Type: AccountTypeAPIKey},
			QuotaPlatform: PlatformZhipu,
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, 0.05, usageRepo.lastLog.TotalCost, 1e-9, "explicit '*' per-request rate must not drop to $0")
	})

	t.Run("ollama_cloud_explicit_token_wildcard_passes_preflight_and_bills", func(t *testing.T) {
		groupID := int64(9602)
		inRate := 1e-6
		outRate := 4e-6
		group := &Group{
			ID:             groupID,
			Platform:       PlatformOllamaCloud,
			Status:         StatusActive,
			Hydrated:       true,
			RateMultiplier: 1,
			ModelPricing: []ChannelModelPricing{{
				Models:      []string{"*"},
				BillingMode: BillingModeToken,
				InputPrice:  &inRate,
				OutputPrice: &outRate,
			}},
		}
		resolver := NewModelPricingResolver(nil, bs)
		ctx := context.WithValue(context.Background(), ctxkey.Group, group)
		require.False(t, ollamaCloudModelUnpricedForBilling(ctx, resolver, "claude-sonnet-4-5"),
			"explicit token rate on '*' card must pass preflight")

		apiKey := &APIKey{ID: 2, GroupID: &groupID, Group: group, User: &User{ID: 1}}
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
		svc.billingService = bs
		svc.resolver = resolver
		err := svc.RecordUsage(ctx, &RecordUsageInput{
			Result: &ForwardResult{
				RequestID:     "ollama_wildcard_token_rate",
				Model:         "claude-sonnet-4-5",
				UpstreamModel: "claude-sonnet-4-5",
				Usage:         ClaudeUsage{InputTokens: 100_000, OutputTokens: 10_000},
				Duration:      time.Second,
			},
			QuotaPlatform: PlatformOllamaCloud,
			APIKey:        apiKey,
			User:          apiKey.User,
			Account:       &Account{ID: 22, Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey},
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, 0.14, usageRepo.lastLog.TotalCost, 1e-9, "100k*$1e-6 + 10k*$4e-6 = $0.14")
	})

	t.Run("composite_alias_still_prefers_concrete_model_card_over_wildcard_card", func(t *testing.T) {
		groupID := int64(9603)
		compGroup := &Group{ID: groupID, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
		specificIn, specificOut := 0.5e-6, 2.0e-6
		wildIn, wildOut := 5.0e-6, 15.0e-6
		ch := Channel{
			ID:       9610,
			Status:   StatusActive,
			GroupIDs: []int64{groupID},
			ModelPricing: []ChannelModelPricing{
				{Platform: PlatformOllamaCloud, Models: []string{"qwen3.5:397b"}, BillingMode: BillingModeToken, InputPrice: &specificIn, OutputPrice: &specificOut},
				{Platform: PlatformOllamaCloud, Models: []string{"*"}, BillingMode: BillingModeToken, InputPrice: &wildIn, OutputPrice: &wildOut},
			},
		}
		chSvc := &ChannelService{}
		chSvc.cache.Store(populateChannelCache([]Channel{ch}, map[int64]string{groupID: PlatformComposite}))
		resolver := NewModelPricingResolver(chSvc, bs)
		apiKey := &APIKey{ID: 3, GroupID: &groupID, Group: compGroup, User: &User{ID: 1}}
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		oaSvc := &OpenAIGatewayService{
			cfg:            cfg,
			usageLogRepo:   usageRepo,
			userRepo:       &openAIRecordUsageUserRepoStub{},
			billingService: bs,
			channelService: chSvc,
			resolver:       resolver,
		}
		err := oaSvc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:     "comp_concrete_wins",
				Model:         "claude-sonnet-4-5",
				BillingModel:  "qwen3.5:397b",
				UpstreamModel: "qwen3.5:397b",
				Usage:         OpenAIUsage{InputTokens: 100_000, OutputTokens: 10_000},
			},
			APIKey:        apiKey,
			User:          apiKey.User,
			Account:       &Account{ID: 23, Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey},
			QuotaPlatform: PlatformOllamaCloud,
			ChannelUsageFields: ChannelUsageFields{
				OriginalModel:      "claude-sonnet-4-5",
				ChannelMappedModel: "claude-sonnet-4-5",
				BillingModelSource: BillingModelSourceRequested,
			},
		})
		require.NoError(t, err)
		require.InDelta(t, 0.07, usageRepo.lastLog.TotalCost, 1e-9, "concrete qwen3.5:397b card ($0.07) must win over '*' ($0.65)")
	})
}

// P0-4 回归：生产目录始终含 DefaultTestModel("gpt-5.4") 与家族兜底模型，
// 带 ":tag" 的模型必须先命中剥 tag 确定性基础价，不得被第一轮模糊/catch-all 短路。
func TestGetModelPricing_ColonTaggedModelsNotShortCircuitedByProductionCatalog(t *testing.T) {
	catalog := `{
		"gpt-5.4": {"input_cost_per_token": 2.5e-06, "output_cost_per_token": 15e-06, "litellm_provider": "openai", "mode": "chat"},
		"gpt-4.1": {"input_cost_per_token": 2.0e-06, "output_cost_per_token": 8.0e-06, "litellm_provider": "openai", "mode": "chat"},
		"gpt-4.1-nano": {"input_cost_per_token": 0.10e-06, "output_cost_per_token": 0.40e-06, "litellm_provider": "openai", "mode": "chat"},
		"gpt-4o-mini": {"input_cost_per_token": 0.15e-06, "output_cost_per_token": 0.60e-06, "litellm_provider": "openai", "mode": "chat"},
		"claude-haiku-4-5": {"input_cost_per_token": 1.0e-06, "output_cost_per_token": 5.0e-06, "litellm_provider": "anthropic", "mode": "chat"},
		"claude-3-haiku-20240307": {"input_cost_per_token": 0.25e-06, "output_cost_per_token": 1.25e-06, "litellm_provider": "anthropic", "mode": "chat"}
	}`
	bs := NewBillingService(&config.Config{}, newStubPricingServiceFromJSON(t, catalog))

	pMini, err := bs.getModelPricingAt("gpt-4o-mini:free", ollamaPricingAt)
	require.NoError(t, err)
	require.InDelta(t, 0.15e-6, pMini.InputPricePerToken, 1e-12, "must hit gpt-4o-mini, not gpt-5.4 catch-all")
	require.InDelta(t, 0.60e-6, pMini.OutputPricePerToken, 1e-12)

	pNano, err := bs.getModelPricingAt("gpt-4.1-nano:latest", ollamaPricingAt)
	require.NoError(t, err)
	require.InDelta(t, 0.10e-6, pNano.InputPricePerToken, 1e-12, "must hit gpt-4.1-nano, not gpt-4.1")

	pHaiku, err := bs.getModelPricingAt("claude-haiku-4-5:latest", ollamaPricingAt)
	require.NoError(t, err)
	require.InDelta(t, 1.0e-6, pHaiku.InputPricePerToken, 1e-12, "must hit claude-haiku-4-5, not claude-3-haiku family fallback")

	_, err = bs.getModelPricingAt("gpt-j:6b", ollamaPricingAt)
	require.ErrorIs(t, err, ErrModelPricingUnavailable, "unpriced tagged gpt-* must fail closed, not bill at gpt-5.4")

	// 二轮回归：即便动态价格表包含 $0 的家族基名占位（如本地 ollama 的 "gpt-oss": $0），
	// "gpt-oss:120b-cloud" 仍须命中内置 $0.15/$0.60 正价，不得被剥 tag 二级 $0 占位遮蔽。
	zeroBaseCatalog := `{
		"gpt-oss": {"input_cost_per_token": 0.0, "output_cost_per_token": 0.0, "litellm_provider": "ollama", "mode": "chat"}
	}`
	bsZeroBase := NewBillingService(&config.Config{}, newStubPricingServiceFromJSON(t, zeroBaseCatalog))
	pCloud, err := bsZeroBase.getModelPricingAt("gpt-oss:120b-cloud", ollamaPricingAt)
	require.NoError(t, err)
	require.InDelta(t, 0.15e-6, pCloud.InputPricePerToken, 1e-12, "$0 base placeholder must not shadow gpt-oss:120b-cloud fallback")
}

// P0-3 回归：生产环境默认开启 grok_cross_client_model_map_enabled=true 时，空映射 Grok
// 账号不得在 composite 组内把跨端桥接通配（gpt-* / claude-*）当作归属声明。
func TestCompositeGrokRuntimeCrossClientDefaultDoesNotHijackClaudeOrGPT(t *testing.T) {
	prevOpts := xai.RuntimeModelMappingOptions()
	t.Cleanup(func() { xai.SetRuntimeModelMappingOptions(prevOpts) })
	xai.SetRuntimeModelMappingOptions(xai.ModelMappingOptions{
		DefaultText:          "grok-4.6",
		EnableCrossClientMap: true,
	})

	unmappedGrok := Account{ID: 1, Platform: PlatformGrok, Type: AccountTypeAPIKey}
	mixedAntigravity := Account{ID: 2, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Extra: map[string]any{"mixed_scheduling": true}}
	require.Equal(t, CompositeClaimExplicit, CompositeAccountClaimStrength(&unmappedGrok, "grok-4.3"))
	require.Equal(t, CompositeClaimNone, CompositeAccountClaimStrength(&unmappedGrok, "claude-sonnet-4-5"))
	require.Equal(t, CompositeClaimNone, CompositeAccountClaimStrength(&unmappedGrok, "gpt-5.4"))

	const groupID = int64(9611)
	resolver, _ := newOllamaOwnershipResolver(
		compositeOwnershipScopedRecord{groupID: groupID, platform: PlatformGrok, schedulable: true, account: unmappedGrok},
		compositeOwnershipScopedRecord{groupID: groupID, platform: PlatformAntigravity, schedulable: true, account: mixedAntigravity},
	)
	decision, err := resolver.Resolve(context.Background(), groupID, "claude-sonnet-4-5", CompositeRouteEndpointMessages)
	require.NoError(t, err)
	require.True(t, decision.Matched)
	require.Equal(t, PlatformAnthropic, decision.TargetPlatform, "must fall through to detector->anthropic for mixed antigravity, never hijacked by unmapped grok")

	explicitWildcardGrok := Account{
		ID:          3,
		Platform:    PlatformGrok,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"model_mapping": map[string]any{"gpt-*": "grok-4.6"}},
	}
	require.Equal(t, CompositeClaimWildcard, CompositeAccountClaimStrength(&explicitWildcardGrok, "gpt-5.4"),
		"admin-configured explicit wildcard on Grok account must still be respected")
}

// P1-6 / P1-7 / 后缀归一回归：
// 1) 池临时限流诊断按候选平台集合查询，不因组内无关平台账号误报 404 model_not_found；
// 2) OpenAI OAuth 透传账号在池内不劫持自定义公开别名；
// 3) OpenAI 族池 /v1/messages 剥离推理后缀后仍能命中账号级公开模型声明。
func TestCompositePool_DiagnosisAndOAuthPassthroughAndReasoningSuffix(t *testing.T) {
	groupID := int64(9620)
	resetAt := time.Now().Add(45 * time.Second)
	zhipuAcc := Account{
		ID:               9621,
		Platform:         PlatformZhipu,
		Type:             AccountTypeAPIKey,
		Status:           StatusActive,
		Schedulable:      true,
		GroupIDs:         []int64{groupID},
		RateLimitResetAt: &resetAt,
		Credentials:      map[string]any{"model_mapping": map[string]any{"glm-5.3": "glm-5.3", "gpt-5.4-high": "glm-5.3"}},
	}
	ollamaAcc := Account{
		ID:               9622,
		Platform:         PlatformOllamaCloud,
		Type:             AccountTypeAPIKey,
		Status:           StatusActive,
		Schedulable:      true,
		GroupIDs:         []int64{groupID},
		RateLimitResetAt: &resetAt,
		Credentials:      map[string]any{"model_mapping": map[string]any{"glm-5.3": "glm-5.3"}},
	}
	unrelatedOpenAIOAuth := Account{
		ID:          9623,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		GroupIDs:    []int64{groupID},
	}

	scopedRepo := &compositeOwnershipScopedRepo{records: []compositeOwnershipScopedRecord{
		{groupID: groupID, platform: PlatformZhipu, schedulable: true, account: zhipuAcc},
		{groupID: groupID, platform: PlatformOllamaCloud, schedulable: true, account: ollamaAcc},
		{groupID: groupID, platform: PlatformOpenAI, schedulable: true, account: unrelatedOpenAIOAuth},
	}}
	poolCtx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched:               true,
		Source:                CompositeRouteSourceAccountPool,
		GroupID:               groupID,
		PublicModel:           "glm-5.3",
		CandidatePlatforms:    []string{PlatformOllamaCloud, PlatformZhipu},
		RequiredClaimStrength: CompositeClaimExplicit,
	})

	oaSvc := &OpenAIGatewayService{accountRepo: scopedRepo, cfg: &config.Config{}}
	oaDiag := oaSvc.DiagnoseModelAvailabilityForPlatform(poolCtx, &groupID, "glm-5.3", PlatformOpenAI)
	require.True(t, oaDiag.HasAccountsInPool)
	require.True(t, oaDiag.HasModelSupport, "transiently rate-limited pool must NOT diagnose HasModelSupport=false via unrelated openai OAuth account")
	require.Greater(t, oaDiag.RetryAfterSeconds, 0)

	gwSvc := &GatewayService{accountRepo: scopedRepo, cfg: &config.Config{}}
	gwDiag := gwSvc.DiagnoseModelAvailabilityForPlatform(poolCtx, &groupID, "glm-5.3", PlatformComposite)
	require.True(t, gwDiag.HasAccountsInPool)
	require.True(t, gwDiag.HasModelSupport)
	require.Greater(t, gwDiag.RetryAfterSeconds, 0)

	aliasPoolCtx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched:               true,
		Source:                CompositeRouteSourceAccountPool,
		GroupID:               groupID,
		PublicModel:           "team-sonnet",
		CandidatePlatforms:    []string{PlatformOpenAI, PlatformZhipu},
		RequiredClaimStrength: CompositeClaimExplicit,
	})
	oauthPassthrough := &Account{
		ID:       9624,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"openai_oauth_passthrough": true},
	}
	require.False(t, openAISchedulingModelSupported(aliasPoolCtx, oauthPassthrough, "team-sonnet", false))
	require.False(t, gwSvc.gatewaySchedulingModelSupported(aliasPoolCtx, oauthPassthrough, "team-sonnet"))

	suffixPoolCtx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched:               true,
		Source:                CompositeRouteSourceAccountPool,
		GroupID:               groupID,
		PublicModel:           "gpt-5.4-high",
		CandidatePlatforms:    []string{PlatformOpenAI, PlatformZhipu},
		RequiredClaimStrength: CompositeClaimExplicit,
	})
	require.True(t, openAISchedulingModelSupported(suffixPoolCtx, &zhipuAcc, "gpt-5.4", false),
		"Messages suffix-normalized routingModel ('gpt-5.4') must still match public claim 'gpt-5.4-high'")
}
