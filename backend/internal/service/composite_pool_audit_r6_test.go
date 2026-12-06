//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

// C1：composite 账号池不改写请求体 model 时，通用链与 OpenAI 链对未识别公开别名或
// LiteLLM $0 占位条目均必须按实际转发的具体模型计费，且通配倍率卡不得误留别名。
func TestCompositePoolPublicAliasBilling_BothChainsBillConcreteModel(t *testing.T) {
	catalog := `{
		"gemini-flash-experimental": {"input_cost_per_token": 0.0, "output_cost_per_token": 0.0, "litellm_provider": "gemini", "mode": "chat"},
		"claude-opus-5": {"input_cost_per_token": 5e-06, "output_cost_per_token": 25e-06, "litellm_provider": "anthropic", "mode": "chat"},
		"gpt-5.4": {"input_cost_per_token": 2.5e-06, "output_cost_per_token": 15e-06, "litellm_provider": "openai", "mode": "chat"}
	}`
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	bs := NewBillingService(cfg, newStubPricingServiceFromJSON(t, catalog))

	groupID := int64(601)
	compGroup := &Group{ID: groupID, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
	apiKey := &APIKey{ID: 1, GroupID: &groupID, Group: compGroup, User: &User{ID: 1}}

	t.Run("generic_chain_zero_placeholder_and_family_alias_bill_concrete_opus", func(t *testing.T) {
		for _, publicAlias := range []string{"gemini-flash-experimental", "haiku-pro"} {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
			svc.billingService = bs
			svc.resolver = NewModelPricingResolver(nil, bs)

			err := svc.RecordUsage(context.Background(), &RecordUsageInput{
				Result: &ForwardResult{
					RequestID:     "comp_alias_" + publicAlias,
					Model:         publicAlias,
					UpstreamModel: "claude-opus-5",
					Usage:         ClaudeUsage{InputTokens: 100_000, OutputTokens: 20_000},
					Duration:      time.Second,
				},
				QuotaPlatform: PlatformAnthropic,
				APIKey:        apiKey,
				User:          apiKey.User,
				Account:       &Account{ID: 11, Platform: PlatformAnthropic, Type: AccountTypeAPIKey},
			})
			require.NoError(t, err)
			require.NotNil(t, usageRepo.lastLog)
			// 100k * $5e-6 + 20k * $25e-6 = $1.00
			require.InDelta(t, 1.0, usageRepo.lastLog.TotalCost, 1e-9, "alias=%s must bill concrete claude-opus-5", publicAlias)
		}
	})

	t.Run("openai_chain_requested_source_falls_back_to_concrete_model_in_composite", func(t *testing.T) {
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
				RequestID:     "oa_comp_req_source",
				Model:         "gemini-flash-experimental",
				BillingModel:  "qwen3.5:397b",
				UpstreamModel: "qwen3.5:397b",
				Usage:         OpenAIUsage{InputTokens: 100_000, OutputTokens: 10_000},
			},
			APIKey:        apiKey,
			User:          apiKey.User,
			Account:       &Account{ID: 12, Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey},
			QuotaPlatform: PlatformOllamaCloud,
			ChannelUsageFields: ChannelUsageFields{
				OriginalModel:      "gemini-flash-experimental",
				ChannelMappedModel: "gemini-flash-experimental",
				BillingModelSource: BillingModelSourceRequested,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		// qwen3.5:397b: 100k * $0.60e-6 + 10k * $3.60e-6 = $0.096 (绝非 $0)
		require.InDelta(t, 0.096, usageRepo.lastLog.TotalCost, 1e-9)
	})

	t.Run("hosted_model_with_wildcard_multiplier_card_keeps_upstream_price", func(t *testing.T) {
		chSvc := newChannelServiceWithPricings(groupID, []ChannelModelPricing{{
			Platform:                   PlatformOllamaCloud,
			Models:                     []string{"*"},
			BillingMode:                BillingModeToken,
			ReasoningEffortMultipliers: map[string]float64{"high": 1.0},
		}})
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
		svc.billingService = bs
		svc.channelService = chSvc
		svc.resolver = NewModelPricingResolver(chSvc, bs)

		err := svc.RecordUsage(context.Background(), &RecordUsageInput{
			Result: &ForwardResult{
				RequestID:     "ollama_wildcard_card",
				Model:         "gpt-5.4",
				UpstreamModel: "qwen3.5:397b",
				Usage:         ClaudeUsage{InputTokens: 100_000, OutputTokens: 10_000},
				Duration:      time.Second,
			},
			QuotaPlatform: PlatformOllamaCloud,
			APIKey:        apiKey,
			User:          apiKey.User,
			Account:       &Account{ID: 13, Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey},
			ChannelUsageFields: ChannelUsageFields{
				OriginalModel:      "gpt-5.4",
				ChannelMappedModel: "gpt-5.4",
				BillingModelSource: BillingModelSourceChannelMapped,
			},
		})
		require.NoError(t, err)
		require.InDelta(t, 0.096, usageRepo.lastLog.TotalCost, 1e-9, "hosted ollama_cloud must bill qwen3.5:397b, not gpt-5.4")
	})
}

// C2：仅配倍率的通配分组/渠道卡片不得把未定价模型伪装成 $0 已定价绕过 ollama_cloud 预检。
func TestOllamaCloudPricingPreflight_WildcardMultiplierCardDoesNotBypassUnpricedModel(t *testing.T) {
	const groupID = int64(602)
	bs := NewBillingService(nil, nil)
	chSvc := newChannelServiceWithPricings(groupID, []ChannelModelPricing{{
		Platform:                   PlatformOllamaCloud,
		Models:                     []string{"*"},
		BillingMode:                BillingModeToken,
		ReasoningEffortMultipliers: map[string]float64{"high": 1.5},
	}})
	resolver := NewModelPricingResolver(chSvc, bs)
	group := &Group{ID: groupID, Platform: PlatformOllamaCloud, Status: StatusActive, Hydrated: true}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)

	require.True(t, ollamaCloudModelUnpricedForBilling(ctx, resolver, "qwen3.5:32b-unpriced"),
		"multiplier-only wildcard card must not make unpriced ollama model pass preflight")
	require.False(t, ollamaCloudModelUnpricedForBilling(ctx, resolver, "qwen3.5:397b"),
		"base-priced ollama model must still pass preflight with wildcard multiplier card")
}

