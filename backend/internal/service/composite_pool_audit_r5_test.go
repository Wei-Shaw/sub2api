//go:build unit

package service

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestEstimateInflightReservation_CompositePoolAndResolvedTarget(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	cfg.Billing.InflightReservation.Enabled = true
	cfg.Billing.InflightReservation.DefaultMaxTokens = 1000
	cfg.Billing.InflightReservation.MaxInputTokens = 10000
	cfg.Billing.InflightReservation.MaxOutputTokens = 10000
	billing := NewBillingService(cfg, nil)
	resolver := NewModelPricingResolver(nil, billing)

	groupID := int64(501)
	compositeGroup := &Group{ID: groupID, Name: "comp-pool", Platform: PlatformComposite, RateMultiplier: 1}
	apiKey := &APIKey{
		ID:      1,
		UserID:  10,
		GroupID: &groupID,
		Group:   compositeGroup,
		User:    &User{ID: 10, Balance: 10},
	}

	snap := &inflightSnapshotCacheStub{byBucket: make(map[string][]Account)}
	snap.set(groupID, PlatformAnthropic, []Account{{
		ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "sk-ant", "model_mapping": map[string]any{"coding-flagship": "claude-opus-4-6"}},
	}})
	snap.set(groupID, PlatformOllamaCloud, []Account{{
		ID: 2, Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "sk-ol", "model_mapping": map[string]any{"coding-flagship": "qwen3.5:397b"}},
	}})
	snap.set(groupID, PlatformDeepseek, []Account{{
		ID: 3, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "sk-ds", "model_mapping": map[string]any{"coding-flagship": "deepseek-v4-pro"}},
	}})

	// 1. 跨族候选池（GatewayService）：从候选平台桶读取映射模型估算预留，不查不存在的 composite 桶。
	gwSvc := &GatewayService{cfg: cfg, billingService: billing, resolver: resolver}
	repo := attachInflightSnapshot(gwSvc, snap)
	poolCtx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformAnthropic, PlatformOllamaCloud})
	cost, ok := gwSvc.EstimateInflightReservation(poolCtx, apiKey, InflightEstimateRequest{
		Model:     "coding-flagship",
		BodyBytes: 400,
		MaxTokens: 500,
	})
	require.True(t, ok, "composite pool custom alias must resolve mapped model pricing for inflight reservation")
	require.Greater(t, cost, 0.0)
	require.Equal(t, int64(0), repo.dbCalls.Load())

	// 2. OpenAI 兼容族池（OpenAIGatewayService）：不硬编码只查 openai 桶。
	openAISvc := &OpenAIGatewayService{
		cfg:               cfg,
		billingService:    billing,
		resolver:          resolver,
		accountRepo:       repo,
		schedulerSnapshot: NewSchedulerSnapshotService(snap, nil, repo, nil, cfg),
	}
	oaPoolCtx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformDeepseek, PlatformOllamaCloud})
	oaCost, oaOK := openAISvc.EstimateInflightReservation(oaPoolCtx, apiKey, InflightEstimateRequest{
		Model:     "coding-flagship",
		BodyBytes: 400,
		MaxTokens: 500,
	})
	require.True(t, oaOK, "OpenAI-family composite pool must read candidate buckets instead of empty openai bucket")
	require.Greater(t, oaCost, 0.0)

	// 3. 单目标 composite（ResolvedTargetPlatform=deepseek）：查 deepseek 桶而非 openai 桶。
	singleCtx := WithResolvedTargetPlatform(context.Background(), PlatformDeepseek)
	singleCost, singleOK := openAISvc.EstimateInflightReservation(singleCtx, apiKey, InflightEstimateRequest{
		Model:     "coding-flagship",
		BodyBytes: 400,
		MaxTokens: 500,
	})
	require.True(t, singleOK)
	require.Greater(t, singleCost, 0.0)
}

type r5MultiGroupRepo struct {
	GroupRepository
	byID map[int64]*Group
}

func (r *r5MultiGroupRepo) GetByID(_ context.Context, id int64) (*Group, error) {
	if g, ok := r.byID[id]; ok {
		return g, nil
	}
	return nil, ErrGroupNotFound
}

func (r *r5MultiGroupRepo) GetByIDLite(ctx context.Context, id int64) (*Group, error) {
	return r.GetByID(ctx, id)
}

type r5FallbackAccountRepo struct {
	genericPoolTestAccountRepo
}

