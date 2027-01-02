//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCalculateOpenAIRecordUsageCost_ZeroImageBilling(t *testing.T) {
	for _, source := range []string{PricingSourceChannel, PricingSourceGroup} {
		for _, testCase := range []struct {
			name       string
			mode       BillingMode
			model      string
			imageCount int
			searches   int
			tokens     UsageTokens
			wantTotal  float64
			wantActual float64
		}{
			{name: "text_only", mode: BillingModeImage, tokens: UsageTokens{InputTokens: 1000, OutputTokens: 500}},
			{name: "tool_only", mode: BillingModeImage, tokens: UsageTokens{InputTokens: 200, OutputTokens: 100}},
			{name: "no_token_usage", mode: BillingModeImage},
			{name: "search_only", mode: BillingModeImage, searches: 100, wantTotal: 1, wantActual: 2},
			{name: "text_with_search", mode: BillingModeImage, searches: 100,
				tokens: UsageTokens{InputTokens: 1000, OutputTokens: 500}, wantTotal: 1, wantActual: 2},
			{name: "one_image", mode: BillingModeImage, imageCount: 1, wantTotal: 3, wantActual: 3},
			{name: "multiple_images", mode: BillingModeImage, imageCount: 2, wantTotal: 6, wantActual: 6},
			{name: "non_image_per_request", mode: BillingModePerRequest, model: "text-per-request",
				tokens: UsageTokens{InputTokens: 1000, OutputTokens: 500}, wantTotal: 3, wantActual: 3.9},
			{name: "per_request_with_search", mode: BillingModePerRequest, model: "text-per-request", searches: 100,
				wantTotal: 4, wantActual: 5.9},
			{name: "normal_tokens", mode: BillingModeToken, model: "text-token",
				tokens: UsageTokens{InputTokens: 1000, OutputTokens: 500}, wantTotal: 0.0105, wantActual: 0.01365},
			{name: "image_alias_tokens", mode: BillingModeToken,
				tokens: UsageTokens{InputTokens: 1000, OutputTokens: 500}, wantTotal: 0.0105, wantActual: 0.01365},
			{name: "token_priced_image_output", mode: BillingModeToken, imageCount: 1,
				tokens: UsageTokens{InputTokens: 1000, OutputTokens: 500}, wantTotal: 0.0105, wantActual: 0.01365},
			{name: "tokens_with_search", mode: BillingModeToken, model: "text-token", searches: 100,
				tokens: UsageTokens{InputTokens: 1000, OutputTokens: 500}, wantTotal: 1.0105, wantActual: 2.01365},
		} {
			t.Run(source+"/"+testCase.name, func(t *testing.T) {
				groupID := int64(8949)
				model := testCase.model
				if model == "" {
					model = "gpt-image-2.5-sunburst"
				}
				resolver := newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 3)
				pricing := ChannelModelPricing{
					Models: []string{model}, BillingMode: testCase.mode,
					PerRequestPrice: f64p(3), InputPrice: f64p(3e-6), OutputPrice: f64p(15e-6),
				}
				cache, ok := resolver.channelService.cache.Load().(*channelCache)
				require.True(t, ok)
				cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: model}] = &pricing
				group := &Group{
					ID: groupID, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
					RateMultiplier: 1.3, ImageRateIndependent: true, ImageRateMultiplier: 1,
					SearchPricePer1k: f64p(10),
				}
				if source == PricingSourceGroup {
					group.ModelPricing = []ChannelModelPricing{pricing}
				}
				apiKey := &APIKey{ID: 1, GroupID: &groupID, Group: group}
				svc := &OpenAIGatewayService{billingService: resolver.billingService, resolver: resolver}
				result := &OpenAIForwardResult{
					Model: model, UpstreamModel: "gpt-5.6-luna", ImageCount: testCase.imageCount,
					SearchCount: testCase.searches,
				}
				if testCase.imageCount > 0 {
					result.ImageSize = "4K"
				}
				cost, err := svc.calculateOpenAIRecordUsageCost(context.Background(), result, apiKey,
					[]string{model}, 1.3, 1, 1, 2, testCase.tokens, "", boolPtr(false), false, time.Time{})
				require.NoError(t, err)
				require.NotNil(t, cost)
				require.Equal(t, string(testCase.mode), cost.BillingMode)
				require.InDelta(t, testCase.wantTotal, cost.TotalCost, 1e-12)
				require.InDelta(t, testCase.wantActual, cost.ActualCost, 1e-12)
			})
		}
	}
}

