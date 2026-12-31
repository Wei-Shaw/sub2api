//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func buildClaudeCodeFallbackCompositeHandler(
	t *testing.T,
	allowMessagesDispatch bool,
	ownership service.CompositeModelOwnership,
	accounts []*service.Account,
) (*GatewayHandler, *service.Group, *compositePoolFakeUpstream, *compositePoolFakeUpstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	primaryID := int64(7101)
	fallbackID := int64(7102)
	primaryGroup := &service.Group{
		ID:                    primaryID,
		Name:                  "ant-cc-only",
		Platform:              service.PlatformAnthropic,
		Status:                service.StatusActive,
		Hydrated:              true,
		ClaudeCodeOnly:        true,
		FallbackGroupID:       &fallbackID,
		AllowMessagesDispatch: true,
	}
	fallbackGroup := &service.Group{
		ID:                    fallbackID,
		Name:                  "comp-fallback",
		Platform:              service.PlatformComposite,
		Status:                service.StatusActive,
		Hydrated:              true,
		AllowMessagesDispatch: allowMessagesDispatch,
	}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security = config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}

	openAIUpstream := &compositePoolFakeUpstream{
		respond: func(_ compositePoolUpstreamCall, _ int) *http.Response {
			return chatCompletionsOKResponse("gpt-5.4", 10, 5)
		},
	}
	gwUpstream := &compositePoolFakeUpstream{}
	groupRepo := &multiGroupStubRepo{byID: map[int64]*service.Group{
		primaryID:  primaryGroup,
		fallbackID: fallbackGroup,
	}}
	schedCache := &platformScopedSchedulerCache{fakeSchedulerCache{accounts: accounts}}
	snap := service.NewSchedulerSnapshotService(schedCache, nil, nil, nil, nil)
	bs := service.NewBillingService(cfg, nil)
	usageRepo := &compositePoolUsageLogRepo{}

	compositeResolver := service.NewCompositeRouteResolver(nil)
	gwSvc := service.NewGatewayService(
		nil, groupRepo, usageRepo, nil, nil, nil, nil, nil, cfg, snap, nil, bs, nil, nil, nil,
		gwUpstream, nil, nil, nil, nil, nil, nil, nil, nil, nil, compositeResolver, nil, nil,
	)
	compositeResolver.SetModelOwnershipResolver(func(context.Context, int64, string) (service.CompositeModelOwnership, error) {
		return ownership, nil
	})
	oaSvc := service.NewOpenAIGatewayService(
		nil, usageRepo, nil, nil, nil, nil, nil, cfg, nil, nil, bs, nil, nil,
		openAIUpstream, service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, nil, nil, nil,
	)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)

	h := &GatewayHandler{
		gatewayService:       gwSvc,
		openAIGatewayService: oaSvc,
		billingCacheService:  billingCache,
		concurrencyHelper:    NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		maxAccountSwitches:   3,
		cfg:                  cfg,
		openAIHandler:        &OpenAIGatewayHandler{gatewayService: oaSvc},
	}
	return h, primaryGroup, openAIUpstream, gwUpstream
}

// P0 回归：ClaudeCodeOnly 分组降级到 composite 分组时，携带 previous_response_id 的
// /v1/responses 请求绝不能绕过租户归属校验被委派给共享 OpenAI 账号。
func TestClaudeCodeOnlyFallback_ResponsesRejectsPreviousResponseID(t *testing.T) {
	openAIAcc := &service.Account{
		ID:          7201,
		Name:        "oa-shared",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    1,
		GroupIDs:    []int64{7102},
		Credentials: map[string]any{
			"api_key":       "sk-oa-shared",
			"base_url":      "https://openai-mock.example/v1",
			"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4"},
		},
	}
	h, primaryGroup, openAIUpstream, gwUpstream := buildClaudeCodeFallbackCompositeHandler(
		t,
		true,
		service.CompositeModelOwnership{
			Matched:               true,
			TargetPlatform:        service.PlatformOpenAI,
			RequiredClaimStrength: service.CompositeClaimExplicit,
		},
		[]*service.Account{openAIAcc},
	)

	body := `{"model":"gpt-5.4","previous_response_id":"resp_victim_123","input":"steal state"}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", "curl/8.0")
	primaryID := primaryGroup.ID
	apiKey := &service.APIKey{ID: 2, UserID: 2, GroupID: &primaryID, Group: primaryGroup, User: &service.User{ID: 2, Concurrency: 5}}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, primaryGroup))
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 2, Concurrency: 5})

	h.Responses(c)

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "previous_response_id")
	require.Empty(t, openAIUpstream.snapshot(), "must not delegate unverified previous_response_id to shared OpenAI account")
	require.Empty(t, gwUpstream.snapshot())
}

// 回归：ClaudeCodeOnly 分组降级到 AllowMessagesDispatch=false 的 composite 组（单目标与账号池）
// 选中 openai 账号时均返回 403 permission_error，不得绕过或误报 503。
func TestClaudeCodeOnlyFallback_MessagesAllowMessagesDispatchForbidden(t *testing.T) {
	openAIAcc := &service.Account{
		ID:          7301,
		Name:        "oa-single",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    1,
		GroupIDs:    []int64{7102},
		Credentials: map[string]any{
			"api_key":       "sk-oa",
			"base_url":      "https://openai-mock.example/v1",
			"model_mapping": map[string]any{"shared-model": "gpt-5.4"},
		},
	}

	for _, tc := range []struct {
		name      string
		ownership service.CompositeModelOwnership
	}{
		{
			name: "single_target_openai",
			ownership: service.CompositeModelOwnership{
				Matched:               true,
				TargetPlatform:        service.PlatformOpenAI,
				RequiredClaimStrength: service.CompositeClaimExplicit,
			},
		},
		{
			name: "pool_only_openai_schedulable",
			ownership: service.CompositeModelOwnership{
				Matched:               true,
				CandidatePlatforms:    []string{service.PlatformAnthropic, service.PlatformOpenAI},
				RequiredClaimStrength: service.CompositeClaimExplicit,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, primaryGroup, openAIUpstream, gwUpstream := buildClaudeCodeFallbackCompositeHandler(
				t, false, tc.ownership, []*service.Account{openAIAcc},
			)
			body := `{"model":"shared-model","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("User-Agent", "curl/8.0")
			primaryID := primaryGroup.ID
			apiKey := &service.APIKey{ID: 1, UserID: 1, GroupID: &primaryID, Group: primaryGroup, User: &service.User{ID: 1, Concurrency: 5}}
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, primaryGroup))
			c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1, Concurrency: 5})

			h.Messages(c)

			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "permission_error")
			require.Empty(t, openAIUpstream.snapshot())
			require.Empty(t, gwUpstream.snapshot())
		})
	}
}