func (r *r5FallbackAccountRepo) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]Account, error) {
	var out []Account
	for _, p := range platforms {
		items, err := r.ListSchedulableByGroupIDAndPlatform(ctx, groupID, p)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

func TestWithoutCompositeRouteContext_ClearsPoolStateOnFallbackGroup(t *testing.T) {
	primaryID := int64(601)
	fallbackID := int64(602)
	primaryGroup := &Group{
		ID:              primaryID,
		Name:            "comp-cc-only",
		Platform:        PlatformComposite,
		ClaudeCodeOnly:  true,
		FallbackGroupID: &fallbackID,
	}
	fallbackGroup := &Group{
		ID:       fallbackID,
		Name:     "ant-fallback",
		Platform: PlatformAnthropic,
	}
	groupRepo := &r5MultiGroupRepo{byID: map[int64]*Group{
		primaryID:  primaryGroup,
		fallbackID: fallbackGroup,
	}}
	fallbackAcc := genericPoolTestAccount(7001, PlatformAnthropic, fallbackID, 1, map[string]any{
		"api_key": "sk-ant-fallback",
	}, nil)
	accountRepo := &r5FallbackAccountRepo{genericPoolTestAccountRepo{accounts: []Account{fallbackAcc}}}
	svc := &GatewayService{
		cfg:         &config.Config{},
		groupRepo:   groupRepo,
		accountRepo: accountRepo,
	}

	// 原请求带主分组（composite）解析出的跨平台候选池（不含 anthropic）。
	ctx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched:               true,
		Source:                CompositeRouteSourceAccountPool,
		GroupID:               primaryID,
		PublicModel:           "claude-sonnet-4-5",
		CandidatePlatforms:    []string{PlatformDeepseek, PlatformOllamaCloud},
		RequiredClaimStrength: CompositeClaimExplicit,
	})
	ctx = WithCompositePoolDeniedPlatforms(ctx, []string{PlatformDeepseek})

	// 非 Claude Code 客户端触发降级分组切换后，不应残留原分组候选池导致 anthropic 兜底组选不出账号。
	selected, err := svc.SelectAccountForModelWithExclusions(ctx, &primaryID, "", "claude-sonnet-4-5", nil)
	require.NoError(t, err)
	require.NotNil(t, selected)
	require.EqualValues(t, 7001, selected.ID)

	res, err := svc.SelectAccountWithLoadAwareness(ctx, &primaryID, "", "claude-sonnet-4-5", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.EqualValues(t, 7001, res.Account.ID)
}

func TestCompositePoolChannelRestriction_NonPoolPlatformAndAccountUpstreamScope(t *testing.T) {
	groupID := poolAttemptGroupID
	ch := Channel{
		ID:                 1,
		Status:             StatusActive,
		GroupIDs:           []int64{groupID},
		RestrictModels:     true,
		BillingModelSource: BillingModelSourceChannelMapped,
		ModelMapping: map[string]map[string]string{
			// 非池内的 anthropic 平台把别名映射到未配价模型；池内 deepseek / ollama_cloud 正常配价。
			PlatformAnthropic:   {"shared-alias": "unlisted-claude"},
			PlatformDeepseek:    {"shared-alias": "deepseek-chat"},
			PlatformOllamaCloud: {"shared-alias": "qwen3.5:397b"},
		},
		ModelPricing: []ChannelModelPricing{
			{Platform: PlatformDeepseek, Models: []string{"deepseek-chat"}},
			{Platform: PlatformOllamaCloud, Models: []string{"qwen3.5:397b"}},
		},
	}
	channelSvc := newPoolAttemptChannelService(t, ch)
	oaSvc := newPoolAttemptOpenAIGateway(channelSvc)
	gwSvc := &GatewayService{channelService: channelSvc}

	poolCtx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformDeepseek, PlatformOllamaCloud})
	require.False(t, oaSvc.checkChannelPricingRestriction(poolCtx, &groupID, "shared-alias"),
		"non-pool anthropic channel mapping must not block [deepseek, ollama_cloud] pool")
	require.False(t, gwSvc.checkChannelPricingRestriction(poolCtx, &groupID, "shared-alias"))

	allRestrictedCtx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformAnthropic})
	require.True(t, oaSvc.checkChannelPricingRestriction(allRestrictedCtx, &groupID, "shared-alias"))
}