// H1：extractBaseName 仅剥 Bedrock 版本号（v1:0），非 Bedrock 的 :tag 模型不得跨型号碰撞。
func TestExtractBaseName_ColonTaggedModelsNeverCollideWithBaseOrFamily(t *testing.T) {
	catalog := `{
		"mistral-large": {"input_cost_per_token": 2e-06, "output_cost_per_token": 6e-06, "litellm_provider": "mistral", "mode": "chat"},
		"gpt-oss:120b": {"input_cost_per_token": 0.15e-06, "output_cost_per_token": 0.60e-06, "litellm_provider": "ollama", "mode": "chat"},
		"gpt-4o": {"input_cost_per_token": 2.5e-06, "output_cost_per_token": 10e-06, "litellm_provider": "openai", "mode": "chat"},
		"gpt-4o-mini": {"input_cost_per_token": 0.15e-06, "output_cost_per_token": 0.60e-06, "litellm_provider": "openai", "mode": "chat"},
		"claude-sonnet-4-5": {"input_cost_per_token": 3e-06, "output_cost_per_token": 15e-06, "litellm_provider": "anthropic", "mode": "chat"}
	}`
	bs := NewBillingService(&config.Config{}, newStubPricingServiceFromJSON(t, catalog))

	// 1. mistral-large-3:675b 不得被目录里的 "mistral-large" 模糊匹配抢走，必须走内置 $0.50/$1.50。
	pMistral, err := bs.getModelPricingAt("mistral-large-3:675b", ollamaPricingAt)
	require.NoError(t, err)
	require.InDelta(t, 0.50e-6, pMistral.InputPricePerToken, 1e-12)
	require.InDelta(t, 1.50e-6, pMistral.OutputPricePerToken, 1e-12)

	// 2. 目录含 "gpt-oss:120b"（旧代码基名为 "gpt"）时，"gpt-oss:20b" 不得撞成 120b 价，
	//    未定价的 "gpt-oss:999b" 也必须报缺价而非溜过 ollama 门禁。
	p20b, err := bs.getModelPricingAt("gpt-oss:20b", ollamaPricingAt)
	require.NoError(t, err)
	require.InDelta(t, 0.07e-6, p20b.InputPricePerToken, 1e-12)
	_, err = bs.getModelPricingAt("gpt-oss:999b", ollamaPricingAt)
	require.ErrorIs(t, err, ErrModelPricingUnavailable)

	// 3. "gpt-4o-mini:free" 经二级确定性剥 tag 命中 "gpt-4o-mini"（$0.15），而非模糊撞上 "gpt-4o"（$2.50）。
	pMini, err := bs.getModelPricingAt("gpt-4o-mini:free", ollamaPricingAt)
	require.NoError(t, err)
	require.InDelta(t, 0.15e-6, pMini.InputPricePerToken, 1e-12)

	// 4. Bedrock 版本后缀（-v1:0）继续正常剥离并识别。
	require.NotNil(t, bs.pricingService.GetIdentifiedModelPricing("claude-sonnet-4-5-20250929-v1:0"))
}

