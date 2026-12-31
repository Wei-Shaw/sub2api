package handler

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCompositeTargetPlatformAllowedResolvesKnownAllowedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/embeddings", nil)
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}

	require.True(t, compositeTargetPlatformAllowed(c, apiKey, "text-embedding-3-large", service.PlatformOpenAI))
	platform, ok := service.ResolvedTargetPlatformFromContext(c.Request.Context())
	require.True(t, ok)
	require.Equal(t, service.PlatformOpenAI, platform)
}

func TestOpenAICompatibleTextTargetAllowsCompositeProviders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	providers := []struct {
		model    string
		platform string
	}{
		{model: "grok-4.3", platform: service.PlatformGrok},
		{model: "kimi-k2-thinking", platform: service.PlatformKimi},
		{model: "k3", platform: service.PlatformKimi},
		{model: "glm-5.2", platform: service.PlatformZhipu},
		{model: "deepseek-v3.2", platform: service.PlatformDeepseek},
		{model: "MiniMax-M3", platform: service.PlatformMiniMax},
	}
	for _, path := range []string{"/v1/messages", "/v1/chat/completions", "/v1/responses", "/v1/responses/input_tokens", "/v1/messages/count_tokens"} {
		for _, provider := range providers {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", path, nil)
			apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}

			require.True(t, openAICompatibleTextTargetAllowed(c, apiKey, provider.model), "path=%s model=%s", path, provider.model)
			platform, ok := service.ResolvedTargetPlatformFromContext(c.Request.Context())
			require.True(t, ok, "path=%s model=%s", path, provider.model)
			require.Equal(t, provider.platform, platform, "path=%s model=%s", path, provider.model)
		}
	}
}

// ollama_cloud 目标不会经 DetectModelPlatform 的模型名前缀产生（无 ollama 前缀，
// fail closed），只能来自 composite 路由已解析的 context；这里预置解析结果后
// 断言文本目标白名单放行 ollama_cloud。
func TestOpenAICompatibleTextTargetAllowsOllamaCloudResolvedRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, path := range []string{"/v1/messages", "/v1/chat/completions", "/v1/responses", "/v1/responses/input_tokens", "/v1/messages/count_tokens"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", path, nil)
		c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), service.PlatformOllamaCloud))
		apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}

		require.True(t, openAICompatibleTextTargetAllowed(c, apiKey, "gpt-oss:20b"), "path=%s", path)
	}
}

// WS ingress 对 CN 账号既过不了 transport 过滤、HTTP 桥也没有 Responses 转换，
// 放行只会把明确的策略拒绝换成 "no available account"，因此 WS 白名单保持 openai+grok。
func TestResponsesWebSocketCompositePlatformGuardKeepsOpenAIAndGrokOnly(t *testing.T) {
	require.True(t, isResponsesWebSocketCompositePlatform(service.PlatformOpenAI))
	require.True(t, isResponsesWebSocketCompositePlatform(service.PlatformGrok))
	for _, platform := range []string{
		service.PlatformKimi, service.PlatformZhipu, service.PlatformDeepseek, service.PlatformMiniMax,
		service.PlatformAnthropic, service.PlatformGemini,
	} {
		require.False(t, isResponsesWebSocketCompositePlatform(platform), "platform=%s", platform)
	}
}

func TestCompositeTargetPlatformAllowedRejectsWrongOrUnknownModel(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name  string
		model string
	}{
		{name: "wrong provider", model: "claude-sonnet-4-5"},
		{name: "unknown provider", model: "llama-4-maverick"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/embeddings", nil)
			apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}

			require.False(t, compositeTargetPlatformAllowed(c, apiKey, tc.model, service.PlatformOpenAI))
		})
	}
}

func TestCompositeTargetPlatformResolvedRejectsUnknownModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}

	require.False(t, compositeTargetPlatformResolved(c, apiKey, "llama-4-maverick"))
	_, ok := service.ResolvedTargetPlatformFromContext(c.Request.Context())
	require.False(t, ok)
}

func TestCompositeTargetPlatformResolvedAllowsConcreteGroupWithoutResolution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformAnthropic}}

	require.True(t, compositeTargetPlatformResolved(c, apiKey, "llama-4-maverick"))
}

