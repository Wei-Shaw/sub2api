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

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type openAICompatibility400Upstream struct {
	service.HTTPUpstream
	calls            []int64
	successAccount   int64
	chatViaResponses bool
	param            string
}

func (u *openAICompatibility400Upstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls = append(u.calls, accountID)
	status := http.StatusBadRequest
	contentType := "application/json"
	param := u.param
	if param == "" {
		param = fmt.Sprintf("input[%d].content", accountID)
	}
	body := fmt.Sprintf(`{"error":{"type":"invalid_request_error","message":"Unsupported content type","code":"unsupported_content_type","param":%q,"debug":"private detail"}}`, param)
	if accountID == u.successAccount {
		status = http.StatusOK
		if req.URL.Path == "/v1/chat/completions" {
			body = `{"id":"chat_B","model":"gpt-5.2","choices":[{"message":{"role":"assistant","content":"served by B"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
		} else {
			body = `{"id":"resp_B","model":"gpt-5.2","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"served by B"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`
			if u.chatViaResponses {
				contentType = "text/event-stream"
				body = "data: {\"type\":\"response.completed\",\"response\":" + body + "}\n\n"
			}
		}
	}
	headers := http.Header{"Content-Type": {contentType}}
	if status == http.StatusBadRequest {
		headers.Set("X-Request-Id", fmt.Sprintf("sk-pinned-%d", accountID))
	}
	return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestOpenAICompatibility400FailoverLoop(t *testing.T) {
	const responses = `{"model":"gpt-5.2","input":"hello"}`
	const chat = `{"model":"gpt-5.2","messages":[{"role":"user","content":"hello"}]}`
	for _, route := range []struct {
		name, path, request            string
		responsesUpstream, passthrough bool
	}{
		{"native", "/v1/responses", responses, true, false},
		{"passthrough", "/v1/responses", responses, true, true},
		{"chat", "/v1/chat/completions", chat, false, false},
		{"chat via responses", "/v1/chat/completions", chat, true, false},
		{"responses via chat", "/v1/responses", responses, false, false},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, tc := range []struct {
				name           string
				maxSwitches    int
				successAccount int64
				wantCalls      []int64
			}{
				{"second succeeds", 3, 2, []int64{1, 2}},
				{"candidates exhausted", 3, 0, []int64{1, 2}},
				{"switch budget exhausted", 0, 2, []int64{1}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					upstream := &openAICompatibility400Upstream{successAccount: tc.successAccount, chatViaResponses: route.path == "/v1/chat/completions" && route.responsesUpstream}
					h, repo, usage := newCompatibility400Handler(t, upstream, route.responsesUpstream, route.passthrough, nil)
					h.maxAccountSwitches = tc.maxSwitches
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.request))
					setCompatibility400Auth(c)

					if route.path == "/v1/responses" {
						h.Responses(c)
					} else {
						h.ChatCompletions(c)
					}

					require.Equal(t, tc.wantCalls, upstream.calls, rec.Body.String())
					require.Empty(t, repo.rateLimitedIDs)
					lastAccount := tc.wantCalls[len(tc.wantCalls)-1]
					if lastAccount == tc.successAccount {
						require.Equal(t, http.StatusOK, rec.Code)
						require.Contains(t, rec.Body.String(), "served by B")
						require.Len(t, usage.created, 1)
						require.Equal(t, lastAccount, (<-usage.created).AccountID)
						require.NotContains(t, rec.Body.String(), "Unsupported content type")
					} else {
						require.Empty(t, usage.created)
						require.Equal(t, http.StatusBadRequest, rec.Code)
						require.JSONEq(t, fmt.Sprintf(`{"error":{"type":"invalid_request_error","message":"Unsupported content type","code":"unsupported_content_type","param":"input[%d].content"}}`, lastAccount), rec.Body.String())
						require.Equal(t, http.StatusBadRequest, c.GetInt(service.OpsUpstreamStatusCodeKey))
					}
				})
			}
		})
	}
}

