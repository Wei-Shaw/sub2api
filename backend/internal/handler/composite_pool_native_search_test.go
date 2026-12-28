//go:build unit

package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCompositePoolDelegatedNativeSearchSettlement(t *testing.T) {
	for _, endpoint := range []string{"responses", "messages", "chat/completions"} {
		for _, stream := range []bool{false, true} {
			upstreamFormats := []string{"sse"}
			if endpoint == "responses" && !stream {
				upstreamFormats = []string{"json", "sse"}
			}
			for _, upstreamFormat := range upstreamFormats {
				for _, passthrough := range []bool{false, true} {
					for _, outcome := range []string{"completed", "retry_then_completed", "failed", "cyber"} {
						t.Run(fmt.Sprintf("%s/stream=%v/upstream=%s/passthrough=%v/%s", endpoint, stream, upstreamFormat, passthrough, outcome), func(t *testing.T) {
							account := poolOpenAIAccount(41901, 41011, 0)
							account.Extra = map[string]any{"openai_passthrough": passthrough}
							accountRate := 3.0
							account.RateMultiplier = &accountRate
							fallbackAccount := poolOpenAIAccount(41902, 41011, 1)
							fallbackAccount.Extra = map[string]any{"openai_passthrough": passthrough}
							fallbackAccount.RateMultiplier = &accountRate
							requestedModel := "my-model"
							if endpoint == "responses" && passthrough {
								requestedModel = "gpt-5.4"
								for _, candidate := range []*service.Account{account, fallbackAccount} {
									candidate.Credentials["model_mapping"].(map[string]any)[requestedModel] = "gpt-5.4-mapped"
								}
							}
							h := newCompositePoolMessagesHarness(t, []*service.Account{account, fallbackAccount})
							h.group.AllowMessagesDispatch = true
							searchPrice := .025
							h.group.WebSearchPricePerCall = &searchPrice
							h.group.RateMultiplier = 2
							h.openAIUpstream.respond = func(call compositePoolUpstreamCall, attempt int) *http.Response {
								require.Equal(t, "gpt-5.4", gjson.GetBytes(call.Body, "model").String())
								if outcome == "retry_then_completed" && attempt == 0 {
									return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerFailed)))
								}
								status, failure := "completed", ""
								if outcome == "failed" || outcome == "cyber" {
									status = "failed"
									code := "server_error"
									if outcome == "cyber" {
										code = "cyber_policy"
									}
									failure = fmt.Sprintf(`,"error":{"code":%q,"message":"upstream rejected"}`, code)
								}
								terminal := fmt.Sprintf(`{"type":"response.%s","response":{"id":"resp_pool_search","object":"response","model":"gpt-5.4","status":%q,"output":[{"type":"web_search_call","id":"ws_pool","status":"completed"}],"usage":{"input_tokens":0,"output_tokens":0}%s}}`, status, status, failure)
								if upstreamFormat == "json" {
									return &http.Response{
										StatusCode: http.StatusOK,
										Header:     http.Header{"Content-Type": []string{"application/json"}},
										Body:       io.NopCloser(strings.NewReader(gjson.Get(terminal, "response").Raw)),
									}
								}
								wire := strings.ReplaceAll(preContentHandlerCreated, "resp_pc", "resp_pool_search") +
									`data: {"type":"response.web_search_call.completed","item_id":"ws_pool","output_index":0}` + "\n\n" +
									`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"ws_pool","type":"web_search_call","status":"completed"}}` + "\n\n" +
									"data: " + terminal + "\n\n"
								return preContentSSEResponse(io.NopCloser(strings.NewReader(wire)))
							}
							body := fmt.Sprintf(`{"model":%q,"stream":%v,"max_tokens":64,"messages":[{"role":"user","content":"search"}]}`, requestedModel, stream)
							if endpoint == "responses" {
								body = fmt.Sprintf(`{"model":%q,"stream":%v,"input":"search"}`, requestedModel, stream)
							}
							c, rec := h.newRequest(t, "/v1/"+endpoint, body, service.PlatformAnthropic, service.PlatformOpenAI)
							switch endpoint {
							case "responses":
								h.handler.Responses(c)
							case "messages":
								h.handler.Messages(c)
							default:
								h.handler.ChatCompletions(c)
							}
							if outcome == "failed" || outcome == "cyber" {
								require.Contains(t, rec.Body.String(), "error")
							} else {
								require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
							}
							calls := h.openAIUpstream.snapshot()
							if outcome == "retry_then_completed" {
								require.Len(t, calls, 2, rec.Body.String())
								require.NotEqual(t, calls[0].AccountID, calls[1].AccountID)
							} else {
								require.Len(t, calls, 1, rec.Body.String())
							}
							require.Empty(t, h.gwUpstream.snapshot())
							require.Eventually(t, func() bool { return len(h.usageRepo.snapshot()) > 0 }, time.Second, time.Millisecond)
							logs := h.usageRepo.snapshot()
							require.Len(t, logs, 1)
							require.Equal(t, calls[len(calls)-1].AccountID, logs[0].AccountID)
							require.Equal(t, requestedModel, logs[0].Model)
							require.NotNil(t, logs[0].UpstreamModel)
							require.Equal(t, "gpt-5.4", *logs[0].UpstreamModel)
							require.Zero(t, logs[0].InputTokens)
							require.Zero(t, logs[0].OutputTokens)
							require.Zero(t, logs[0].CacheReadTokens)
							require.Zero(t, logs[0].CacheCreationTokens)
							require.InDelta(t, searchPrice, logs[0].TotalCost, 1e-12)
							require.InDelta(t, searchPrice*2, logs[0].ActualCost, 1e-12)
							require.NotNil(t, logs[0].AccountRateMultiplier)
							require.Equal(t, accountRate, *logs[0].AccountRateMultiplier)
							if outcome == "cyber" {
								require.NotNil(t, service.GetOpsCyberPolicy(c))
								require.True(t, c.GetBool(cyberPolicyRecordedKey))
								require.Equal(t, service.RequestTypeCyberBlocked, logs[0].RequestType)
							} else {
								require.NotEqual(t, service.RequestTypeCyberBlocked, logs[0].RequestType)
							}
							require.Never(t, func() bool { return len(h.usageRepo.snapshot()) != 1 }, 20*time.Millisecond, time.Millisecond)
						})
					}
				}
			}
		}
	}
}