func TestOpenAIReasoningEffortPolicyForCompositeTarget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{
		Platform:           service.PlatformComposite,
		MaxReasoningEffort: "medium",
		ReasoningEffortMappings: []service.ReasoningEffortMapping{
			{From: "max", To: "xhigh"},
		},
	}
	apiKey := &service.APIKey{Group: group}
	body := []byte(`{"reasoning":{"effort":"max"}}`)

	openAICtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	openAICtx.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	openAICtx.Request = openAICtx.Request.WithContext(service.WithResolvedTargetPlatform(openAICtx.Request.Context(), service.PlatformOpenAI))
	got, changed, err := applyOpenAIReasoningEffortPolicyForRequest(openAICtx, apiKey, body)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"reasoning":{"effort":"medium"}}`, string(got))
	requested := service.RequestedReasoningEffortFromContext(openAICtx.Request.Context())
	require.NotNil(t, requested)
	require.Equal(t, "max", *requested)

	bindOpenAIReasoningEffortPolicyForMessagesRequest(openAICtx, apiKey, []byte(`{"output_config":{"effort":"max"}}`))
	bound, changed, err := service.ApplyOpenAIReasoningEffortPolicyFromContext(openAICtx.Request.Context(), body)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"reasoning":{"effort":"medium"}}`, string(bound))

	synthesizedGroup := &service.Group{
		Platform: service.PlatformComposite,
		ReasoningEffortMappings: []service.ReasoningEffortMapping{
			{From: "medium", To: "low"},
			{From: "none", To: "low"},
		},
	}
	synthesizedAPIKey := &service.APIKey{Group: synthesizedGroup}
	for _, tc := range []struct {
		name     string
		request  string
		response string
		want     string
	}{
		{name: "default medium", request: `{"model":"gpt-5"}`, response: `{"reasoning":{"effort":"medium"}}`, want: "medium"},
		{name: "disabled thinking none", request: `{"model":"gpt-5","thinking":{"type":"disabled"}}`, response: `{"reasoning":{"effort":"none"}}`, want: "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			omittedCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
			omittedCtx.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			omittedCtx.Request = omittedCtx.Request.WithContext(service.WithResolvedTargetPlatform(omittedCtx.Request.Context(), service.PlatformOpenAI))
			bindOpenAIReasoningEffortPolicyForMessagesRequest(omittedCtx, synthesizedAPIKey, []byte(tc.request))
			got, changed, err := service.ApplyOpenAIReasoningEffortPolicyFromContext(omittedCtx.Request.Context(), []byte(tc.response))
			require.NoError(t, err)
			require.Equal(t, tc.want != "medium", changed)
			require.Equal(t, tc.want, gjson.GetBytes(got, "reasoning.effort").String())
		})
	}

	denyGroup := *group
	denyGroup.MaxReasoningEffortOverLimit = service.ReasoningEffortOverLimitDeny
	denyAPIKey := &service.APIKey{Group: &denyGroup}
	denyCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	denyCtx.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	denyCtx.Request = denyCtx.Request.WithContext(service.WithResolvedTargetPlatform(denyCtx.Request.Context(), service.PlatformOpenAI))
	_, _, err = applyOpenAIReasoningEffortPolicyForRequest(denyCtx, denyAPIKey, body)
	require.Error(t, err)
	var overLimit *service.ReasoningEffortOverLimitError
	require.ErrorAs(t, err, &overLimit)

	mappingDenyGroup := *group
	mappingDenyGroup.MaxReasoningEffort = ""
	mappingDenyGroup.ReasoningEffortMappings = []service.ReasoningEffortMapping{
		{From: "max", To: service.ReasoningEffortMappingDeny},
	}
	mappingDenyAPIKey := &service.APIKey{Group: &mappingDenyGroup}
	mappingDenyCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	mappingDenyCtx.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	mappingDenyCtx.Request = mappingDenyCtx.Request.WithContext(service.WithResolvedTargetPlatform(mappingDenyCtx.Request.Context(), service.PlatformOpenAI))
	_, changed, err = applyOpenAIReasoningEffortPolicyForRequest(mappingDenyCtx, mappingDenyAPIKey, body)
	require.Error(t, err)
	require.False(t, changed)
	var mappingDenied *service.ReasoningEffortMappingDeniedError
	require.ErrorAs(t, err, &mappingDenied)
	require.Equal(t, "max", mappingDenied.Requested)
	require.Contains(t, mappingDenied.Error(), "denied by this group's mapping policy")

	grokCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	grokCtx.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	grokCtx.Request = grokCtx.Request.WithContext(service.WithResolvedTargetPlatform(grokCtx.Request.Context(), service.PlatformGrok))
	got, changed, err = applyOpenAIReasoningEffortPolicyForRequest(grokCtx, apiKey, body)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, body, got)
}

