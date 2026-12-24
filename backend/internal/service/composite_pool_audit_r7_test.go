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

func TestGenericPool_OpenAIOAuthPassthroughRejectsNonCodexModels(t *testing.T) {
	svc := &GatewayService{}
	poolCtx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformAnthropic, PlatformOpenAI})

	oauthPassthrough := &Account{
		ID:       9101,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"openai_oauth_passthrough": true},
	}
	require.False(t, svc.gatewaySchedulingModelSupported(poolCtx, oauthPassthrough, "claude-sonnet-4-5"),
		"OpenAI OAuth passthrough must not accept claude-* models in generic composite pools")
	require.False(t, svc.gatewaySchedulingModelSupported(poolCtx, oauthPassthrough, "gpt-5.5"),
		"OpenAI OAuth passthrough must still honor retired subscription model gate")
	require.True(t, svc.gatewaySchedulingModelSupported(poolCtx, oauthPassthrough, "gpt-5.4"),
		"OpenAI OAuth passthrough remains eligible for native Codex models")

	apiKeyPassthrough := &Account{
		ID:       9102,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{"old-model": "gpt-4o"},
		},
		Extra: map[string]any{"openai_passthrough": true},
	}
	require.True(t, svc.gatewaySchedulingModelSupported(poolCtx, apiKeyPassthrough, "my-custom-alias"),
		"OpenAI APIKey passthrough preserves the PR's stale-mapping selection exception")
}

func TestOllamaCloudPreflightAndBilling_WildcardMultiplierCardAndBillingGroup(t *testing.T) {
	catalog := `{
		"claude-sonnet-4-5": {"input_cost_per_token": 3e-06, "output_cost_per_token": 15e-06, "litellm_provider": "anthropic", "mode": "chat"},
		"gpt-oss:120b": {"input_cost_per_token": 1.5e-07, "output_cost_per_token": 6e-07, "litellm_provider": "openai", "mode": "chat"}
	}`
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	bs := NewBillingService(cfg, newStubPricingServiceFromJSON(t, catalog))

	groupID := int64(9201)
	group := &Group{ID: groupID, Platform: PlatformOllamaCloud, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
	buildOllamaChannelSvc := func(pricings []ChannelModelPricing) *ChannelService {
		ch := Channel{
			ID:           9210,
			Name:         "ollama-ch",
			Status:       StatusActive,
			ModelPricing: pricings,
			GroupIDs:     []int64{groupID},
		}
		cs := &ChannelService{}
		cs.cache.Store(populateChannelCache([]Channel{ch}, map[int64]string{groupID: PlatformOllamaCloud}))
		return cs
	}
	chSvc := buildOllamaChannelSvc([]ChannelModelPricing{{
		Platform:                   PlatformOllamaCloud,
		Models:                     []string{"*"},
		BillingMode:                BillingModeToken,
		ReasoningEffortMultipliers: map[string]float64{"high": 1.2},
	}})
	resolver := NewModelPricingResolver(chSvc, bs)

	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	require.True(t, ollamaCloudModelUnpricedForBilling(ctx, resolver, "claude-sonnet-4-5"),
		"wildcard multiplier-only '*' card must NOT pass claude-* through ollama_cloud preflight")

	apiKey := &APIKey{ID: 1, GroupID: &groupID, Group: group, User: &User{ID: 1}}
	oaSvc := &OpenAIGatewayService{
		cfg:            cfg,
		billingService: bs,
		channelService: chSvc,
		resolver:       resolver,
	}
	ollamaAcc := &Account{ID: 9202, Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey}
	filtered := oaSvc.filterCNProviderBillingModelCandidates(ctx, ollamaAcc, apiKey, []string{"claude-sonnet-4-5", "gpt-oss:120b"})
	require.Equal(t, []string{"gpt-oss:120b"}, filtered,
		"wildcard multiplier-only '*' card must NOT keep claude-* as billing model for hosted-model accounts")

	// Explicit single-model card matches tagged model names in compositeAliasHasExplicitChannelPrice.
	explicitPrice := 1e-6
	chSvcExplicit := buildOllamaChannelSvc([]ChannelModelPricing{{
		Platform:    PlatformOllamaCloud,
		Models:      []string{"claude-sonnet-4-5"},
		BillingMode: BillingModeToken,
		InputPrice:  &explicitPrice,
		OutputPrice: &explicitPrice,
	}})
	resolverExplicit := NewModelPricingResolver(chSvcExplicit, bs)
	require.False(t, ollamaCloudModelUnpricedForBilling(ctx, resolverExplicit, "claude-sonnet-4-5:cloud"),
		"explicit model card must match :tag-stripped model consistently across preflight and billing")
	resolved := resolverExplicit.Resolve(ctx, PricingInput{Model: "claude-sonnet-4-5:cloud", GroupID: &groupID, Group: group})
	require.True(t, compositeAliasHasExplicitChannelPrice(resolved, "claude-sonnet-4-5:cloud"))

	// Billing group frozen at request entry takes precedence over fallback ctxkey.Group.
	primaryGroup := &Group{ID: 9203, Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true}
	fallbackGroup := &Group{ID: 9204, Platform: PlatformComposite, Status: StatusActive, Hydrated: true}
	reqCtx, _ := WithGatewayTokenRequestPricing(context.WithValue(context.Background(), ctxkey.Group, primaryGroup))
	reqCtx = context.WithValue(reqCtx, ctxkey.Group, fallbackGroup)
	gotGroup := ollamaCloudBillingGroupFromContext(reqCtx)
	require.NotNil(t, gotGroup)
	require.Equal(t, primaryGroup.ID, gotGroup.ID,
		"preflight must read the authenticated billing group frozen before fallback overwrote ctxkey.Group")
}

func TestPreviousResponseDBRecheck_ErrAccountNotFoundDeletesBindingInPool(t *testing.T) {
	groupID := int64(9301)
	poolCtx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformDeepseek, PlatformOpenAI})

	staleSnapAcc := Account{
		ID:          9302,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		GroupIDs:    []int64{groupID},
	}
	snapCache := &r7SnapshotCache{
		accountByID: map[int64]*Account{staleSnapAcc.ID: &staleSnapAcc},
	}
	snapSvc := NewSchedulerSnapshotService(snapCache, nil, nil, nil, nil)

	cache := &stubGatewayCache{}
	store := NewOpenAIWSStateStore(cache)
	svc := &OpenAIGatewayService{
		// Repo returns ErrAccountNotFound (real PG behavior) while snapshot still holds staleSnapAcc.
		accountRepo:        r7NotFoundAccountRepo{},
		schedulerSnapshot:  snapSvc,
		cache:              cache,
		cfg:                newOpenAIWSV2TestConfig(),
		concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
		openaiWSStateStore: store,
	}

	require.NoError(t, store.BindResponseAccount(poolCtx, groupID, "resp_deleted_owner", staleSnapAcc.ID, time.Hour))
	selection, err := svc.SelectAccountByPreviousResponseID(poolCtx, &groupID, "resp_deleted_owner", "gpt-5.4", nil, false)
	require.NoError(t, err)
	require.Nil(t, selection)
	require.False(t, svc.HasPreviousResponseBinding(poolCtx, &groupID, "resp_deleted_owner"),
		"ErrAccountNotFound from DB recheck must clear previous_response_id binding even in composite pools")
}