// H2：固定 api_protocol=responses 且配置自定义中转 base_url 时，连接测试必须打中转地址并应用映射。
func TestAccountTestService_OllamaCloudPinnedResponsesHonorsCustomRelayBaseURL(t *testing.T) {
	account := ollamaCloudTestAccount(603, map[string]any{
		"api_protocol":  APIProtocolResponses,
		"base_url":      "https://relay.example.com/v1",
		"model_mapping": map[string]any{"public-alias": "qwen3.5:397b"},
	})
	svc, upstream := adaptiveCNAccountTestService(account, adaptiveCNResponsesTestResponse())
	c, _ := newTestContext()

	err := svc.TestAccountConnection(c, account.ID, "public-alias", "", AccountTestModeDefault)
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://relay.example.com/v1/responses", upstream.requests[0].URL.String(),
		"custom relay base_url must not leak credentials to official ollama.com")
	require.Contains(t, string(upstream.lastBody), `"model":"qwen3.5:397b"`)
}

// H3：ollama_cloud 映射目标为空串时，调度判不支持且请求期预检显式拦截。
func TestOllamaCloudBlankMappingTarget_DeniedInSchedulingAndPreflight(t *testing.T) {
	acc := &Account{
		ID:       604,
		Platform: PlatformOllamaCloud,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":       "sk-ol",
			"model_mapping": map[string]any{"*": "gpt-oss:120b", "blocked-model": "   "},
		},
	}
	require.False(t, acc.IsModelSupported("blocked-model"))
	require.True(t, acc.IsModelSupported("allowed-any"))

	upstream := &httpUpstreamRecorder{}
	svc := newPricingPreflightTestService(upstream, 0, nil)
	body := []byte(`{"model":"   ","input":"hi","stream":false}`)
	c, rec, ctx := pricingPreflightContext("/v1/responses", body, nil)
	err := svc.enforceOllamaCloudRequestPricingPreflight(ctx, c, acc, body)
	require.Error(t, err)
	require.Equal(t, 400, rec.Code)
}