func TestOpenAIShapedReasoningEffortPolicyForAnthropicGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	apiKey := &service.APIKey{Group: &service.Group{
		Platform:           service.PlatformAnthropic,
		MaxReasoningEffort: "xhigh",
	}}

	got, changed, err := applyOpenAIReasoningEffortPolicyForRequest(c, apiKey, []byte(`{"reasoning":{"effort":"max"}}`))
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "xhigh", gjson.GetBytes(got, "reasoning.effort").String())
}

func TestAnthropicReasoningEffortPolicyForConcreteAndCompositeTargets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"claude-fable-5-1","output_config":{"effort":"max"}}`)
	policy := func(platform string) *service.APIKey {
		return &service.APIKey{Group: &service.Group{
			Platform:           platform,
			MaxReasoningEffort: "xhigh",
			ReasoningEffortMappings: []service.ReasoningEffortMapping{
				{From: "max", To: "xhigh"},
			},
		}}
	}

	concrete, _ := gin.CreateTestContext(httptest.NewRecorder())
	concrete.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	got, changed, err := applyAnthropicReasoningEffortPolicyForRequest(concrete, policy(service.PlatformAnthropic), body)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"model":"claude-fable-5-1","output_config":{"effort":"xhigh"}}`, string(got))

	denyMax := policy(service.PlatformAnthropic)
	denyMax.Group.ReasoningEffortMappings = nil
	denyMax.Group.MaxReasoningEffortOverLimit = service.ReasoningEffortOverLimitDeny
	_, changed, err = applyAnthropicReasoningEffortPolicyForRequest(concrete, denyMax, body)
	require.Error(t, err)
	require.False(t, changed)
	var overLimit *service.ReasoningEffortOverLimitError
	require.ErrorAs(t, err, &overLimit)
	require.Equal(t, "max", overLimit.Requested)
	require.Equal(t, "xhigh", overLimit.Max)

	composite, _ := gin.CreateTestContext(httptest.NewRecorder())
	composite.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	composite.Request = composite.Request.WithContext(service.WithResolvedTargetPlatform(composite.Request.Context(), service.PlatformAnthropic))
	got, changed, err = applyAnthropicReasoningEffortPolicyForRequest(composite, policy(service.PlatformComposite), body)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "xhigh", gjson.GetBytes(got, "output_config.effort").String())

	openAI, _ := gin.CreateTestContext(httptest.NewRecorder())
	openAI.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	openAI.Request = openAI.Request.WithContext(service.WithResolvedTargetPlatform(openAI.Request.Context(), service.PlatformOpenAI))
	got, changed, err = applyAnthropicReasoningEffortPolicyForRequest(openAI, policy(service.PlatformComposite), body)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, body, got)
}

func TestAnthropicCompositePolicyClampsUnsupportedMinimalToLow(t *testing.T) {
	maxEffort, mappings := anthropicCompatibleReasoningEffortPolicy("minimal", []service.ReasoningEffortMapping{{From: "max", To: "minimal"}})
	require.Equal(t, "low", maxEffort)
	require.Equal(t, []service.ReasoningEffortMapping{{From: "max", To: "low"}}, mappings)
}

