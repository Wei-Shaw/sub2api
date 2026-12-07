package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestParseGeminiNativeRouteRequest(t *testing.T) {
	req := ParseGeminiNativeRouteRequest([]byte(`{"contents":[],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"},"responseMimeType":"application/json","maxOutputTokens":512}}`), true)
	require.True(t, req.Stream)
	require.Equal(t, "high", req.Thinking)
	require.ElementsMatch(t, []string{RouteCapResponseSchema, RouteCapOutputLimits}, req.Needs)

	req = ParseGeminiNativeRouteRequest([]byte(`{"generation_config":{"thinking_config":{"thinking_budget":0},"response_schema":{"type":"OBJECT"}}}`), false)
	require.Equal(t, "off", req.Thinking)
	require.Equal(t, []string{RouteCapResponseSchema}, req.Needs)

	req = ParseGeminiNativeRouteRequest([]byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":24576},"temperature":0.2,"responseMimeType":"text/plain"}}`), true)
	require.Equal(t, "high", req.Thinking)
	require.Empty(t, req.Needs, "temperature / text mime alone do not require anything")

	req = ParseGeminiNativeRouteRequest([]byte(`{"contents":[]}`), true)
	require.Empty(t, req.Thinking)
	require.Empty(t, req.Needs)
	require.Equal(t, len(`{"contents":[]}`), req.BodyBytes)
}

func TestParseChatCompletionsRouteRequest(t *testing.T) {
	req := ParseChatCompletionsRouteRequest([]byte(`{"model":"gemini-4-neon","reasoning_effort":"Low","response_format":{"type":"json_schema"},"max_tokens":100}`), true)
	require.Equal(t, "low", req.Thinking)
	require.ElementsMatch(t, []string{RouteCapResponseSchema, RouteCapOutputLimits}, req.Needs)

	req = ParseChatCompletionsRouteRequest([]byte(`{"model":"gemini-4-neon","response_format":{"type":"text"},"temperature":1,"stop":null}`), false)
	require.Empty(t, req.Needs)
}

func TestAccountRouteMissingCapabilityAndPreferFitting(t *testing.T) {
	plain := &Account{ID: 1}
	listed := &Account{ID: 2, Extra: map[string]any{AccountRouteMissingCapsExtraKey: []any{"response_schema", " output_limits "}}}
	csv := &Account{ID: 3, Extra: map[string]any{AccountRouteMissingCapsExtraKey: "output_limits"}}
	require.False(t, plain.RouteMissingCapability(RouteCapResponseSchema))
	require.True(t, listed.RouteMissingCapability(RouteCapResponseSchema))
	require.True(t, listed.RouteMissingCapability(RouteCapOutputLimits))
	require.True(t, csv.RouteMissingCapability(RouteCapOutputLimits))
	require.False(t, csv.RouteMissingCapability(RouteCapResponseSchema))

	all := []*Account{plain, listed, csv}
	require.Equal(t, all, preferRouteFittingAccounts(context.Background(), all), "no request needs: keep everyone")

	ctx := WithGeminiRouteRequest(context.Background(), GeminiRouteRequest{Needs: []string{RouteCapResponseSchema}})
	require.Equal(t, []*Account{plain, csv}, preferRouteFittingAccounts(ctx, all))
	require.False(t, routeAccountFitsRequest(ctx, listed))

	// 没有号满足时不排除（宁可降级也不无号可用）。
	require.Equal(t, []*Account{listed}, preferRouteFittingAccounts(ctx, []*Account{listed}))
}

func TestParseRouteRequestGoogleSearch(t *testing.T) {
	for _, body := range []string{
		`{"contents":[],"tools":[{"google_search":{}}]}`,
		`{"contents":[],"tools":[{"functionDeclarations":[{"name":"f"}]},{"googleSearch":{}}]}`,
		`{"contents":[],"tools":[{"googleSearchRetrieval":{}}]}`,
	} {
		require.Equal(t, []string{RouteCapGoogleSearch}, ParseGeminiNativeRouteRequest([]byte(body), false).Needs, body)
	}
	require.Empty(t, ParseGeminiNativeRouteRequest([]byte(`{"tools":[{"functionDeclarations":[{"name":"google_search"}]}]}`), false).Needs,
		"a function that happens to be named google_search is not the built-in tool")
	require.Empty(t, ParseGeminiNativeRouteRequest([]byte(`{"tools":[{"codeExecution":{}}]}`), false).Needs)

	require.Equal(t, []string{RouteCapGoogleSearch},
		ParseChatCompletionsRouteRequest([]byte(`{"model":"gemini-3.8-flash","tools":[{"type":"function","function":{"name":"f"}},{"type":"Web_Search"}]}`), false).Needs)
	require.Empty(t, ParseChatCompletionsRouteRequest([]byte(`{"model":"gemini-3.8-flash","tools":[{"type":"function","function":{"name":"web_search"}}]}`), false).Needs,
		"a client-side function named web_search is not promoted to googleSearch")
}

func TestRouteMissingCapabilityScopedToModel(t *testing.T) {
	// 1138 这类混池：3.8 能搜、hydrogen 不能；1140：3.8 和 3.6 都不能。
	rootflow := &Account{ID: 1138, Extra: map[string]any{AccountRouteMissingCapsExtraKey: []any{"google_search@gemini-4-hydrogen"}}}
	swarm := &Account{ID: 1140, Extra: map[string]any{AccountRouteMissingCapsExtraKey: "google_search@gemini-3.8-flash, google_search@Gemini-3.6-Flash"}}
	hoyo := &Account{ID: 1149}
	everywhere := &Account{ID: 1141, Extra: map[string]any{AccountRouteMissingCapsExtraKey: []string{"google_search"}}}

	require.False(t, rootflow.RouteMissingCapabilityForModel(RouteCapGoogleSearch, "gemini-3.8-flash"))
	require.True(t, rootflow.RouteMissingCapabilityForModel(RouteCapGoogleSearch, "gemini-4-hydrogen"))
	require.True(t, rootflow.RouteMissingCapabilityForModel(RouteCapGoogleSearch, "models/GEMINI-4-HYDROGEN"))
	require.False(t, rootflow.RouteMissingCapability(RouteCapGoogleSearch), "a model-scoped entry is not an account-wide one")
	require.False(t, rootflow.RouteMissingCapabilityForModel(RouteCapResponseSchema, "gemini-4-hydrogen"))
	require.True(t, swarm.RouteMissingCapabilityForModel(RouteCapGoogleSearch, "gemini-3.6-flash"))
	require.True(t, everywhere.RouteMissingCapabilityForModel(RouteCapGoogleSearch, "anything"))
	require.True(t, everywhere.RouteMissingCapability(RouteCapGoogleSearch))

	// 声明写的是映射后的上游模型名时也认。
	mapped := &Account{ID: 1128, Platform: PlatformGemini,
		Credentials: map[string]any{"model_mapping": map[string]any{"gemini-3.1-pro-stable": "gemini-3.1-pro-preview"}},
		Extra:       map[string]any{AccountRouteMissingCapsExtraKey: []any{"google_search@gemini-3.1-pro-preview"}}}
	require.True(t, mapped.RouteMissingCapabilityForModel(RouteCapGoogleSearch, "gemini-3.1-pro-stable"))

	all := []*Account{rootflow, swarm, hoyo, everywhere}
	search38 := WithGeminiRouteRequest(context.Background(), GeminiRouteRequest{Model: "gemini-3.8-flash", Needs: []string{RouteCapGoogleSearch}})
	require.Equal(t, []*Account{rootflow, hoyo}, preferRouteFittingAccounts(search38, all))
	searchHydrogen := WithGeminiRouteRequest(context.Background(), GeminiRouteRequest{Model: "gemini-4-hydrogen", Needs: []string{RouteCapGoogleSearch}})
	require.Equal(t, []*Account{swarm, hoyo}, preferRouteFittingAccounts(searchHydrogen, all))
	plain38 := WithGeminiRouteRequest(context.Background(), GeminiRouteRequest{Model: "gemini-3.8-flash"})
	require.Equal(t, all, preferRouteFittingAccounts(plain38, all), "requests without search keep every account")
	// 都不满足时不排除。
	require.Equal(t, []*Account{swarm, everywhere}, preferRouteFittingAccounts(search38, []*Account{swarm, everywhere}))
}

func TestRouteABGroupOverridesAndSellPriceBasis(t *testing.T) {
	cfg, ok := parseOpenAIRouteABConfig(`{"groups":{"82":{"mode":"shadow","price_basis":"SELL","cost_ms_per_rate":10000,"max_priority":5,"error_penalty_ms":60000,"stall_min_ms":30000},"6":{"mode":"shadow","cost_ms_per_rate":-1}}}`)
	require.True(t, ok)

	gid := int64(82)
	g, ok := cfg.groupConfig(&gid)
	require.True(t, ok)
	eff := cfg.forGroup(g, 4.727)
	require.Equal(t, routePriceBasisSell, eff.priceBasis)
	require.Equal(t, 10000.0, eff.CostMsPerRate)
	require.Equal(t, 5, eff.MaxPriority)
	require.Equal(t, 60000.0, eff.ErrorPenaltyMs)
	require.Equal(t, 30000.0, eff.StallMinMs)

	gid6 := int64(6)
	g6, ok := cfg.groupConfig(&gid6)
	require.True(t, ok)
	eff6 := cfg.forGroup(g6, 0)
	require.Equal(t, routePriceBasisCost, eff6.priceBasis)
	require.Equal(t, cfg.CostMsPerRate, eff6.CostMsPerRate, "invalid override keeps the global value")
	require.Equal(t, cfg.MaxPriority, eff6.MaxPriority)

	cost, sell := 2.907, 4.727
	withSell := &Account{ID: 1, RateMultiplier: &cost, SellRateMultiplier: &sell}
	noSell := &Account{ID: 2, RateMultiplier: &cost}
	require.InDelta(t, 4.727, eff.priceRate(withSell), 1e-9)
	require.InDelta(t, 4.727, eff.priceRate(noSell), 1e-9, "no account sell price: falls back to the group rate")
	require.InDelta(t, 2.907, eff6.priceRate(withSell), 1e-9, "cost basis ignores sell price")
	require.InDelta(t, 2.907, cfg.forGroup(g, 0).priceRate(noSell), 1e-9, "sell basis without group rate falls back to cost")
}

func TestRouteEstimateUsesSellPriceUnderSellBasis(t *testing.T) {
	st := newOpenAIRouteStats()
	now := time.Now()
	shape := openAIRouteShape("gemini-4-neon", "-", "s")
	feedRouteSamples(st, 1132, "gemini-4-neon", shape, 20000, 20, now)
	feedRouteSamples(st, 1136, "gemini-4-neon", shape, 20000, 20, now)
	cost1132, sell1132 := 2.907, 4.727
	cost1136, sell1136 := 1.0, 2.0
	a := &Account{ID: 1132, RateMultiplier: &cost1132, SellRateMultiplier: &sell1132}
	b := &Account{ID: 1136, RateMultiplier: &cost1136, SellRateMultiplier: &sell1136}

	cfg, _ := parseOpenAIRouteABConfig(`{"groups":{"82":{"mode":"shadow","price_basis":"sell","cost_ms_per_rate":10000}}}`)
	gid := int64(82)
	g, _ := cfg.groupConfig(&gid)
	ests := st.estimateAll([]*Account{a, b}, "gemini-4-neon", shape, cfg.forGroup(g, 4.727), now)
	require.InDelta(t, 47270, ests[0].CostMs, 1)
	require.InDelta(t, 20000, ests[1].CostMs, 1)
	require.Less(t, ests[1].Score, ests[0].Score, "same speed: the cheaper sell price wins")
}

func TestGeminiPayloadHasAnswer(t *testing.T) {
	require.False(t, geminiPayloadHasAnswer([]byte(`{"candidates":[{"content":{"parts":[{"text":"thinking...","thought":true}]}}]}`)))
	require.False(t, geminiPayloadHasAnswer([]byte(`{"usageMetadata":{"promptTokenCount":3}}`)))
	require.True(t, geminiPayloadHasAnswer([]byte(`{"candidates":[{"content":{"parts":[{"text":"x","thought":true},{"text":"hi"}]}}]}`)))
	require.True(t, geminiPayloadHasAnswer([]byte(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f"}}]}}]}`)))
}

func TestGatewayRouteAttemptLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &GatewayService{}
	setOpenAIRouteABConfigForTest(t, `{"groups":{"82":{"mode":"shadow"}}}`)
	shape := openAIRouteShape("gemini-4-neon", "-", "s")
	newCtx := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon:streamGenerateContent", nil)
		return c
	}
	decision := func() *OpenAIRouteDecision {
		return &OpenAIRouteDecision{Arm: OpenAIRouteArmShadow, Layer: openAIRouteLayerLoad, model: "gemini-4-neon", shape: shape}
	}

	// 流式：thought 片段不算首字，第一个回答片段才算。
	c := newCtx()
	svc.StartRouteAttempt(c, &AccountSelectionResult{Account: &Account{ID: 1136}, RouteDecision: decision()}, true)
	tk := openAIRouteTicketFromGin(c)
	require.NotNil(t, tk)
	markGeminiRouteFirstTokenIfAnswer(c, []byte(`{"candidates":[{"content":{"parts":[{"text":"hmm","thought":true}]}}]}`))
	require.True(t, tk.wantsFirstToken())
	markGeminiRouteFirstTokenIfAnswer(c, []byte(`{"candidates":[{"content":{"parts":[{"text":"answer"}]}}]}`))
	require.False(t, tk.wantsFirstToken())
	svc.FinishRouteAttempt(c, true, true)
	require.NotEmpty(t, RouteDecisionJSON(c))

	st := svc.routeStats()
	st.mu.Lock()
	_, hasCell := st.cells["gemini-4-neon"][openAIRouteCellKey{accountID: 1136, shape: shape}]
	st.mu.Unlock()
	require.True(t, hasCell)

	// 非流式成功：整条响应耗时记作本档首字样本；失败不记首字。
	c = newCtx()
	nsShape := shape + routeShapeNonStreamSuffix
	d := decision()
	d.shape = nsShape
	svc.StartRouteAttempt(c, &AccountSelectionResult{Account: &Account{ID: 1132}, RouteDecision: d}, false)
	svc.FinishRouteAttempt(c, false, true)
	c2 := newCtx()
	d2 := decision()
	d2.shape = nsShape
	svc.StartRouteAttempt(c2, &AccountSelectionResult{Account: &Account{ID: 1137}, RouteDecision: d2}, false)
	svc.FinishRouteAttempt(c2, false, false)
	st.mu.Lock()
	_, okSuccess := st.cells["gemini-4-neon"][openAIRouteCellKey{accountID: 1132, shape: nsShape}]
	_, okFailed := st.cells["gemini-4-neon"][openAIRouteCellKey{accountID: 1137, shape: nsShape}]
	errMean, _ := st.errs[1137].value(time.Now(), 180)
	st.mu.Unlock()
	require.True(t, okSuccess)
	require.False(t, okFailed)
	require.Equal(t, 1.0, errMean)

	// 不在实验里（没有决策）时什么都不登记。
	c3 := newCtx()
	svc.StartRouteAttempt(c3, &AccountSelectionResult{Account: &Account{ID: 1}}, true)
	require.Nil(t, openAIRouteTicketFromGin(c3))
	svc.FinishRouteAttempt(c3, true, true)
	require.Nil(t, RouteDecisionJSON(c3))
}

// 上游内容拦截是请求层结论：不计入号的错误率，也不当首字样本；别的错误照旧记失败。
func TestGatewayRouteAttemptContentBlockedNotCountedAsAccountError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &GatewayService{}
	setOpenAIRouteABConfigForTest(t, `{"groups":{"82":{"mode":"shadow"}}}`)
	shape := openAIRouteShape("gemini-3-pro-image", "-", "s") + routeShapeNonStreamSuffix
	attempt := func(accountID int64, err error) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		svc.StartRouteAttempt(c, &AccountSelectionResult{Account: &Account{ID: accountID}, RouteDecision: &OpenAIRouteDecision{
			Arm: OpenAIRouteArmShadow, Layer: openAIRouteLayerLoad, model: "gemini-3-pro-image", shape: shape,
		}}, false)
		svc.FinishRouteAttemptWithError(c, false, err)
	}
	attempt(1169, &UpstreamContentBlockedError{UpstreamStatusCode: 451, Message: "[CONTENT ERROR] image or prompt unsafe"})
	attempt(1170, errors.New("upstream error: 502"))

	st := svc.routeStats()
	st.mu.Lock()
	defer st.mu.Unlock()
	blockedErr, _ := st.errs[1169].value(time.Now(), 180)
	otherErr, _ := st.errs[1170].value(time.Now(), 180)
	_, blockedSample := st.cells["gemini-3-pro-image"][openAIRouteCellKey{accountID: 1169, shape: shape}]
	require.Equal(t, 0.0, blockedErr)
	require.Equal(t, 1.0, otherErr)
	require.False(t, blockedSample, "content block is not a first-token sample")
	require.Empty(t, st.inflight[1169], "ticket is released")
}