func TestCompositePoolDelegatedNativeSearchOverflowBoundary(t *testing.T) {
	for _, count := range []int{0, 1} {
		t.Run(fmt.Sprintf("calls=%d", count), func(t *testing.T) {
			account := poolOpenAIAccount(41903, 41011, 0)
			h := newCompositePoolMessagesHarness(t, []*service.Account{account})
			pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
				WorkerCount: 1, QueueSize: 1, TaskTimeout: time.Second, OverflowPolicy: "drop",
			})
			t.Cleanup(pool.Stop)
			h.handler.usageRecordWorkerPool = pool
			started, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {
				close(started)
				<-release
			}))
			<-started
			require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {}))
			c, _ := h.newRequest(t, "/v1/responses", poolResponsesBody(), service.PlatformAnthropic, service.PlatformOpenAI)
			h.handler.submitDelegatedOpenAIUsage(c, delegatedOpenAIUsage{
				Result:  &service.OpenAIForwardResult{Model: "gpt-5.4", NativeWebSearchCalls: count},
				APIKey:  &service.APIKey{ID: 41012, User: &service.User{ID: 41013}, Group: h.group, GroupID: &h.group.ID},
				Account: account, QuotaPlatform: service.PlatformOpenAI,
			})
			require.Len(t, h.usageRepo.snapshot(), count)
			require.EqualValues(t, 1, pool.Stats().DroppedQueueFull)
		})
	}
}