func TestCompositeCNReasoningEffortPolicies(testContext *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, platform := range []string{service.PlatformDeepseek, service.PlatformKimi, service.PlatformZhipu, service.PlatformMiniMax, service.PlatformGrok, service.PlatformGemini, service.PlatformOpenCodeGo, service.PlatformCommandCode, service.PlatformCline} {
		testContext.Run(platform, func(testContext *testing.T) {
			ginContext, _ := gin.CreateTestContext(httptest.NewRecorder())
			ginContext.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			ginContext.Request = ginContext.Request.WithContext(service.WithResolvedTargetPlatform(ginContext.Request.Context(), platform))
			apiKey := &service.APIKey{Group: &service.Group{
				Platform: service.PlatformComposite,
				ReasoningEffortMappings: []service.ReasoningEffortMapping{
					{From: "low", To: "max", MatchType: "exact", Model: "deepseek-flash"},
				},
			}}
			body := []byte(`{"model":"deepseek-flash","output_config":{"effort":"low"}}`)
			wantEffort := "low"
			if service.IsCNProvider(platform) {
				wantEffort = "max"
			}
			for _, apply := range []func(*gin.Context, *service.APIKey, []byte) ([]byte, bool, error){applyOpenAIReasoningEffortPolicyForRequest, applyAnthropicReasoningEffortPolicyForRequest} {
				got, changed, err := apply(ginContext, apiKey, body)
				require.NoError(testContext, err)
				require.Equal(testContext, service.IsCNProvider(platform), changed)
				require.Equal(testContext, wantEffort, gjson.GetBytes(got, "output_config.effort").String())
			}
			bindOpenAIReasoningEffortPolicyForMessagesRequest(ginContext, apiKey, body)
			got, _, err := service.ApplyOpenAIReasoningEffortPolicyFromContext(ginContext.Request.Context(), body)
			require.NoError(testContext, err)
			require.Equal(testContext, wantEffort, gjson.GetBytes(got, "output_config.effort").String())
			if !service.IsCNProvider(platform) {
				return
			}
			require.Equal(testContext, "low", *service.RequestedReasoningEffortFromContext(ginContext.Request.Context()))
			apiKey.Group.ReasoningEffortMappings[0].To = "minimal"
			openAIBody, _, err := applyOpenAIReasoningEffortPolicyForRequest(ginContext, apiKey, []byte(`{"model":"deepseek-flash","reasoning_effort":"low"}`))
			require.NoError(testContext, err)
			require.Equal(testContext, "minimal", gjson.GetBytes(openAIBody, "reasoning_effort").String())
			bindOpenAIReasoningEffortPolicyForMessagesRequest(ginContext, apiKey, body)
			got, _, err = service.ApplyOpenAIReasoningEffortPolicyFromContext(ginContext.Request.Context(), body)
			require.NoError(testContext, err)
			require.Equal(testContext, "low", gjson.GetBytes(got, "output_config.effort").String())
			require.Equal(testContext, "minimal", apiKey.Group.ReasoningEffortMappings[0].To)
			apiKey.Group.MaxReasoningEffort = "minimal"
			maxEffort, _, _, ok := anthropicReasoningEffortPolicyForRequest(ginContext, apiKey)
			require.True(testContext, ok)
			require.Equal(testContext, "low", maxEffort)
			ceilingBody := []byte(`{"model":"deepseek-flash","output_config":{"effort":"max"}}`)
			bindOpenAIReasoningEffortPolicyForMessagesRequest(ginContext, apiKey, ceilingBody)
			got, _, err = service.ApplyOpenAIReasoningEffortPolicyFromContext(ginContext.Request.Context(), ceilingBody)
			require.NoError(testContext, err)
			require.Equal(testContext, "minimal", gjson.GetBytes(got, "output_config.effort").String())
			fresh, _ := gin.CreateTestContext(httptest.NewRecorder())
			fresh.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			fresh.Request = fresh.Request.WithContext(service.WithResolvedTargetPlatform(fresh.Request.Context(), platform))
			omitted := []byte(`{"model":"deepseek-flash","thinking":{"type":"enabled"}}`)
			bindOpenAIReasoningEffortPolicyForMessagesRequest(fresh, apiKey, omitted)
			got, changed, err := service.ApplyOpenAIReasoningEffortPolicyFromContext(fresh.Request.Context(), omitted)
			require.NoError(testContext, err)
			require.False(testContext, changed)
			require.Equal(testContext, omitted, got)
			apiKey.Group.MaxReasoningEffort = ""
			apiKey.Group.ReasoningEffortMappings = nil
			for _, apply := range []func(*gin.Context, *service.APIKey, []byte) ([]byte, bool, error){applyOpenAIReasoningEffortPolicyForRequest, applyAnthropicReasoningEffortPolicyForRequest} {
				got, changed, err := apply(fresh, apiKey, body)
				require.NoError(testContext, err)
				require.False(testContext, changed)
				require.Equal(testContext, body, got)
			}
		})
	}
}

func TestClientRequestedModelUsesCompositePublicModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	c.Request = c.Request.WithContext(service.WithCompositeRouteDecision(c.Request.Context(), service.CompositeRouteDecision{
		Matched:        true,
		Source:         service.CompositeRouteSourceExplicit,
		PublicModel:    "public-alias",
		TargetPlatform: service.PlatformOpenAI,
		UpstreamModel:  "gpt-5",
	}))

	input := buildContentModerationInput(c, nil, middleware2.AuthSubject{UserID: 42}, service.ContentModerationProtocolOpenAIChat, "gpt-5", nil)
	require.Equal(t, "public-alias", input.Model)
	require.Equal(t, service.PlatformOpenAI, input.Provider)

	fields := clientRequestedUsageFields(c, service.ChannelMappingResult{MappedModel: "gpt-5"}, "gpt-5", "gpt-5")
	require.Equal(t, "public-alias", fields.OriginalModel)
	require.Equal(t, "public-alias", fields.ChannelMappedModel)
	require.Equal(t, "public-alias\u2192gpt-5", fields.ModelMappingChain)
}

