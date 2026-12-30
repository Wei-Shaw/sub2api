package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayModelsChannelRestriction(t *testing.T) {
	const groupID int64 = 42
	const platform = service.PlatformDeepseek
	repo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: {{ID: 1, Platform: platform, Type: service.AccountTypeAPIKey, Credentials: map[string]any{
			"model_mapping": map[string]any{"alias": "internal", "priced": "priced", "provider/unpriced": "unpriced"},
		}}},
	}}
	for _, tc := range []struct {
		name, source string
		unrestricted bool
		allowlist    []string
		want         []string
	}{
		{"按渠道映射命中通配定价并保留别名", service.BillingModelSourceChannelMapped, false, nil, []string{"alias", "priced"}},
		{"按请求名计费不使用映射目标", service.BillingModelSourceRequested, false, nil, []string{"priced"}},
		{"按响应模型计费时沿用调度前检查", service.BillingModelSourceResponse, false, nil, []string{"alias", "priced"}},
		{"取分组白名单与渠道限制的交集", service.BillingModelSourceChannelMapped, false, []string{"provider/*", "alias"}, []string{"alias"}},
		{"空交集不回退到默认目录", service.BillingModelSourceRequested, false, []string{"alias"}, []string{}},
		{"按上游模型计费时不根据公开名误删别名", service.BillingModelSourceUpstream, false, nil, []string{"alias", "priced", "provider/unpriced"}},
		{"关闭渠道限制时保留原目录", service.BillingModelSourceChannelMapped, true, nil, []string{"alias", "priced", "provider/unpriced"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := service.Channel{
				ID: 1, Status: service.StatusActive, GroupIDs: []int64{groupID},
				RestrictModels: !tc.unrestricted, BillingModelSource: tc.source,
				ModelMapping: map[string]map[string]string{platform: {"alias": "public-target"}},
				ModelPricing: []service.ChannelModelPricing{{Platform: platform, Models: []string{"public-*", "priced"}}},
			}
			channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
				channels: []service.Channel{channel}, platforms: map[int64]string{groupID: platform},
			}, nil, nil, nil, nil)
			h := newGatewayModelsHandlerWithChannel(repo, channels)
			group := &service.Group{
				ID: groupID, Platform: platform,
				ModelAllowlist: service.GroupModelAllowlist{Enabled: tc.allowlist != nil, Models: tc.allowlist},
			}
			for _, codex := range []bool{false, true} {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
				if codex {
					h.CodexModels(c)
					require.Equal(t, http.StatusOK, rec.Code)
					var got codexModelsResponseForTest
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
					require.ElementsMatch(t, tc.want, codexModelSlugsForTest(got.Models))
				} else {
					h.Models(c)
					require.Equal(t, http.StatusOK, rec.Code)
					var got gatewayModelsResponseForTest
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
					require.NotNil(t, got.Data)
					require.ElementsMatch(t, tc.want, modelIDsForTest(got.Data))
				}
			}
		})
	}
}

func TestGatewayModelsChannelDefaultAndRetrieve(t *testing.T) {
	const groupID int64 = 45
	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI}
	allowed := openai.DefaultModels[0]
	channel := service.Channel{
		ID: 1, Status: service.StatusActive, GroupIDs: []int64{groupID}, RestrictModels: true,
		ModelPricing: []service.ChannelModelPricing{{Platform: group.Platform, Models: []string{allowed.ID}}},
	}
	channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
		channels: []service.Channel{channel}, platforms: map[int64]string{groupID: group.Platform},
	}, nil, nil, nil, nil)
	// Several default IDs may share a billing name. Compare with the channel check.
	original := append([]openai.Model(nil), openai.DefaultModels...)
	var want []openai.Model
	var blocked string
	for _, m := range original {
		if channels.IsModelRestricted(context.Background(), groupID, m.ID) {
			blocked = m.ID
			continue
		}
		want = append(want, m)
	}
	require.NotEmpty(t, blocked)
	h := newGatewayModelsHandlerWithChannel(&gatewayModelsAccountRepoStub{}, channels)
	get := func(id string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		if id != "" {
			c.Params = gin.Params{{Key: "model", Value: id}}
		}
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
		h.Models(c)
		return rec
	}
	rec := get("")
	require.Equal(t, http.StatusOK, rec.Code)
	var list struct{ Data []openai.Model }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Equal(t, want, list.Data)
	require.Equal(t, http.StatusNotFound, get(blocked).Code)
	single := get(allowed.ID)
	require.Equal(t, http.StatusOK, single.Code)
	var got openai.Model
	require.NoError(t, json.Unmarshal(single.Body.Bytes(), &got))
	require.Equal(t, allowed, got)
	require.Equal(t, original, openai.DefaultModels)
}