// H4：composite 候选池在途预留按实际候选平台解析渠道映射，不被非池平台映射误导低估。
func TestEstimateInflightReservation_CompositePoolScopesChannelMappingPerCandidate(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	cfg.Billing.InflightReservation.Enabled = true
	cfg.Billing.InflightReservation.DefaultMaxTokens = 1000
	cfg.Billing.InflightReservation.MaxInputTokens = 10000
	cfg.Billing.InflightReservation.MaxOutputTokens = 10000

	catalog := `{
		"claude-3-haiku": {"input_cost_per_token": 0.25e-06, "output_cost_per_token": 1.25e-06, "litellm_provider": "anthropic", "mode": "chat"},
		"gpt-5.5-pro": {"input_cost_per_token": 15e-06, "output_cost_per_token": 120e-06, "litellm_provider": "openai", "mode": "chat"}
	}`
	billing := NewBillingService(cfg, newStubPricingServiceFromJSON(t, catalog))

	groupID := int64(605)
	ch := Channel{
		ID:                 1,
		Status:             StatusActive,
		GroupIDs:           []int64{groupID},
		BillingModelSource: BillingModelSourceChannelMapped,
		ModelMapping: map[string]map[string]string{
			// 非池内 anthropic 平台映射到廉价模型，不得遮蔽池内 openai 账号的昂贵映射。
			PlatformAnthropic: {"pro-alias": "claude-3-haiku"},
		},
	}
	chSvc := newTestChannelService(makeStandardRepo(ch, map[int64]string{groupID: PlatformComposite}))
	resolver := NewModelPricingResolver(chSvc, billing)

	snap := &inflightSnapshotCacheStub{byBucket: make(map[string][]Account)}
	snap.set(groupID, PlatformOpenAI, []Account{{
		ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "sk-oa", "model_mapping": map[string]any{"pro-alias": "gpt-5.5-pro"}},
	}})
	snap.set(groupID, PlatformDeepseek, []Account{{
		ID: 2, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "sk-ds", "model_mapping": map[string]any{"pro-alias": "deepseek-v4-pro"}},
	}})
	repo := &inflightCountingAccountRepo{}
	oaSvc := &OpenAIGatewayService{
		cfg:               cfg,
		billingService:    billing,
		channelService:    chSvc,
		resolver:          resolver,
		accountRepo:       repo,
		schedulerSnapshot: NewSchedulerSnapshotService(snap, nil, repo, nil, cfg),
	}
	apiKey := &APIKey{
		ID: 1, UserID: 1, GroupID: &groupID,
		Group: &Group{ID: groupID, Platform: PlatformComposite, RateMultiplier: 1},
		User:  &User{ID: 1, Balance: 100},
	}
	poolCtx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformDeepseek, PlatformOpenAI})
	cost, ok := oaSvc.EstimateInflightReservation(poolCtx, apiKey, InflightEstimateRequest{
		Model:     "pro-alias",
		BodyBytes: 4000, // 1000 input tokens
		MaxTokens: 1000,
	})
	require.True(t, ok)
	// gpt-5.5-pro: 1000 * $15e-6 + 1000 * $120e-6 = $0.135（远高于 claude-3-haiku 的 $0.0015）
	require.InDelta(t, 0.135, cost, 1e-9)
}