func TestParseRouteRequestForcedToolCall(t *testing.T) {
	for _, body := range []string{
		`{"contents":[],"toolConfig":{"functionCallingConfig":{"mode":"ANY"}}}`,
		`{"contents":[],"toolConfig":{"functionCallingConfig":{"mode":"any","allowedFunctionNames":["record_dump"]}}}`,
		`{"contents":[],"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}}}`,
		`{"contents":[],"tool_config":{"function_calling_config":{"mode":"ANY"}}}`,
		`{"contents":[],"toolConfig":{"functionCallingConfig":{"allowedFunctionNames":["record_dump"]}}}`,
	} {
		require.Equal(t, []string{RouteCapForcedToolCall}, ParseGeminiNativeRouteRequest([]byte(body), false).Needs, body)
	}
	for _, body := range []string{
		`{"contents":[],"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}}}`,
		`{"contents":[],"toolConfig":{"functionCallingConfig":{"mode":"NONE","allowedFunctionNames":["x"]}}}`,
		`{"contents":[],"toolConfig":{"functionCallingConfig":{}}}`,
		`{"contents":[],"toolConfig":{"retrievalConfig":{}}}`,
		`{"contents":[],"tools":[{"functionDeclarations":[{"name":"f"}]}]}`,
	} {
		require.Empty(t, ParseGeminiNativeRouteRequest([]byte(body), false).Needs, body)
	}

	for _, body := range []string{
		`{"model":"gemini-4-neon","tool_choice":"required"}`,
		`{"model":"gemini-4-neon","tool_choice":{"type":"function","function":{"name":"record_dump"}}}`,
	} {
		require.Equal(t, []string{RouteCapForcedToolCall}, ParseChatCompletionsRouteRequest([]byte(body), true).Needs, body)
	}
	for _, body := range []string{
		`{"model":"gemini-4-neon","tool_choice":"auto"}`,
		`{"model":"gemini-4-neon","tool_choice":"none"}`,
		`{"model":"gemini-4-neon","tool_choice":null}`,
		`{"model":"gemini-4-neon"}`,
	} {
		require.Empty(t, ParseChatCompletionsRouteRequest([]byte(body), true).Needs, body)
	}

	for _, body := range []string{
		`{"model":"gemini-4-hydrogen","tool_choice":"required"}`,
		`{"model":"gemini-4-hydrogen","tool_choice":{"type":"function","name":"submit_story_output"}}`,
		`{"model":"gemini-4-hydrogen","tool_choice":{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"f"}]}}`,
	} {
		require.Equal(t, []string{RouteCapForcedToolCall}, ParseResponsesRouteRequest([]byte(body), false).Needs, body)
	}
	for _, body := range []string{
		`{"model":"gemini-4-hydrogen","tool_choice":"auto"}`,
		`{"model":"gemini-4-hydrogen","tool_choice":{"type":"allowed_tools","mode":"auto","tools":[]}}`,
		`{"model":"gemini-4-hydrogen","tool_choice":{"type":"web_search"}}`,
	} {
		require.Empty(t, ParseResponsesRouteRequest([]byte(body), false).Needs, body)
	}
}

func TestForcedToolCallPrefersCapableAccounts(t *testing.T) {
	hoyo := &Account{ID: 1142, Extra: map[string]any{AccountRouteMissingCapsExtraKey: []any{RouteCapForcedToolCall}}}
	vertex := &Account{ID: 1164}
	req := ParseGeminiNativeRouteRequest([]byte(`{"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}}}`), false)
	ctx := WithGeminiRouteRequest(context.Background(), req)
	require.Equal(t, []*Account{vertex}, preferRouteFittingAccounts(ctx, []*Account{hoyo, vertex}))
	// 组里只有 hoyo 时照旧发给它（它回 400 原文给客户），不至于无号可用。
	require.Equal(t, []*Account{hoyo}, preferRouteFittingAccounts(ctx, []*Account{hoyo}))
	// 不强制调工具的请求照常可以走 hoyo。
	plainCtx := WithGeminiRouteRequest(context.Background(), ParseGeminiNativeRouteRequest([]byte(`{"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}}}`), false))
	require.Equal(t, []*Account{hoyo, vertex}, preferRouteFittingAccounts(plainCtx, []*Account{hoyo, vertex}))
}
