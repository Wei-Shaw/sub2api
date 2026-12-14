//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type multiGroupStubRepo struct {
	fakeGroupRepo
	byID map[int64]*service.Group
}

func (r *multiGroupStubRepo) GetByID(_ context.Context, id int64) (*service.Group, error) {
	if g, ok := r.byID[id]; ok {
		return g, nil
	}
	return nil, service.ErrGroupNotFound
}

func (r *multiGroupStubRepo) GetByIDLite(ctx context.Context, id int64) (*service.Group, error) {
	return r.GetByID(ctx, id)
}

// C3 正向：anthropic 分组开启 ClaudeCodeOnly 并降级到 composite 池分组时，选中 OpenAI
// 账号必须经 OpenAI 兼容链转发，绝不能误入 GatewayService.Forward 把 API Key 发往 api.anthropic.com。
func TestClaudeCodeOnlyFallback_AnthropicToCompositePoolDelegatesOpenAIWithoutLeak(t *testing.T) {
	gin.SetMode(gin.TestMode)

	primaryID := int64(5101)
	fallbackID := int64(5102)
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
		Name:                  "comp-fallback-pool",
		Platform:              service.PlatformComposite,
		Status:                service.StatusActive,
		Hydrated:              true,
		AllowMessagesDispatch: true,
	}

	openAIAcc := &service.Account{
		ID:          8101,
		Name:        "oa-pool-member",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    1,
		GroupIDs:    []int64{fallbackID},
		Credentials: map[string]any{
			"api_key":       "sk-openai-secret-never-send-to-anthropic",
			"base_url":      "https://openai-mock.example/v1",
			"model_mapping": map[string]any{"shared-model": "gpt-5.4"},
		},
		Extra: map[string]any{
			"openai_responses_mode":      "force_chat_completions",
			"openai_responses_supported": false,
		},
	}
	antAcc := &service.Account{
		ID:          8102,
		Name:        "ant-pool-member",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    10,
		GroupIDs:    []int64{fallbackID},
		Credentials: map[string]any{
			"api_key":       "sk-ant",
			"base_url":      "https://anthropic-mock.example",
			"model_mapping": map[string]any{"shared-model": "claude-sonnet-4-5"},
		},
	}
	accounts := []*service.Account{openAIAcc, antAcc}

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
		return service.CompositeModelOwnership{
			Matched:               true,
			CandidatePlatforms:    []string{service.PlatformAnthropic, service.PlatformOpenAI},
			RequiredClaimStrength: service.CompositeClaimExplicit,
		}, nil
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

	body := `{"model":"shared-model","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", "curl/8.0") // 非 Claude Code 客户端，触发 FallbackGroupID
	apiKey := &service.APIKey{
		ID: 1, UserID: 1, GroupID: &primaryID, Group: primaryGroup,
		User: &service.User{ID: 1, Concurrency: 5},
	}
	ctx := context.WithValue(c.Request.Context(), ctxkey.Group, primaryGroup)
	c.Request = c.Request.WithContext(ctx)
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1, Concurrency: 5})

	h.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Empty(t, gwUpstream.snapshot(), "OpenAI APIKey must NEVER enter generic Anthropic HTTP upstream")
	require.Len(t, openAIUpstream.snapshot(), 1, "OpenAI pool account must be delegated to OpenAIGatewayService")
}

// H8：通用池委派 OpenAI 链因组推理强度策略 deny 返回 403 JSON 时，不得在尾部追加 SSE 错误帧。
func TestCompositePoolDelegatedReasoningDeny_PureJSONWithoutTrailingSSE(t *testing.T) {
	openAIAcc := &service.Account{
		ID:          8201,
		Name:        "oa-deny",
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
			"model_mapping": map[string]any{"shared-effort": "gpt-5.4"},
		},
	}
	antAcc := &service.Account{
		ID:          8202,
		Name:        "ant-peer",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    10,
		GroupIDs:    []int64{41011},
		Credentials: map[string]any{
			"api_key":       "sk-ant",
			"model_mapping": map[string]any{"shared-effort": "claude-sonnet-4-5"},
		},
	}
	harness := newCompositePoolMessagesHarness(t, []*service.Account{openAIAcc, antAcc})
	harness.group.AllowMessagesDispatch = true
	harness.group.MaxReasoningEffort = "medium"
	harness.group.MaxReasoningEffortOverLimit = service.ReasoningEffortOverLimitDeny

	c, rec := harness.newRequest(t, "/v1/messages",
		`{"model":"shared-effort","max_tokens":64,"output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`,
		service.PlatformAnthropic, service.PlatformOpenAI)
	harness.handler.Messages(c)

	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "event: error", "403 JSON body must not be corrupted with trailing SSE frames")
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &parsed),
		"response body must remain valid single JSON document: %s", rec.Body.String())
}