// M1 + M3a + M2 + M4 + M8 + C3 防护单元测试。
func TestAuditR6_OAuthGPTOSS_TagRestriction_AdminGates_MonitorAndCyber(t *testing.T) {
	// M1: OpenAI OAuth 不冒领 gpt-oss:120b，但 DetectModelPlatform 保持原契约。
	require.False(t, isOpenAIOAuthServableModel("gpt-oss:120b"))
	require.False(t, isOpenAIOAuthServableModel("gpt-oss-120b"))
	openAIOAuth := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	require.Equal(t, CompositeClaimNone, CompositeAccountClaimStrength(openAIOAuth, "gpt-oss:120b"))
	plat, ok := DetectModelPlatform("gpt-oss:120b")
	require.True(t, ok)
	require.Equal(t, PlatformOpenAI, plat)

	// M3a: 渠道按基础名配价并开启 RestrictModels 时，带 :tag 的同款模型放行。
	groupID := int64(606)
	chSvc := newTestChannelService(makeStandardRepo(Channel{
		ID:             2,
		Status:         StatusActive,
		GroupIDs:       []int64{groupID},
		RestrictModels: true,
		ModelPricing: []ChannelModelPricing{{
			Platform: PlatformOllamaCloud,
			Models:   []string{"deepseek-v4-flash"},
		}},
	}, map[int64]string{groupID: PlatformComposite}))
	ctx := WithResolvedTargetPlatform(context.Background(), PlatformOllamaCloud)
	require.False(t, chSvc.IsModelRestricted(ctx, groupID, "deepseek-v4-flash:0731"))
	require.True(t, chSvc.IsModelRestricted(ctx, groupID, "unlisted-model:0731"))

	// M2: ClearAccountError 拒绝恢复未定价的 ollama_cloud 账号，且仅允许 apikey 类型。
	repo := newOllamaGateAdminRepoStub()
	adminSvc := &adminServiceImpl{accountRepo: repo, billingService: NewBillingService(&config.Config{}, nil)}
	erroredUnpriced := seedOllamaGateAccount(t, repo, func(a *Account) {
		a.Status = StatusError
		a.Schedulable = true
	})
	_, err := adminSvc.ClearAccountError(context.Background(), erroredUnpriced.ID)
	requireModelPricingMissing(t, err)

	_, err = adminSvc.CreateAccount(context.Background(), &CreateAccountInput{
		Name: "bad-oauth", Platform: PlatformOllamaCloud, Type: AccountTypeOAuth,
		SkipDefaultGroupBind: true,
	})
	require.ErrorContains(t, err, "apikey")

	// C3 纵深防护：非 anthropic 且无 base_url 的 APIKey 账号绝不默认发往 api.anthropic.com。
	req, _, err := (&GatewayService{}).buildUpstreamRequest(
		context.Background(), nil,
		&Account{ID: 99, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-live"}},
		[]byte(`{"model":"gpt-5.4","messages":[]}`), "sk-live", "apikey", "gpt-5.4", false, false,
	)
	require.Error(t, err)
	require.Nil(t, req)

	// M8: ollama_credits 余额为 $0.00 或负数时置 BalanceLow=true。
	now := time.Now().UTC()
	fetcher := &ChannelMonitorQuotaFetcher{balanceThreshold: 5.0}
	creditsAcc := &Account{
		ID: 77, Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk", "base_url": "https://ollama.com/v1", "account_mode": AccountModeOllamaCredits},
		Extra: map[string]any{
			OllamaCloudUsageSnapshotExtraKey: &OllamaCloudUsageSnapshot{
				Status:    OllamaCloudUsageStatusOK,
				FetchedAt: &now,
				Data:      &OllamaCloudUsageData{Balance: "$0.00"},
			},
		},
	}
	snap := fetcher.fetchOllamaCloudQuota(creditsAcc, now)
	require.True(t, snap.Success)
	require.True(t, snap.BalanceLow)

	// M4: RecordCyberPolicyUsageLog 解析账号级映射模型计费，而非按未定价公开别名落 $0。
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	cyberCatalog := `{"gpt-5.5-pro": {"input_cost_per_token": 15e-06, "output_cost_per_token": 120e-06, "litellm_provider": "openai", "mode": "chat"}}`
	cyberBS := NewBillingService(&config.Config{}, newStubPricingServiceFromJSON(t, cyberCatalog))
	oaSvc := &OpenAIGatewayService{
		cfg:            &config.Config{RunMode: config.RunModeStandard},
		usageLogRepo:   usageRepo,
		userRepo:       &openAIRecordUsageUserRepoStub{},
		billingService: cyberBS,
		resolver:       NewModelPricingResolver(nil, cyberBS),
	}
	compGroup := &Group{ID: groupID, Platform: PlatformComposite, RateMultiplier: 1}
	oaSvc.RecordCyberPolicyUsageLog(context.Background(), CyberPolicyUsageInput{
		APIKey:       &APIKey{ID: 1, GroupID: &groupID, Group: compGroup, User: &User{ID: 1}},
		Account:      &Account{ID: 88, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"team/coder": "gpt-5.5-pro"}}},
		RequestID:    "req_cyber_alias",
		Model:        "team/coder",
		InputTokens:  10_000,
		OutputTokens: 1_000,
	})
	require.NotNil(t, usageRepo.lastLog)
	require.InDelta(t, 0.27, usageRepo.lastLog.TotalCost, 1e-9)
}