func TestCodexModelSupportsImageInput_OllamaCloud(t *testing.T) {
	acc := Account{
		ID:          9401,
		Platform:    PlatformOllamaCloud,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"model_mapping": map[string]any{"gemma4:31b": "gemma4:31b"},
		},
		Extra: map[string]any{
			"image_input_models": []any{"gemma4:31b"},
		},
	}
	require.True(t, accountCodexModelSupportsImageInput(&acc, "gemma4:31b"))
	require.True(t, groupCodexModelSupportsImageInput(PlatformOllamaCloud, "gemma4:31b", []Account{acc}, nil, false))
	require.False(t, groupCodexModelSupportsImageInput(PlatformOllamaCloud, "gpt-oss:120b", []Account{acc}, nil, false))
}

func TestSelectAccountWithLoadAwareness_FallbackCompositeResolvesBeforeChannelRestriction(t *testing.T) {
	primaryID := int64(9501)
	fallbackID := int64(9502)
	primaryGroup := &Group{
		ID:              primaryID,
		Platform:        PlatformAnthropic,
		Status:          StatusActive,
		Hydrated:        true,
		ClaudeCodeOnly:  true,
		FallbackGroupID: &fallbackID,
	}
	fallbackGroup := &Group{
		ID:       fallbackID,
		Platform: PlatformComposite,
		Status:   StatusActive,
		Hydrated: true,
	}

	dsAcc := Account{
		ID:          9503,
		Platform:    PlatformDeepseek,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		GroupIDs:    []int64{fallbackID},
		Credentials: map[string]any{
			"api_key":       "sk-ds",
			"model_mapping": map[string]any{"shared-model": "deepseek-chat"},
		},
	}

	// Channel on fallbackGroup restricts models and has a restricted mapping on anthropic,
	// while deepseek's shared-model is explicitly priced and allowed.
	price := 1e-6
	ch := Channel{
		ID:             9510,
		Status:         StatusActive,
		RestrictModels: true,
		GroupIDs:       []int64{fallbackID},
		ModelPricing: []ChannelModelPricing{{
			Platform:    PlatformDeepseek,
			Models:      []string{"shared-model"},
			BillingMode: BillingModeToken,
			InputPrice:  &price,
			OutputPrice: &price,
		}},
		ModelMapping: map[string]map[string]string{
			PlatformAnthropic: {"shared-model": "unpriced-restricted-model"},
		},
	}
	chSvc := &ChannelService{}
	chSvc.cache.Store(populateChannelCache([]Channel{ch}, map[int64]string{fallbackID: PlatformComposite}))

	resolver := NewCompositeRouteResolver(nil)
	resolver.SetModelOwnershipResolver(func(context.Context, int64, string) (CompositeModelOwnership, error) {
		return CompositeModelOwnership{
			Matched:               true,
			TargetPlatform:        PlatformDeepseek,
			RequiredClaimStrength: CompositeClaimExplicit,
		}, nil
	})

	groupRepo := &stubGroupRepoByID{groups: map[int64]*Group{
		primaryID:  primaryGroup,
		fallbackID: fallbackGroup,
	}}
	accRepo := &stubGatewayAccountRepo{accounts: []Account{dsAcc}}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	svc := &GatewayService{
		cfg:               cfg,
		groupRepo:         groupRepo,
		accountRepo:       accRepo,
		channelService:    chSvc,
		compositeResolver: resolver,
	}

	// Non-Claude-Code request on primaryID falls back to fallbackID (composite -> deepseek).
	// Before the fix, checkChannelPricingRestriction ran before resolvePlatform with no target
	// platform in ctx, matched the anthropic channel mapping, and falsely rejected the request.
	ctx := context.WithValue(context.Background(), ctxkey.Group, primaryGroup)
	sel, err := svc.SelectAccountWithLoadAwareness(ctx, &primaryID, "", "shared-model", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, sel)
	require.NotNil(t, sel.Account)
	require.Equal(t, dsAcc.ID, sel.Account.ID)
	require.NotNil(t, sel.EffectiveGroup)
	require.Equal(t, fallbackID, sel.EffectiveGroup.ID)
	gotPlatform, ok := ResolvedTargetPlatformFromContext(sel.SelectionCtx)
	require.True(t, ok)
	require.Equal(t, PlatformDeepseek, gotPlatform)
}