// DeepSeek 独立工具回执带 DeepseekToolsBilling 标志：即使候选模型配置了
// 按次定价，也只结算搜索费，不叠加按次费。
func TestCalculateOpenAIRecordUsageCost_DeepseekToolsSearchOnlyBillsSearch(t *testing.T) {
	groupID := int64(8950)
	model := "text-per-request"
	resolver := newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 3)
	pricing := ChannelModelPricing{
		Models: []string{model}, BillingMode: BillingModePerRequest,
		PerRequestPrice: f64p(3), InputPrice: f64p(3e-6), OutputPrice: f64p(15e-6),
	}
	cache := resolver.channelService.cache.Load().(*channelCache)
	cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: model}] = &pricing
	group := &Group{
		ID: groupID, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		RateMultiplier: 1.3, ImageRateIndependent: true, ImageRateMultiplier: 1,
		SearchPricePer1k: f64p(10),
	}
	apiKey := &APIKey{ID: 1, GroupID: &groupID, Group: group}
	svc := &OpenAIGatewayService{billingService: resolver.billingService, resolver: resolver}
	result := &OpenAIForwardResult{Model: "deepseek-tools-search", SearchCount: 100, DeepseekToolsBilling: true}
	cost, err := svc.calculateOpenAIRecordUsageCost(context.Background(), result, apiKey,
		[]string{model}, 1.3, 1, 1, 2, UsageTokens{}, "", boolPtr(false), false, time.Time{})
	require.NoError(t, err)
	require.NotNil(t, cost)
	require.Equal(t, string(BillingModePerRequest), cost.BillingMode)
	require.InDelta(t, 1, cost.TotalCost, 1e-12)
	require.InDelta(t, 2, cost.ActualCost, 1e-12)
}

func TestCalculateCostUnified_UnknownRequestCountStillBillsOne(t *testing.T) {
	for _, mode := range []BillingMode{BillingModeImage, BillingModePerRequest} {
		t.Run(string(mode), func(t *testing.T) {
			resolver := NewModelPricingResolver(nil, newTestBillingService())
			cost, err := resolver.billingService.CalculateCostUnified(CostInput{
				Ctx: context.Background(), Resolver: resolver, RateMultiplier: 1.3,
				Resolved: &ResolvedPricing{Mode: mode, DefaultPerRequestPrice: 3},
			})
			require.NoError(t, err)
			require.InDelta(t, 3, cost.TotalCost, 1e-12)
			require.InDelta(t, 3.9, cost.ActualCost, 1e-12)
		})
	}
}

func TestOpenAIGatewayServiceRecordUsage_ZeroImageSubscriptionBilling(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		imageCount int
		wantCost   float64
	}{
		{name: "zero_images"},
		{name: "one_image", imageCount: 1, wantCost: 3},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			groupID := int64(8949)
			model := "gpt-image-2.5-sunburst"
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			billingRepo := &openAIRecordUsageBillingRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			svc.resolver = newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 3)
			svc.usageBillingRepo = billingRepo
			result := &OpenAIForwardResult{
				RequestID: testCase.name, Model: model, UpstreamModel: "gpt-5.6-luna",
				ImageCount: testCase.imageCount, Stream: true, Duration: time.Second,
				Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
			}
			if testCase.imageCount > 0 {
				result.ImageSize = "4K"
			}
			err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
				Result: result, OriginalModel: model, BillingModelSource: BillingModelSourceRequested,
				InboundEndpoint: "/v1/responses", UpstreamEndpoint: "/v1/responses",
				APIKey: &APIKey{ID: 100, GroupID: &groupID, Group: &Group{
					ID: groupID, Hydrated: true, SubscriptionType: SubscriptionTypeSubscription,
					RateMultiplier: 1.3, ImageRateIndependent: true, ImageRateMultiplier: 1,
					ImagePrice1K: f64p(1), ImagePrice2K: f64p(2), ImagePrice4K: f64p(3),
				}},
				User: &User{ID: 200}, Account: &Account{ID: 300, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
				Subscription: &UserSubscription{ID: 99},
			})
			require.NoError(t, err)
			require.NotNil(t, usageRepo.lastLog)
			require.Equal(t, testCase.imageCount, usageRepo.lastLog.ImageCount)
			require.Equal(t, string(BillingModeImage), *usageRepo.lastLog.BillingMode)
			require.Equal(t, BillingTypeSubscription, usageRepo.lastLog.BillingType)
			require.InDelta(t, testCase.wantCost, usageRepo.lastLog.TotalCost, 1e-12)
			require.InDelta(t, testCase.wantCost, usageRepo.lastLog.ActualCost, 1e-12)
			require.NotNil(t, billingRepo.lastCmd)
			require.InDelta(t, testCase.wantCost, billingRepo.lastCmd.SubscriptionCost, 1e-12)
			require.Zero(t, billingRepo.lastCmd.BalanceCost)
		})
	}
}