type compositePassthroughUpstreamStub struct {
	service.HTTPUpstream
	resp *http.Response
}

func (u *compositePassthroughUpstreamStub) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.resp, nil
}

func (u *compositePassthroughUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestOpenAIResponsesHTTPPassthrough_CompositeRouteRecordsUpstreamModelAndMappingChain(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name           string
		publicModel    string
		upstreamModel  string
		stream         bool
		routeRewritten bool
		wantChain      string
	}{
		{
			name:           "composite_route_stream",
			publicModel:    "gpt-6.2-astra",
			upstreamModel:  "gpt-6.3-astra",
			stream:         true,
			routeRewritten: true,
			wantChain:      "gpt-6.2-astra\u2192gpt-6.3-astra",
		},
		{
			name:           "composite_route_non_stream",
			publicModel:    "gpt-6.2-astra",
			upstreamModel:  "gpt-6.3-astra",
			stream:         false,
			routeRewritten: true,
			wantChain:      "gpt-6.2-astra\u2192gpt-6.3-astra",
		},
		{
			name:           "direct_passthrough_stream",
			publicModel:    "gpt-6.2-sol",
			upstreamModel:  "gpt-6.2-sol",
			stream:         true,
			routeRewritten: false,
			wantChain:      "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sse := strings.Join([]string{
				`event: response.completed`,
				fmt.Sprintf(`data: {"type":"response.completed","response":{"id":"resp_%s","model":"%s","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":4}}}`, tc.name, tc.upstreamModel),
				``,
				``,
			}, "\n")
			upstream := &compositePassthroughUpstreamStub{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_" + tc.name}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}}
			account := service.Account{
				ID:          77,
				Name:        "openai-oauth-pass",
				Platform:    service.PlatformOpenAI,
				Type:        service.AccountTypeOAuth,
				Status:      service.StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{
					"access_token":       "oauth-token",
					"chatgpt_account_id": "chatgpt-acc",
				},
				Extra: map[string]any{"openai_passthrough": true},
			}
			usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			gateway := service.NewOpenAIGatewayService(
				&openAIWSUsageHandlerAccountRepoStub{account: account}, usageRepo, nil, nil, nil, nil, nil, cfg,
				nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{},
				nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
				service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)

			groupID := int64(28)
			body := fmt.Sprintf(`{"model":"%s","stream":%t,"instructions":"test","input":[{"type":"text","text":"hi"}]}`, tc.upstreamModel, tc.stream)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(body)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "codex_cli_rs/0.177.3")
			if tc.routeRewritten {
				req = req.WithContext(service.WithCompositeRouteDecision(req.Context(), service.CompositeRouteDecision{
					Matched:        true,
					Source:         service.CompositeRouteSourceExplicit,
					PublicModel:    tc.publicModel,
					TargetPlatform: service.PlatformOpenAI,
					UpstreamModel:  tc.upstreamModel,
				}))
			}
			c.Request = req
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
				ID:      101,
				GroupID: &groupID,
				Group: &service.Group{
					ID:       groupID,
					Platform: service.PlatformComposite,
				},
				User: &service.User{ID: 202},
			})
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 202})

			h.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, usageRepo.created, 1)
			usageLog := <-usageRepo.created
			require.Equal(t, tc.publicModel, usageLog.RequestedModel)
			require.Equal(t, tc.upstreamModel, usageLog.Model)
			require.NotNil(t, usageLog.UpstreamModel)
			require.Equal(t, tc.upstreamModel, *usageLog.UpstreamModel)
			require.NotNil(t, usageLog.UpstreamResponseModel)
			require.Equal(t, tc.upstreamModel, *usageLog.UpstreamResponseModel)
			require.NotNil(t, usageLog.UpstreamModelMismatch)
			require.False(t, *usageLog.UpstreamModelMismatch)

			adminLog := dto.UsageLogFromServiceAdmin(usageLog)
			require.Equal(t, tc.publicModel, adminLog.Model)
			require.NotNil(t, adminLog.UpstreamModel)
			require.Equal(t, tc.upstreamModel, *adminLog.UpstreamModel)
			if tc.wantChain == "" {
				require.Nil(t, usageLog.ModelMappingChain)
				require.Nil(t, adminLog.ModelMappingChain)
			} else {
				require.NotNil(t, usageLog.ModelMappingChain)
				require.Equal(t, tc.wantChain, *usageLog.ModelMappingChain)
				require.NotNil(t, adminLog.ModelMappingChain)
				require.Equal(t, tc.wantChain, *adminLog.ModelMappingChain)
			}
		})
	}
}
