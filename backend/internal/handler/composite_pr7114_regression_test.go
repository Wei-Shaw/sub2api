//go:build unit

package handler

import (
	"context"
	"io"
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
	"github.com/tidwall/gjson"
)

// P0-2 回归（1）：普通 anthropic → anthropic ClaudeCodeOnly 跨组降级时，
// 入账 UsageLog 必须保留原计费分组（G1）绑定的 ChannelID 与 BillingModelSource，
// 不得因兜底组 G2 未配置重命名映射而被擦除。
func TestClaudeCodeOnlyFallback_PreservesPrimaryGroupChannelAttribution(t *testing.T) {
	gin.SetMode(gin.TestMode)

	primaryID := int64(8301)
	fallbackID := int64(8302)
	primaryGroup := &service.Group{
		ID:              primaryID,
		Name:            "ant-primary-ch",
		Platform:        service.PlatformAnthropic,
		Status:          service.StatusActive,
		Hydrated:        true,
		ClaudeCodeOnly:  true,
		FallbackGroupID: &fallbackID,
	}
	fallbackGroup := &service.Group{
		ID:       fallbackID,
		Name:     "ant-fallback-no-ch",
		Platform: service.PlatformAnthropic,
		Status:   service.StatusActive,
		Hydrated: true,
	}

	fallbackAcc := &service.Account{
		ID:          8310,
		Name:        "ant-fb-acc",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		GroupIDs:    []int64{fallbackID},
		Credentials: map[string]any{
			"api_key":       "sk-ant-fb",
			"base_url":      "https://anthropic-fb.example",
			"model_mapping": map[string]any{"claude-sonnet-4-5": "claude-haiku-4-5"},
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
	schedCache := &platformScopedSchedulerCache{fakeSchedulerCache{accounts: []*service.Account{fallbackAcc}}}
	snap := service.NewSchedulerSnapshotService(schedCache, nil, nil, nil, nil)
	bs := service.NewBillingService(cfg, nil)
	usageRepo := &compositePoolUsageLogRepo{}

	channelSvc := service.NewChannelService(&poolAttemptFakeChannelRepo{
		channels: []service.Channel{{
			ID:                 991,
			Status:             service.StatusActive,
			GroupIDs:           []int64{primaryID},
			BillingModelSource: service.BillingModelSourceRequested,
		}},
		platforms: map[int64]string{
			primaryID:  service.PlatformAnthropic,
			fallbackID: service.PlatformAnthropic,
		},
	}, nil, nil, nil, nil)
	resolver := service.NewModelPricingResolver(channelSvc, bs)

	gwSvc := service.NewGatewayService(
		nil, groupRepo, usageRepo, nil, nil, nil, nil, nil, cfg, snap, nil, bs, nil, nil, nil,
		gwUpstream, nil, nil, nil, nil, nil, nil, nil, channelSvc, resolver, nil, nil, nil,
	)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)

	h := &GatewayHandler{
		gatewayService:      gwSvc,
		billingCacheService: billingCache,
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		maxAccountSwitches:  3,
		cfg:                 cfg,
	}

	body := `{"model":"claude-sonnet-4-5","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", "curl/8.0")
	apiKey := &service.APIKey{
		ID: 1, UserID: 1, GroupID: &primaryID, Group: primaryGroup,
		User: &service.User{ID: 1, Concurrency: 5},
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, primaryGroup))
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1, Concurrency: 5})

	h.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	logs := usageRepo.snapshot()
	require.Len(t, logs, 1)
	require.NotNil(t, logs[0].ChannelID, "primary billing group's ChannelID must not be wiped by fallback group")
	require.EqualValues(t, 991, *logs[0].ChannelID)
	require.Equal(t, "claude-sonnet-4-5", logs[0].Model, "primary group's BillingModelSource=requested must be preserved over fallback account mapping")
}

// P0-2 回归（2）：ClaudeCodeOnly 降级到配置了显式 CompositeModelRoute（改写 UpstreamModel）
// 的 composite 分组时，首账号 429 后的第 2 轮选号必须按改写后的模型继续选中备号完成 failover。
func TestClaudeCodeOnlyFallback_ExplicitCompositeRouteSecondAttemptFailoverSucceeds(t *testing.T) {
	gin.SetMode(gin.TestMode)

	primaryID := int64(8401)
	fallbackID := int64(8402)
	primaryGroup := &service.Group{
		ID:              primaryID,
		Name:            "ant-primary",
		Platform:        service.PlatformAnthropic,
		Status:          service.StatusActive,
		Hydrated:        true,
		ClaudeCodeOnly:  true,
		FallbackGroupID: &fallbackID,
	}
	fallbackGroup := &service.Group{
		ID:       fallbackID,
		Name:     "comp-explicit-route",
		Platform: service.PlatformComposite,
		Status:   service.StatusActive,
		Hydrated: true,
	}

	acc1 := &service.Account{
		ID:          8411,
		Name:        "ant-acc-1-429",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    1,
		GroupIDs:    []int64{fallbackID},
		Credentials: map[string]any{
			"api_key":       "sk-ant-1",
			"base_url":      "https://anthropic-1.example",
			"model_mapping": map[string]any{"claude-haiku-4-5": "claude-haiku-4-5"},
		},
	}
	acc2 := &service.Account{
		ID:          8412,
		Name:        "ant-acc-2-ok",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    2,
		GroupIDs:    []int64{fallbackID},
		Credentials: map[string]any{
			"api_key":       "sk-ant-2",
			"base_url":      "https://anthropic-2.example",
			"model_mapping": map[string]any{"claude-haiku-4-5": "claude-haiku-4-5"},
		},
	}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security = config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}

	gwUpstream := &compositePoolFakeUpstream{
		respond: func(call compositePoolUpstreamCall, _ int) *http.Response {
			if call.AccountID == acc1.ID {
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"api_error","message":"upstream 500"}}`)),
				}
			}
			return anthropicMessagesOKResponse()
		},
	}
	groupRepo := &multiGroupStubRepo{byID: map[int64]*service.Group{
		primaryID:  primaryGroup,
		fallbackID: fallbackGroup,
	}}
	schedCache := &platformScopedSchedulerCache{fakeSchedulerCache{accounts: []*service.Account{acc1, acc2}}}
	snap := service.NewSchedulerSnapshotService(schedCache, nil, nil, nil, nil)
	bs := service.NewBillingService(cfg, nil)
	usageRepo := &compositePoolUsageLogRepo{}

	compositeResolver := service.NewCompositeRouteResolver(&compositeWSRouteRepo{routes: []service.CompositeModelRoute{{
		ID:             1,
		GroupID:        fallbackID,
		PublicModel:    "claude-sonnet-4-5",
		MatchType:      service.CompositeRouteMatchExact,
		TargetPlatform: service.PlatformAnthropic,
		UpstreamModel:  "claude-haiku-4-5",
		Endpoint:       service.CompositeRouteEndpointAny,
		Enabled:        true,
	}}})
	rateLimitSvc := service.NewRateLimitService(nil, nil, cfg, nil, nil)
	gwSvc := service.NewGatewayService(
		nil, groupRepo, usageRepo, nil, nil, nil, nil, nil, cfg, snap, nil, bs, rateLimitSvc, nil, nil,
		gwUpstream, nil, nil, nil, nil, nil, nil, nil, nil, nil, compositeResolver, nil, nil,
	)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)

	h := &GatewayHandler{
		gatewayService:      gwSvc,
		billingCacheService: billingCache,
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		maxAccountSwitches:  3,
		cfg:                 cfg,
	}

	body := `{"model":"claude-sonnet-4-5","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", "curl/8.0")
	apiKey := &service.APIKey{
		ID: 1, UserID: 1, GroupID: &primaryID, Group: primaryGroup,
		User: &service.User{ID: 1, Concurrency: 5, Balance: 10},
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, primaryGroup))
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1, Concurrency: 5})

	h.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	calls := gwUpstream.snapshot()
	require.Len(t, calls, 2, "must try acc1 (429) then fail over to acc2 using rewritten UpstreamModel")
	require.Equal(t, acc1.ID, calls[0].AccountID)
	require.Equal(t, acc2.ID, calls[1].AccountID)
}

// P1-5 回归：ResponsesWebSocket 在 composite 组模型解析为跨平台账号池（如 ["deepseek", "openai"]
// 或 ["grok", "openai"]）时，收窄到支持 WS 的平台正常建连并保留公开模型名，不再误关 1008。
func TestOpenAIResponsesWebSocket_CompositePoolNarrowsAndConnects(t *testing.T) {
	for _, candidates := range [][]string{
		{service.PlatformDeepseek, service.PlatformOpenAI},
		{service.PlatformGrok, service.PlatformOpenAI},
	} {
		t.Run(strings.Join(candidates, "+"), func(t *testing.T) {
			resolver := service.NewCompositeRouteResolver(nil)
			resolver.SetModelOwnershipResolver(func(context.Context, int64, string) (service.CompositeModelOwnership, error) {
				return service.CompositeModelOwnership{
					Matched:               true,
					CandidatePlatforms:    candidates,
					RequiredClaimStrength: service.CompositeClaimExplicit,
				}, nil
			})
			got := runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
				firstPayload:        `{"type":"response.create","model":"gpt-5.4","input":"hi"}`,
				secondPayload:       `{"type":"response.create","input":"again"}`,
				group:               compositeWSGroup("gpt-5.4"),
				accountPlatform:     service.PlatformOpenAI,
				ingressMode:         service.OpenAIWSIngressModePassthrough,
				compositeResolver:   resolver,
				accountModelMapping: map[string]any{"gpt-5.4": "gpt-5.4"},
			})
			require.Len(t, got.upstreamPayloads, 2)
			for i, payload := range got.upstreamPayloads {
				require.Equal(t, "gpt-5.4", gjson.GetBytes(payload, "model").String())
				require.Equal(t, "gpt-5.4", got.logs[i].RequestedModel)
			}
		})
	}
}