func TestCalculateOpenAIRecordUsageCost_ZeroImageGuardsAgainstUnmeasuredAndImageTokens(t *testing.T) {
	groupID := int64(8950)
	model := "gpt-image-2.5-sunburst"
	resolver := newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 3)
	pricing := ChannelModelPricing{
		Models: []string{model}, BillingMode: BillingModeImage,
		PerRequestPrice: f64p(3), InputPrice: f64p(3e-6), OutputPrice: f64p(15e-6),
	}
	cache, ok := resolver.channelService.cache.Load().(*channelCache)
	require.True(t, ok)
	cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: model}] = &pricing
	group := &Group{
		ID: groupID, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		RateMultiplier: 1.3, ImageRateIndependent: true, ImageRateMultiplier: 1,
	}
	apiKey := &APIKey{ID: 1, GroupID: &groupID, Group: group}
	svc := &OpenAIGatewayService{billingService: resolver.billingService, resolver: resolver}

	t.Run("unmeasured_raw_chat_path_still_bills_one_image", func(t *testing.T) {
		result := &OpenAIForwardResult{
			Model:                model,
			ImageCount:           0,
			ImageCountUnmeasured: true,
		}
		cost, err := svc.calculateOpenAIRecordUsageCost(context.Background(), result, apiKey,
			[]string{model}, 1.3, 1, 1, 1, UsageTokens{InputTokens: 100, OutputTokens: 50}, "", boolPtr(false), false, time.Time{})
		require.NoError(t, err)
		require.Equal(t, string(BillingModeImage), cost.BillingMode)
		require.InDelta(t, 3, cost.TotalCost, 1e-12)
		require.InDelta(t, 3.9, cost.ActualCost, 1e-12)
	})

	t.Run("nonzero_image_output_tokens_never_waives_image_charge", func(t *testing.T) {
		result := &OpenAIForwardResult{
			Model:      model,
			ImageCount: 0,
		}
		cost, err := svc.calculateOpenAIRecordUsageCost(context.Background(), result, apiKey,
			[]string{model}, 1.3, 1, 1, 1, UsageTokens{InputTokens: 100, ImageOutputTokens: 256}, "", boolPtr(false), false, time.Time{})
		require.NoError(t, err)
		require.Equal(t, string(BillingModeImage), cost.BillingMode)
		require.InDelta(t, 3, cost.TotalCost, 1e-12)
		require.InDelta(t, 3.9, cost.ActualCost, 1e-12)
	})
}