func TestGatewayModelsCompositeChannelRestriction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID int64 = 46

	repo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: {
			{
				ID: 1, Platform: service.PlatformDeepseek, Type: service.AccountTypeAPIKey,
				Credentials: map[string]any{
					"model_mapping": map[string]any{
						"shared-alias":   "ds-internal",
						"unpriced-on-ds": "ds-unpriced",
						"pool-allowed":   "ds-pool-ok",
						"pool-blocked":   "ds-pool-deny",
					},
				},
			},
			{
				ID: 2, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Credentials: map[string]any{
					"model_mapping": map[string]any{
						"pool-allowed": "oa-pool-unpriced",
						"pool-blocked": "oa-pool-deny",
					},
				},
			},
		},
	}}

	routes := &gatewayModelsRouteRepoStub{routes: []service.CompositeModelRoute{
		{
			ID: 1, GroupID: groupID, PublicModel: "rewritten-route",
			MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformOpenAI,
			UpstreamModel: "gpt-5.4", Endpoint: service.CompositeRouteEndpointAny, Enabled: true,
		},
		{
			ID: 2, GroupID: groupID, PublicModel: "blocked-route",
			MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformOpenAI,
			UpstreamModel: "gpt-unpriced", Endpoint: service.CompositeRouteEndpointAny, Enabled: true,
		},
		{
			ID: 3, GroupID: groupID, PublicModel: "chat-only-route",
			MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformOpenAI,
			UpstreamModel: "gpt-5.4", Endpoint: service.CompositeRouteEndpointChatCompletions, Enabled: true,
		},
		{
			ID: 4, GroupID: groupID, PublicModel: "split-ep-route",
			MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformAnthropic,
			UpstreamModel: "claude-priced", Endpoint: service.CompositeRouteEndpointMessages, Enabled: true,
		},
		{
			ID: 5, GroupID: groupID, PublicModel: "split-ep-route",
			MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformDeepseek,
			UpstreamModel: "ds-route-unpriced", Endpoint: service.CompositeRouteEndpointResponses, Enabled: true,
		},
	}}

	channel := service.Channel{
		ID:                 1,
		Status:             service.StatusActive,
		GroupIDs:           []int64{groupID},
		RestrictModels:     true,
		BillingModelSource: service.BillingModelSourceChannelMapped,
		// 高优先级平台 anthropic 的同名映射指向未定价目标，不得跨平台遮蔽 deepseek 账号归属的 shared-alias。
		ModelMapping: map[string]map[string]string{
			service.PlatformAnthropic: {"shared-alias": "anthropic-unpriced"},
		},
		ModelPricing: []service.ChannelModelPricing{
			// openai 给 unpriced-on-ds 配了定价，但该模型在分组内归属 deepseek，不得跨平台漏放。
			{Platform: service.PlatformOpenAI, Models: []string{"gpt-5.4", "unpriced-on-ds"}},
			{Platform: service.PlatformDeepseek, Models: []string{"shared-alias", "pool-allowed"}},
			{Platform: service.PlatformAnthropic, Models: []string{"claude-priced"}},
		},
	}

	channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
		channels:  []service.Channel{channel},
		platforms: map[int64]string{groupID: service.PlatformComposite},
	}, nil, nil, nil, nil)
	h := newGatewayModelsHandlerWithChannel(repo, channels, routes)
	group := &service.Group{ID: groupID, Platform: service.PlatformComposite}

	// 1. GET /v1/models：保留显式路由改写、未被跨平台映射遮蔽的别名、任一候选平台放行的池模型、可调用端点路由。
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
	h.Models(c)
	require.Equal(t, http.StatusOK, rec.Code)
	var modelsResp gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &modelsResp))
	require.ElementsMatch(t, []string{
		"rewritten-route",
		"shared-alias",
		"pool-allowed",
		"chat-only-route",
		"split-ep-route",
	}, modelIDsForTest(modelsResp.Data))

	// 2. GET /v1/models/:model：显式路由改写模型返回 200，受限模型返回 404。
	retrieve := func(modelID string) int {
		r := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(r)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models/"+modelID, nil)
		ctx.Params = gin.Params{{Key: "model", Value: modelID}}
		ctx.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
		h.Models(ctx)
		return r.Code
	}
	require.Equal(t, http.StatusOK, retrieve("rewritten-route"))
	require.Equal(t, http.StatusNotFound, retrieve("blocked-route"))
	require.Equal(t, http.StatusNotFound, retrieve("unpriced-on-ds"))

	// 3. CodexModels（Responses 端点作用域）：split-ep-route 在 responses 端点指向未定价模型，应被过滤；chat-only-route 本身不在 responses 目录中。
	codexRec := httptest.NewRecorder()
	codexCtx, _ := gin.CreateTestContext(codexRec)
	codexCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/models?format=codex", nil)
	codexCtx.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
	h.CodexModels(codexCtx)
	require.Equal(t, http.StatusOK, codexRec.Code)
	var codexResp codexModelsResponseForTest
	require.NoError(t, json.Unmarshal(codexRec.Body.Bytes(), &codexResp))
	require.ElementsMatch(t, []string{
		"rewritten-route",
		"shared-alias",
		"pool-allowed",
	}, codexModelSlugsForTest(codexResp.Models))

	// 4. BillingModelSourceUpstream：选号前无法静态决定账号映射后的上游模型，保留目录不误删。
	upstreamChannel := channel
	upstreamChannel.BillingModelSource = service.BillingModelSourceUpstream
	upstreamChannels := service.NewChannelService(&poolAttemptFakeChannelRepo{
		channels:  []service.Channel{upstreamChannel},
		platforms: map[int64]string{groupID: service.PlatformComposite},
	}, nil, nil, nil, nil)
	upstreamHandler := newGatewayModelsHandlerWithChannel(repo, upstreamChannels, routes)
	upRec := httptest.NewRecorder()
	upCtx, _ := gin.CreateTestContext(upRec)
	upCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	upCtx.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
	upstreamHandler.Models(upCtx)
	require.Equal(t, http.StatusOK, upRec.Code)
	var upResp gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(upRec.Body.Bytes(), &upResp))
	require.Contains(t, modelIDsForTest(upResp.Data), "unpriced-on-ds")
	require.Contains(t, modelIDsForTest(upResp.Data), "blocked-route")

	// 5. ForcePlatform 仅设置在 gin.Context 时，Handler 与渠道过滤平台作用域依然对齐。
	forceRec := httptest.NewRecorder()
	forceCtx, _ := gin.CreateTestContext(forceRec)
	forceCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	forceCtx.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
	forceCtx.Set(string(middleware.ContextKeyForcePlatform), service.PlatformOpenAI)
	h.Models(forceCtx)
	require.Equal(t, http.StatusOK, forceRec.Code)
	var forceResp gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(forceRec.Body.Bytes(), &forceResp))
	// repo 中 ID=2 的 OpenAI 账号仅声明了 pool-allowed / pool-blocked，均未在 openai 定价列表中。
	require.Empty(t, modelIDsForTest(forceResp.Data))
}