func newCompatibility400Handler(t *testing.T, upstream *openAICompatibility400Upstream, responses, passthrough bool, slots *service.ConcurrencyService) (*OpenAIGatewayHandler, *openAIWSFailoverHandlerAccountRepoStub, *openAIWSUsageHandlerUsageLogRepoStub) {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{FailoverOn400: true}}
	cfg.Gateway.Scheduling.FallbackWaitTimeout = 2 * time.Second
	cfg.Gateway.Scheduling.FallbackMaxWaiting = 2
	repo := &openAIWSFailoverHandlerAccountRepoStub{}
	for id := int64(1); id <= 2; id++ {
		a := newPinnedCodexAccount(id, service.StatusActive, true, false)
		a.Extra = map[string]any{"openai_passthrough": passthrough, "openai_responses_supported": responses}
		a.Credentials["pool_mode"] = true
		a.Credentials["pool_mode_retry_status_codes"] = []any{float64(400)}
		repo.accounts = append(repo.accounts, a)
	}
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg,
		nil, slots, service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil),
		billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	if slots == nil {
		slots = service.NewConcurrencyService(nil)
	}
	h := NewOpenAIGatewayHandler(gateway, slots, billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	h.maxAccountSwitches = 3
	return h, repo, usage
}

func setCompatibility400Auth(c *gin.Context) *service.Group {
	group := &service.Group{ID: 42, Platform: service.PlatformOpenAI, AllowImageGeneration: true}
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 2}})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})
	return group
}

func TestOpenAICompatibility400CannotReplayInput(t *testing.T) {
	for _, tc := range []struct{ name, fields string }{
		{"implicit item reference", `"input":[{"id":"msg_A"},{"role":"user","content":"继续"}]`},
		{"local shell output", `"input":[{"role":"user","content":"继续"},{"type":"local_shell_call_output","id":"lsc_A","output":"ok"}]`},
		{"computer output", `"input":[{"role":"user","content":"继续"},{"type":"computer_call_output","call_id":"cu_A","output":{"type":"computer_screenshot","image_url":"https://example.org/screenshot.png"}}]`},
		{"image mask file", `"input":"edit","tools":[{"type":"image_generation","input_image_mask":{"file_id":"file-A"}}]`},
		{"missing text", `"input":[{"role":"user","content":[{"type":"input_text"}]}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAICompatibility400Upstream{successAccount: 2}
			h, _, _ := newCompatibility400Handler(t, upstream, true, false, nil)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5.2",`+tc.fields+"}"))
			setCompatibility400Auth(c)
			h.Responses(c)
			require.Equal(t, []int64{1}, upstream.calls, rec.Body.String())
			require.Equal(t, http.StatusBadRequest, rec.Code)
		})
	}
}

func TestOpenAICompatibility400ExhaustionRule(t *testing.T) {
	upstream := &openAICompatibility400Upstream{}
	h, _, _ := newCompatibility400Handler(t, upstream, true, false, nil)
	h.maxAccountSwitches = 0
	rule := newBodyLimitPassthroughRule(422, "custom rejection")
	rule.ErrorCodes = []int{400}
	rule.MatchMode = "all"
	rule.Keywords = []string{"private detail"} // Match the original upstream body, including fields omitted from the client envelope.
	h.errorPassthroughService = newBodyLimitPassthroughHandler(t, rule).errorPassthroughService
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5.2","input":"hello"}`))
	setCompatibility400Auth(c)
	h.Responses(c)
	require.Equal(t, []int64{1}, upstream.calls)
	require.Equal(t, 422, rec.Code)
	require.Equal(t, "custom rejection", gjson.Get(rec.Body.String(), "error.message").String())
}