func TestOpenAIWSPassthroughImageTracker_PerTurnAndTotalAccounting(t *testing.T) {
	tracker := newOpenAIWSPassthroughImageTracker()

	// Turn 1: 2 images (one with partial_images config echoed, one deduplicated across done+completed).
	tracker.Observe(coderws.MessageText, []byte(`{"type":"response.output_item.done","item":{"id":"img_a","type":"image_generation_call","status":"completed","partial_images":1,"size":"1024x1024","result":"AAA"}}`))
	tracker.Observe(coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_1","output":[{"id":"img_a","type":"image_generation_call","status":"completed","size":"1024x1024","result":"AAA"},{"id":"img_b","type":"image_generation_call","status":"completed","size":"1536x1024","result":"BBB"}]}}`))
	c1, s1 := tracker.CompleteTurn()
	require.Equal(t, 2, c1)
	require.Equal(t, []string{"1024x1024", "1536x1024"}, s1)

	// Turn 2: text-only turn must report 0 images without bleeding Turn 1 counts.
	tracker.Observe(coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_2","output":[{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"hello"}]}]}}`))
	c2, s2 := tracker.CompleteTurn()
	require.Equal(t, 0, c2)
	require.Empty(t, s2)

	// Unfinished turn 3 emits one completed image item before disconnect.
	tracker.Observe(coderws.MessageText, []byte(`{"type":"response.output_item.done","item":{"id":"img_c","type":"image_generation_call","status":"completed","size":"1024x1024","result":"CCC"}}`))
	totalCount, totalSizes := tracker.Finish()
	require.Equal(t, 3, totalCount)
	require.Equal(t, []string{"1024x1024", "1536x1024", "1024x1024"}, totalSizes)
}

func TestOpenAICompatResponsesPaths_CountImageGenerationOutputs(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_img","model":"gpt-image-2.5-sunburst","status":"in_progress"}}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"img_1","type":"image_generation_call","status":"completed","size":"1024x1024","result":"iVBORw0KGgo="}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_img","model":"gpt-image-2.5-sunburst","status":"completed","output":[{"id":"img_1","type":"image_generation_call","status":"completed","size":"1024x1024","result":"iVBORw0KGgo="}],"usage":{"input_tokens":20,"output_tokens":10}}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	svc := &OpenAIGatewayService{}
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	newResp := func() *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"req_img"}},
			Body:       io.NopCloser(strings.NewReader(sse)),
		}
	}

	t.Run("chat_buffered", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		res, err := svc.handleChatBufferedStreamingResponse(newResp(), c, account, "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", time.Now())
		require.NoError(t, err)
		require.Equal(t, 1, res.ImageCount)
		require.Equal(t, []string{"1024x1024"}, res.ImageOutputSizes)
	})

	t.Run("chat_streaming", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		res, err := svc.handleChatStreamingResponse(newResp(), c, account, "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", time.Now(), 64)
		require.NoError(t, err)
		require.Equal(t, 1, res.ImageCount)
		require.Equal(t, []string{"1024x1024"}, res.ImageOutputSizes)
	})

	t.Run("messages_buffered", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		res, err := svc.handleAnthropicBufferedStreamingResponse(newResp(), c, account, "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", time.Now())
		require.NoError(t, err)
		require.Equal(t, 1, res.ImageCount)
		require.Equal(t, []string{"1024x1024"}, res.ImageOutputSizes)
	})

	t.Run("messages_streaming", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		res, err := svc.handleAnthropicStreamingResponse(newResp(), c, account, "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", time.Now())
		require.NoError(t, err)
		require.Equal(t, 1, res.ImageCount)
		require.Equal(t, []string{"1024x1024"}, res.ImageOutputSizes)
	})

	t.Run("messages_chat_fallback_marks_image_count_unmeasured", func(t *testing.T) {
		cBuf, _ := gin.CreateTestContext(httptest.NewRecorder())
		cBuf.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		ccJSON := `{"id":"chatcmpl_1","object":"chat.completion","model":"gpt-image-2.5-sunburst","choices":[{"index":0,"message":{"role":"assistant","content":"![image](data:image/png;base64,iVBORw0KGgo=)"},"finish_reason":"stop"}],"usage":{"prompt_tokens":15,"completion_tokens":25,"total_tokens":40}}`
		respBuf := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req_cc_buf"}},
			Body:       io.NopCloser(strings.NewReader(ccJSON)),
		}
		resBuf, err := svc.bufferChatCompletionsAsAnthropic(cBuf, respBuf, account, "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", nil, nil, time.Now())
		require.NoError(t, err)
		require.True(t, resBuf.ImageCountUnmeasured)

		cStream, _ := gin.CreateTestContext(httptest.NewRecorder())
		cStream.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		ccSSE := "data: {\"id\":\"chatcmpl_2\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-image-2.5-sunburst\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"done\"},\"finish_reason\":null}]}\n\n" +
			"data: {\"id\":\"chatcmpl_2\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-image-2.5-sunburst\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n" +
			"data: [DONE]\n\n"
		respStream := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"req_cc_stream"}},
			Body:       io.NopCloser(strings.NewReader(ccSSE)),
		}
		resStream, err := svc.streamChatCompletionsAsAnthropic(cStream, respStream, account, "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", "gpt-image-2.5-sunburst", nil, nil, time.Now())
		require.NoError(t, err)
		require.True(t, resStream.ImageCountUnmeasured)
	})
}