// C3 反向：composite 池分组开启 ClaudeCodeOnly（且未开启 AllowMessagesDispatch 或受原组策略限制）
// 降级到普通 anthropic 分组时，不得套用原分组的池策略把降级分组账号逐个踢进 502。
func TestClaudeCodeOnlyFallback_CompositePoolToAnthropicServesFallbackGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)

	primaryID := int64(5201)
	fallbackID := int64(5202)
	primaryGroup := &service.Group{
		ID:              primaryID,
		Name:            "comp-cc-only",
		Platform:        service.PlatformComposite,
		Status:          service.StatusActive,
		Hydrated:        true,
		ClaudeCodeOnly:  true,
		FallbackGroupID: &fallbackID,
	}
	fallbackGroup := &service.Group{
		ID:       fallbackID,
		Name:     "ant-fallback",
		Platform: service.PlatformAnthropic,
		Status:   service.StatusActive,
		Hydrated: true,
	}
	antAcc := &service.Account{
		ID:          8301,
		Name:        "ant-fallback-acc",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    1,
		GroupIDs:    []int64{fallbackID},
		Credentials: map[string]any{
			"api_key":  "sk-ant-fallback",
			"base_url": "https://anthropic-fallback.example",
		},
	}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security = config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}
	gwUpstream := &compositePoolFakeUpstream{
		respond: func(_ compositePoolUpstreamCall, _ int) *http.Response {
			return anthropicMessagesOKResponse()
		},
	}
	groupRepo := &multiGroupStubRepo{byID: map[int64]*service.Group{
		primaryID:  primaryGroup,
		fallbackID: fallbackGroup,
	}}
	schedCache := &platformScopedSchedulerCache{fakeSchedulerCache{accounts: []*service.Account{antAcc}}}
	snap := service.NewSchedulerSnapshotService(schedCache, nil, nil, nil, nil)
	bs := service.NewBillingService(cfg, nil)
	usageRepo := &compositePoolUsageLogRepo{}
	gwSvc := service.NewGatewayService(
		nil, groupRepo, usageRepo, nil, nil, nil, nil, nil, cfg, snap, nil, bs, nil, nil, nil,
		gwUpstream, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	oaSvc := service.NewOpenAIGatewayService(
		nil, usageRepo, nil, nil, nil, nil, nil, cfg, nil, nil, bs, nil, nil,
		&compositePoolFakeUpstream{}, service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, nil, nil, nil,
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

	body := `{"model":"claude-sonnet-4-5","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", "curl/8.0")
	ctx := service.WithCompositeRouteDecision(c.Request.Context(), service.CompositeRouteDecision{
		Matched:               true,
		Source:                service.CompositeRouteSourceAccountPool,
		GroupID:               primaryID,
		PublicModel:           "claude-sonnet-4-5",
		CandidatePlatforms:    []string{service.PlatformDeepseek, service.PlatformOpenAI},
		RequiredClaimStrength: service.CompositeClaimExplicit,
	})
	ctx = context.WithValue(ctx, ctxkey.Group, primaryGroup)
	c.Request = c.Request.WithContext(ctx)
	apiKey := &service.APIKey{
		ID: 1, UserID: 1, GroupID: &primaryID, Group: primaryGroup,
		User: &service.User{ID: 1, Concurrency: 5},
	}
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1, Concurrency: 5})

	h.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, gwUpstream.snapshot(), 1)
}