func TestPassthroughModelFilter_EnforcesCompositeClaimTier(t *testing.T) {
	poolCtx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched:               true,
		Source:                CompositeRouteSourceAccountPool,
		GroupID:               801,
		PublicModel:           "gpt-5.4",
		CandidatePlatforms:    []string{PlatformOpenAI, PlatformOllamaCloud},
		RequiredClaimStrength: CompositeClaimExplicit,
	})

	// 开启 openai_passthrough_model_filter 且仅通配命中（Wildcard < Explicit）时，不得绕过声明层级。
	wildcardFiltered := &Account{
		ID:       8001,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":       "sk-pt",
			"model_mapping": map[string]any{"gpt-*": "gpt-*"},
		},
		Extra: map[string]any{
			"openai_passthrough":              true,
			"openai_passthrough_model_filter": true,
		},
	}
	require.False(t, openAISchedulingModelSupported(poolCtx, wildcardFiltered, "gpt-5.4", false))
	svc := &GatewayService{cfg: &config.Config{}}
	require.False(t, svc.gatewaySchedulingModelSupported(poolCtx, wildcardFiltered, "gpt-5.4"))

	// 精确键命中（Explicit >= Explicit）放行。
	exactFiltered := &Account{
		ID:       8002,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":       "sk-pt",
			"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4"},
		},
		Extra: map[string]any{
			"openai_passthrough":              true,
			"openai_passthrough_model_filter": true,
		},
	}
	require.True(t, openAISchedulingModelSupported(poolCtx, exactFiltered, "gpt-5.4", false))
	require.True(t, svc.gatewaySchedulingModelSupported(poolCtx, exactFiltered, "gpt-5.4"))
}

func TestBuildOpenAIAPIKeyModelsRequest_MultiProtocolEmptyBaseURLAndWWWHost(t *testing.T) {
	// 1. 多协议平台缺省 baseURL 为空时显式报错，绝不回落 api.openai.com 泄露第三方凭据。
	origProfile := providerProfiles[PlatformOllamaCloud]
	providerProfiles[PlatformOllamaCloud] = &ProviderProfile{
		Platform:    PlatformOllamaCloud,
		DefaultMode: AccountModeOllamaLegacy,
		Modes:       map[string]ProviderEndpoints{AccountModeOllamaLegacy: {}},
	}
	t.Cleanup(func() { providerProfiles[PlatformOllamaCloud] = origProfile })

	acc := &Account{
		ID:          9001,
		Platform:    PlatformOllamaCloud,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-secret"},
	}
	req, err := buildOpenAIAPIKeyModelsRequest(context.Background(), acc, func(s string) (string, error) { return s, nil })
	require.Error(t, err)
	require.Nil(t, req)

	// 2. models.dev 已知 host 匹配同时识别 www.ollama.com。
	registry := map[string]modelsDevProvider{
		"ollama-cloud": {Models: map[string]modelsDevModel{"qwen3.5:397b": {}}},
	}
	provider, ok := matchModelsDevProvider(registry, "https://www.ollama.com/v1")
	require.True(t, ok)
	require.Equal(t, "ollama-cloud", provider.ID)
}

func TestAnthropicProtocolEndpointURL_LegacyHostOllamaCloudV1(t *testing.T) {
	legacyAcc := &Account{
		ID:       9101,
		Platform: PlatformDeepseek,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "sk-ollama",
			"api_protocol": APIProtocolAnthropic,
			"base_url":     "https://ollama.com/v1",
		},
	}
	require.Equal(t, "https://ollama.com/v1/messages", anthropicProtocolEndpointURL(legacyAcc, "https://ollama.com/v1", "/v1/messages"))
	require.Equal(t, "https://www.ollama.com/v1/messages", anthropicProtocolEndpointURL(legacyAcc, "https://www.ollama.com/v1", "/v1/messages"))
}

func TestOllamaCloudResponsesMaxOutputTokensClamp_StripsOverCapMaxTokensAlongsideMaxOutputTokens(t *testing.T) {
	acc := &Account{
		ID:          9201,
		Platform:    PlatformOllamaCloud,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-ol", "base_url": "https://ollama.com/v1"},
	}
	body := []byte(`{"model":"qwen3.5:397b","max_output_tokens":4096,"max_tokens":256000}`)
	out := ollamaCloudClampResponsesMaxOutputTokensBody(acc, "qwen3.5:397b", body)
	require.Equal(t, int64(4096), gjson.GetBytes(out, "max_output_tokens").Int())
	require.False(t, gjson.GetBytes(out, "max_tokens").Exists(), "over-cap residual max_tokens must be stripped")
}

func TestWriteServiceLocalInvalidRequestResponse_StreamAlreadyStartedEmitsSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		path       string
		wantSubstr string
	}{
		{path: "/v1/responses", wantSubstr: "event: response.failed"},
		{path: "/v1/messages", wantSubstr: "event: error"},
		{path: "/v1/chat/completions", wantSubstr: "data: [DONE]"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader([]byte(`{}`)))
			c.Header("Content-Type", "text/event-stream")
			c.Status(http.StatusOK)
			_, _ = c.Writer.Write([]byte(": ping\n\n"))
			c.Writer.Flush()

			writeServiceLocalInvalidRequestResponse(c, "unpriced model blocked")

			require.True(t, IsResponseCommitted(c))
			require.Contains(t, rec.Body.String(), tc.wantSubstr)
			require.Contains(t, rec.Body.String(), "unpriced model blocked")
		})
	}
}