// 回归：CountTokens 降级选中不可计数的 OpenAI 账号时返回 404，绝不把 OpenAI Key 发往 Anthropic count_tokens。
func TestClaudeCodeOnlyFallback_CountTokensRejectsUncountableOpenAIAccount(t *testing.T) {
	openAIAcc := &service.Account{
		ID:          7401,
		Name:        "oa-uncountable",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    1,
		GroupIDs:    []int64{7102},
		Credentials: map[string]any{
			"api_key":       "sk-oa-never-send-to-count-tokens",
			"base_url":      "https://openai-mock.example/v1",
			"model_mapping": map[string]any{"shared-model": "gpt-5.4"},
		},
	}
	h, primaryGroup, openAIUpstream, gwUpstream := buildClaudeCodeFallbackCompositeHandler(
		t,
		true,
		service.CompositeModelOwnership{
			Matched:               true,
			TargetPlatform:        service.PlatformOpenAI,
			RequiredClaimStrength: service.CompositeClaimExplicit,
		},
		[]*service.Account{openAIAcc},
	)

	body := `{"model":"shared-model","messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", "curl/8.0")
	primaryID := primaryGroup.ID
	apiKey := &service.APIKey{ID: 1, UserID: 1, GroupID: &primaryID, Group: primaryGroup, User: &service.User{ID: 1, Concurrency: 5}}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, primaryGroup))
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1, Concurrency: 5})

	h.CountTokens(c)

	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Empty(t, gwUpstream.snapshot(), "must not forward OpenAI APIKey to Anthropic count_tokens")
	require.Empty(t, openAIUpstream.snapshot())
}

// 回归：池首轮触发业务策略拒绝（429 平台配额），且次轮无其余可调度平台账号时，
// 返回真实的 429 + Retry-After 而非 502。
func TestCompositePool_PreservesPolicyFailureInsteadOf502WhenExhausted(t *testing.T) {
	openAIAcc := &service.Account{
		ID:          7501,
		Name:        "oa-quota-hit",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    1,
		GroupIDs:    []int64{41011},
		Credentials: map[string]any{
			"api_key":       "sk-oa",
			"base_url":      "https://openai-mock.example/v1",
			"model_mapping": map[string]any{"shared-model": "gpt-5.4"},
		},
	}
	// Candidate pool has [anthropic, openai], but only openai has a schedulable account.
	harness := newCompositePoolMessagesHarness(t, []*service.Account{openAIAcc})
	harness.group.AllowMessagesDispatch = true
	quotaLimit := 1.0
	now := time.Now()
	stdCfg := &config.Config{RunMode: config.RunModeStandard}
	billingCache := service.NewBillingCacheService(
		&r7QuotaBillingCache{
			poolAttemptFakeQuotaCache: poolAttemptFakeQuotaCache{
				entry: &service.UserPlatformQuotaCacheEntry{
					SchemaVersion:    service.UserPlatformQuotaCacheSchemaV1,
					DailyLimitUSD:    &quotaLimit,
					DailyUsageUSD:    2.0,
					DailyWindowStart: &now,
				},
			},
		},
		nil, nil, nil, nil, nil, stdCfg, &poolAttemptFakeQuotaRepo{},
	)
	t.Cleanup(billingCache.Stop)
	harness.handler.billingCacheService = billingCache

	c, rec := harness.newRequest(t, "/v1/messages",
		`{"model":"shared-model","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`,
		service.PlatformAnthropic, service.PlatformOpenAI)
	harness.handler.Messages(c)

	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	require.NotEmpty(t, rec.Header().Get("Retry-After"))
	require.Empty(t, harness.openAIUpstream.snapshot())
}

type r7QuotaBillingCache struct {
	poolAttemptFakeQuotaCache
}

func (*r7QuotaBillingCache) GetUserBalance(context.Context, int64) (float64, error) {
	return 100.0, nil
}