func TestOpenAICompatibility400OpsPrivacy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		success  int64
		attempts []int64
		status   int
	}{
		{"exhausted param", 0, []int64{1}, 400},
		{"recovered request ID", 2, []int64{1, 2}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const private = "private project note"
			upstream := &openAICompatibility400Upstream{successAccount: tc.success, param: private}
			h, accounts, _ := newCompatibility400Handler(t, upstream, false, false, nil)
			if tc.success == 0 {
				accounts.accounts = accounts.accounts[:1]
			}
			setupOpsErrorLogTestQueue(t, 2)
			repo := &ingressRejectOpsRepo{}
			ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			router := gin.New()
			router.Use(OpsErrorLoggerMiddleware(ops))
			router.POST("/v1/chat/completions", func(c *gin.Context) { setCompatibility400Auth(c); h.ChatCompletions(c) })
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.2","messages":[{"role":"user","content":"private project note"}]}`)))
			require.Equal(t, tc.attempts, upstream.calls)
			require.Equal(t, tc.status, rec.Code)
			require.Len(t, opsErrorLogQueue, 1)
			flushOpsErrorLogBatch([]opsErrorLogJob{<-opsErrorLogQueue})
			require.Len(t, repo.entries, 1)
			row := repo.entries[0]
			require.NotContains(t, row.ErrorBody, private)
			require.NotNil(t, row.UpstreamErrorsJSON)
			events, err := service.ParseOpsUpstreamErrors(*row.UpstreamErrorsJSON)
			require.NoError(t, err)
			require.Len(t, events, 1)
			require.Equal(t, "failover_on_400", events[0].Kind)
			require.Equal(t, int64(1), events[0].AccountID)
			require.Empty(t, events[0].UpstreamRequestID)
			require.NotContains(t, row.RequestID, "sk-pinned-1")
			require.NotContains(t, *row.UpstreamErrorsJSON, private)
		})
	}
}

// Simulate the slot opening with a refreshed rate only after a real queue ping.
type compatibility400WaitingSlots struct {
	helperConcurrencyCacheStub
	rec  *httptest.ResponseRecorder
	rate float64
}

func (s *compatibility400WaitingSlots) AcquireAccountSlot(_ context.Context, id int64, _ int, _ string) (bool, error) {
	if id == 1 {
		return true, nil
	}
	if !s.rec.Flushed {
		return false, nil
	}
	s.rate = 2
	return true, nil
}

func TestOpenAICompatibility400QueuePingThenProfitVeto(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		t.Run(strings.TrimPrefix(path, "/v1/"), func(t *testing.T) {
			rec := httptest.NewRecorder()
			cache := &compatibility400WaitingSlots{rec: rec, rate: 0.2}
			slots := service.NewConcurrencyService(cache)
			responses := path == "/v1/responses"
			upstream := &openAICompatibility400Upstream{}
			h, repo, _ := newCompatibility400Handler(t, upstream, responses, false, slots)
			h.concurrencyHelper = NewConcurrencyHelper(slots, SSEPingFormatComment, time.Millisecond)
			rateA := 0.1
			repo.accounts[0].RateMultiplier = &rateA
			repo.accounts[1].RateMultiplier = &cache.rate
			c, _ := gin.CreateTestContext(rec)
			body := `{"model":"gpt-5.2","stream":true,"input":"hello"}`
			if !responses {
				body = `{"model":"gpt-5.2","stream":true,"messages":[{"role":"user","content":"hello"}]}`
			}
			c.Request = httptest.NewRequest("POST", path, strings.NewReader(body))
			group := setCompatibility400Auth(c)
			group.Hydrated = true
			group.Status = service.StatusActive
			group.SubscriptionType = service.SubscriptionTypeStandard
			group.RateMultiplier = 1
			group.ProfitControlEnabled = true
			group.ProfitMinMargin = 0.5
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
			if responses {
				h.Responses(c)
			} else {
				h.ChatCompletions(c)
			}
			require.Equal(t, []int64{1}, upstream.calls, rec.Body.String())
			require.Equal(t, 2.0, cache.rate, "B acquired its slot after the queue heartbeat")
			require.Equal(t, 200, rec.Code)
			event := "error"
			errorPath := "error"
			if responses {
				event = "response.failed"
				errorPath = "response.error"
			}
			require.Contains(t, rec.Body.String(), "event: "+event)
			_, data, found := strings.Cut(rec.Body.String(), "data: ")
			require.True(t, found)
			frame := gjson.Parse(strings.TrimSpace(data)).Get(errorPath)
			require.Equal(t, "Unsupported content type", frame.Get("message").String())
			require.Equal(t, "unsupported_content_type", frame.Get("code").String())
			require.Equal(t, "invalid_request_error", frame.Get("type").String())
		})
	}
}