func TestGatewayModelsSystemOneChannelRestriction(t *testing.T) {
	const groupID int64 = 49
	repo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: {{ID: 1, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey}},
	}}
	routes := &gatewayModelsRouteRepoStub{routes: []service.CompositeModelRoute{
		{Enabled: true, PublicModel: "alias", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformTypeSafe, UpstreamModel: "jev-latest"},
		{Enabled: true, PublicModel: "alias", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformOpenAI, UpstreamModel: "priced", Endpoint: service.CompositeRouteEndpointResponses},
	}}
	channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
		channels: []service.Channel{{
			ID: 1, Status: service.StatusActive, GroupIDs: []int64{groupID}, RestrictModels: true,
			ModelPricing: []service.ChannelModelPricing{{Platform: service.PlatformOpenAI, Models: []string{"priced"}}},
		}}, platforms: map[int64]string{groupID: service.PlatformComposite},
	}, nil, nil, nil, nil)
	h := newGatewayModelsHandlerWithChannel(repo, channels, routes)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{ID: groupID, Platform: service.PlatformComposite}})
	h.Models(c)
	var result gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	require.Equal(t, []string{"alias"}, modelIDsForTest(result.Data))
	require.Equal(t, []map[string]string{}, result.Models)
}

func TestGatewayModelsCompositeEdgeCases(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID int64 = 47

	t.Run("exact any 路由遮蔽特定端点 prefix 路由且无对应平台账号不误放行", func(t *testing.T) {
		repo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
			groupID: {{
				ID: 1, Platform: service.PlatformDeepseek, Type: service.AccountTypeAPIKey,
				Credentials: map[string]any{"model_mapping": map[string]any{"ds-ok": "ds-ok"}},
			}},
		}}
		routes := &gatewayModelsRouteRepoStub{routes: []service.CompositeModelRoute{
			// Exact any 路由（未定价）优先级高于特定端点的 prefix 路由（已定价），不应被 prefix 误放行。
			{
				ID: 1, GroupID: groupID, PublicModel: "team-exact",
				MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformDeepseek,
				UpstreamModel: "ds-unpriced", Endpoint: service.CompositeRouteEndpointAny, Enabled: true,
			},
			{
				ID: 2, GroupID: groupID, PublicModel: "team-",
				MatchType: service.CompositeRouteMatchPrefix, TargetPlatform: service.PlatformOpenAI,
				UpstreamModel: "gpt-5.4", Endpoint: service.CompositeRouteEndpointChatCompletions, Enabled: true,
			},
			// 组内无 openai 账号，responses 路由将 gpt-5.4 指向未定价 deepseek 模型，通用目录不应因 openai 渠道价误放行。
			{
				ID: 3, GroupID: groupID, PublicModel: "gpt-5.4",
				MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformDeepseek,
				UpstreamModel: "ds-unpriced", Endpoint: service.CompositeRouteEndpointResponses, Enabled: true,
			},
		}}
		channel := service.Channel{
			ID: 1, Status: service.StatusActive, GroupIDs: []int64{groupID}, RestrictModels: true,
			ModelPricing: []service.ChannelModelPricing{
				{Platform: service.PlatformOpenAI, Models: []string{"gpt-5.4"}},
				{Platform: service.PlatformDeepseek, Models: []string{"ds-ok"}},
			},
		}
		channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
			channels: []service.Channel{channel}, platforms: map[int64]string{groupID: service.PlatformComposite},
		}, nil, nil, nil, nil)
		h := newGatewayModelsHandlerWithChannel(repo, channels, routes)
		group := &service.Group{ID: groupID, Platform: service.PlatformComposite}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
		h.Models(c)
		require.Equal(t, http.StatusOK, rec.Code)
		var resp gatewayModelsResponseForTest
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, []string{"ds-ok"}, modelIDsForTest(resp.Data))
	})

	t.Run("空账号 composite 默认目录与混合调度 Antigravity 按探测器平台过滤", func(t *testing.T) {
		allowedOpenAI := openai.DefaultModels[0].ID
		channel := service.Channel{
			ID: 1, Status: service.StatusActive, GroupIDs: []int64{groupID}, RestrictModels: true,
			ModelPricing: []service.ChannelModelPricing{
				{Platform: service.PlatformOpenAI, Models: []string{allowedOpenAI}},
			},
		}
		channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
			channels: []service.Channel{channel}, platforms: map[int64]string{groupID: service.PlatformComposite},
		}, nil, nil, nil, nil)
		h := newGatewayModelsHandlerWithChannel(&gatewayModelsAccountRepoStub{}, channels)
		group := &service.Group{ID: groupID, Platform: service.PlatformComposite}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
		h.Models(c)
		require.Equal(t, http.StatusOK, rec.Code)
		var resp gatewayModelsResponseForTest
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		ids := modelIDsForTest(resp.Data)
		require.Contains(t, ids, allowedOpenAI)
		for _, id := range ids {
			require.False(t, channels.IsModelRestricted(
				service.WithResolvedTargetPlatform(context.Background(), service.PlatformOpenAI),
				groupID, id,
			))
		}

		// 混合调度 Antigravity 账号（空 model_mapping）在 composite 下按探测器平台（anthropic/gemini）检查渠道定价。
		mixedRepo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
			groupID: {{
				ID: 9, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
				Extra: map[string]any{"mixed_scheduling": true},
			}},
		}}
		mixedChannel := service.Channel{
			ID: 2, Status: service.StatusActive, GroupIDs: []int64{groupID}, RestrictModels: true,
			ModelPricing: []service.ChannelModelPricing{
				{Platform: service.PlatformAnthropic, Models: []string{"claude-sonnet-4-6"}},
			},
		}
		mixedChannels := service.NewChannelService(&poolAttemptFakeChannelRepo{
			channels: []service.Channel{mixedChannel}, platforms: map[int64]string{groupID: service.PlatformComposite},
		}, nil, nil, nil, nil)
		mixedHandler := newGatewayModelsHandlerWithChannel(mixedRepo, mixedChannels)
		mixedRec := httptest.NewRecorder()
		mixedCtx, _ := gin.CreateTestContext(mixedRec)
		mixedCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		mixedCtx.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
		mixedHandler.Models(mixedCtx)
		require.Equal(t, http.StatusOK, mixedRec.Code)
		var mixedResp gatewayModelsResponseForTest
		require.NoError(t, json.Unmarshal(mixedRec.Body.Bytes(), &mixedResp))
		require.Equal(t, []string{"claude-sonnet-4-6"}, modelIDsForTest(mixedResp.Data))
	})
}