func TestCompositePoolDelegatedNativeSearchCyberFallbackBilling(t *testing.T) {
	for _, endpoint := range []string{"responses", "messages", "chat/completions"} {
		t.Run(endpoint, func(t *testing.T) {
			account := poolOpenAIAccount(41904, 41011, 0)
			h := newCompositePoolMessagesHarness(t, []*service.Account{account})
			searchPrice := .025
			h.group.WebSearchPricePerCall = &searchPrice
			h.group.RateMultiplier = 2
			apiKey := &service.APIKey{
				ID: 41012, User: &service.User{ID: 41013}, Group: h.group, GroupID: &h.group.ID,
			}
			fallbackGroupID := int64(41021)
			schedAPIKey := &service.APIKey{GroupID: &fallbackGroupID}
			billingMapping := service.ChannelMappingResult{
				ChannelID: 991, Mapped: true, MappedModel: "gpt-5.4",
				BillingModelSource: service.BillingModelSourceRequested,
			}
			attemptMapping := service.ChannelMappingResult{
				ChannelID: 992, Mapped: true, MappedModel: "gpt-5.4-mini",
				BillingModelSource: service.BillingModelSourceUpstream,
			}
			mapping := resolveBillingChannelMappingForAttempt(apiKey, schedAPIKey, billingMapping, attemptMapping)
			require.Equal(t, billingMapping, mapping)
			body := []byte(poolResponsesBody())
			c, _ := h.newRequest(t, "/v1/"+endpoint, string(body), service.PlatformOpenAI)
			service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{Message: "blocked", UpstreamStatus: http.StatusOK})
			result := &service.OpenAIForwardResult{Model: "gpt-5.4", NativeWebSearchCalls: 1}
			fields := clientRequestedUsageFields(c, mapping, result.Model, "")
			h.handler.recordDelegatedCyberPolicyIfMarked(c, apiKey, account, nil, result.Model, true, nil, body, fields, result)
			h.handler.submitDelegatedOpenAIUsage(c, delegatedOpenAIUsage{
				Result: result, ForwardErrored: true, APIKey: apiKey, Account: account,
				QuotaPlatform: service.PlatformOpenAI, ChannelUsageFields: fields,
			})
			h.handler.recordDelegatedCyberPolicyIfMarked(c, apiKey, account, nil, result.Model, true, nil, body, fields, result)
			require.Eventually(t, func() bool { return len(h.usageRepo.snapshot()) > 0 }, time.Second, time.Millisecond)
			logs := h.usageRepo.snapshot()
			require.Len(t, logs, 1)
			require.NotNil(t, logs[0].ChannelID)
			require.EqualValues(t, billingMapping.ChannelID, *logs[0].ChannelID)
			require.Equal(t, result.Model, logs[0].Model)
			require.Equal(t, service.RequestTypeCyberBlocked, logs[0].RequestType)
			require.Zero(t, logs[0].InputTokens)
			require.Zero(t, logs[0].OutputTokens)
			require.InDelta(t, searchPrice, logs[0].TotalCost, 1e-12)
			require.InDelta(t, searchPrice*2, logs[0].ActualCost, 1e-12)
			require.Never(t, func() bool { return len(h.usageRepo.snapshot()) != 1 }, 20*time.Millisecond, time.Millisecond)
		})
	}
}

func TestCompositePoolDelegatedNativeSearchPreservesOpenAISafetyOnSuppressedFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	modRepo := &captureModerationRepo{}
	cmSvc := service.NewContentModerationService(
		&staticHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true"}},
		modRepo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(cmSvc.Stop)

	gw := &GatewayHandler{openAIHandler: &OpenAIGatewayHandler{contentModerationService: cmSvc}}
	key := &service.APIKey{
		ID:     32,
		UserID: 106,
		Name:   "search-safety-key",
		User:   &service.User{ID: 106, Email: "search-safety@example.com"},
	}
	account := &service.Account{ID: 9, Platform: service.PlatformOpenAI}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	service.MarkOpsOpenAISafety(c, service.OpenAISafetyMark{
		UpstreamStatus: http.StatusOK,
		Code:           "content_policy_violation",
		Category:       "openai_safety:refusal",
		Message:        "Refused after search",
	})

	result := &service.OpenAIForwardResult{Model: "gpt-5.4", NativeWebSearchCalls: 1}
	gw.recordDelegatedCyberPolicyIfMarked(
		c,
		key,
		account,
		nil,
		"gpt-5.4",
		true,
		&service.UpstreamFailoverError{StatusCode: http.StatusBadGateway},
		[]byte(`{"model":"gpt-5.4","input":"hello"}`),
		service.ChannelUsageFields{},
		result,
	)
	require.NotNil(t, service.GetOpsOpenAISafety(c))
	require.Eventually(t, func() bool { return len(modRepo.snapshot()) == 1 }, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, service.ContentModerationActionOpenAISafety, modRepo.snapshot()[0].Action)
}