type r7NotFoundAccountRepo struct {
	AccountRepository
}

func (r7NotFoundAccountRepo) GetByID(context.Context, int64) (*Account, error) {
	return nil, ErrAccountNotFound
}

type r7SnapshotCache struct {
	SchedulerCache
	accountByID map[int64]*Account
}

func (c *r7SnapshotCache) GetAccount(_ context.Context, accountID int64) (*Account, error) {
	if acc, ok := c.accountByID[accountID]; ok {
		copied := *acc
		return &copied, nil
	}
	return nil, nil
}

type stubGroupRepoByID struct {
	GroupRepository
	groups map[int64]*Group
}

func (r *stubGroupRepoByID) GetByID(_ context.Context, id int64) (*Group, error) {
	if g, ok := r.groups[id]; ok {
		return g, nil
	}
	return nil, ErrGroupNotFound
}

func (r *stubGroupRepoByID) GetByIDLite(ctx context.Context, id int64) (*Group, error) {
	return r.GetByID(ctx, id)
}

type stubGatewayAccountRepo struct {
	AccountRepository
	accounts []Account
}

func (r *stubGatewayAccountRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, _ int64, platform string) ([]Account, error) {
	out := make([]Account, 0, len(r.accounts))
	for _, acc := range r.accounts {
		if acc.Platform == platform {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (r *stubGatewayAccountRepo) ListSchedulableByGroupIDAndPlatforms(_ context.Context, _ int64, platforms []string) ([]Account, error) {
	allow := make(map[string]struct{}, len(platforms))
	for _, p := range platforms {
		allow[p] = struct{}{}
	}
	out := make([]Account, 0, len(r.accounts))
	for _, acc := range r.accounts {
		if _, ok := allow[acc.Platform]; ok {
			out = append(out, acc)
		}
	}
	return out, nil
}
