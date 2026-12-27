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
	secondCode       string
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
	if accountID == 2 && u.secondCode != "" {
		body = strings.Replace(body, `"code":"unsupported_content_type"`, fmt.Sprintf(`"code":%q`, u.secondCode), 1)
	}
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
	rec       *httptest.ResponseRecorder
	rate      float64
	waitFirst bool
}

func (s *compatibility400WaitingSlots) AcquireAccountSlot(_ context.Context, id int64, _ int, _ string) (bool, error) {
	if id == 1 && !s.waitFirst {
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

func TestOpenAICompatibility400ReplayAllowlist(t *testing.T) {
	const chat = `"messages":[{"role":"user","content":"hello"}]`
	for _, tc := range []struct {
		name, fields              string
		chat, passthrough, replay bool
	}{
		{"ordinary text", `"input":"hello"`, false, false, true},
		{"responses inline image", `"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}]`, false, true, true},
		{"chat inline image", `"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}]`, true, false, true},
		{"container reference", `"input":"hello","tools":[{"type":"shell","environment":{"type":"container_reference","container_id":"cntr_A"}}]`, false, false, false},
		{"tunnel", `"input":"hello","tools":[{"type":"function","name":"lookup","tunnel_id":"tunnel_A"}]`, false, false, false},
		{"comparison response", `"input":"hello","prompt_cache_options":{"comparison_response_id":"resp_A"}`, false, true, false},
		{"annotation file", `"input":[{"role":"assistant","content":[{"type":"output_text","text":"hello","annotations":[{"file_id":"file_A"}]}]}]`, false, true, false},
		{"custom voice", chat + `,"modalities":["text","audio"],"audio":{"voice":{"id":"voice_A"},"format":"wav"}`, true, false, false},
		{"built-in voice", chat + `,"modalities":["text","audio"],"audio":{"voice":"alloy","format":"wav"}`, true, false, true},
		{"chat common options", chat + `,"user":"u1","seed":7,"stop":"END","tool_choice":"auto","presence_penalty":0.1`, true, false, true},
		{"responses common options", `"input":"hello","reasoning":{"effort":"low","summary":"auto"},"store":false,"parallel_tool_calls":true`, false, false, true},
		{"unknown field", `"input":"hello","future_option":true`, false, false, false},
		{"normalized tool output", `"input":[{"type":"function_call_output","id":"fco_A","namespace":"agent","name":"terminal_info","output":"hello"}]`, false, false, false},
		{"invalid then valid", `"input":[{"role":"user","content":32},{"role":"user","content":"hello"}]`, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAICompatibility400Upstream{successAccount: 2}
			h, accounts, usage := newCompatibility400Handler(t, upstream, !tc.chat, tc.passthrough, nil)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			path := "/v1/responses"
			if tc.chat {
				path = "/v1/chat/completions"
			}
			c.Request = httptest.NewRequest("POST", path, strings.NewReader(`{"model":"gpt-5.2",`+tc.fields+"}"))
			setCompatibility400Auth(c)
			if tc.chat {
				h.ChatCompletions(c)
			} else {
				h.Responses(c)
			}
			if tc.replay {
				require.Equal(t, []int64{1, 2}, upstream.calls)
				require.Equal(t, 200, rec.Code)
				require.Contains(t, rec.Body.String(), "served by B")
			} else {
				require.Equal(t, []int64{1}, upstream.calls)
				require.Equal(t, 400, rec.Code)
				require.JSONEq(t, `{"error":{"type":"invalid_request_error","code":"unsupported_content_type","message":"Unsupported content type","param":"input[1].content"}}`, rec.Body.String())
				require.Empty(t, accounts.rateLimitedIDs)
				require.Empty(t, usage.created)
			}
		})
	}
}

func TestOpenAICompatibility400StructuredPassthroughRule(t *testing.T) {
	upstream := &openAICompatibility400Upstream{}
	h, _, _ := newCompatibility400Handler(t, upstream, true, true, nil)
	h.maxAccountSwitches = 0
	rule := newBodyLimitPassthroughRule(422, "unused")
	rule.ErrorCodes = []int{400}
	rule.PassthroughBody = true
	h.errorPassthroughService = newBodyLimitPassthroughHandler(t, rule).errorPassthroughService
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5.2","input":"hello"}`))
	setCompatibility400Auth(c)
	h.Responses(c)
	require.Equal(t, []int64{1}, upstream.calls)
	require.Equal(t, 422, rec.Code)
	require.JSONEq(t, `{"error":{"type":"invalid_request_error","code":"unsupported_content_type","message":"Unsupported content type","param":"input[1].content"}}`, rec.Body.String())
}

func TestOpenAICompatibility400QueuePingThenUpstream400(t *testing.T) {
	for _, route := range []struct {
		name                                 string
		chat, responsesUpstream, passthrough bool
	}{
		{"responses", false, true, false}, {"passthrough", false, true, true},
		{"chat", true, false, false}, {"chat via responses", true, true, false}, {"responses via chat", false, false, false},
	} {
		t.Run(route.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			cache := &compatibility400WaitingSlots{rec: rec}
			slots := service.NewConcurrencyService(cache)
			upstream := &openAICompatibility400Upstream{successAccount: 3, secondCode: "invalid_request_error"}
			h, repo, _ := newCompatibility400Handler(t, upstream, route.responsesUpstream, route.passthrough, slots)
			if route.passthrough {
				rule := newBodyLimitPassthroughRule(422, "unused")
				rule.ErrorCodes, rule.PassthroughBody = []int{400}, true
				h.errorPassthroughService = newBodyLimitPassthroughHandler(t, rule).errorPassthroughService
			}
			third := newPinnedCodexAccount(3, service.StatusActive, true, false)
			third.Extra = repo.accounts[1].Extra
			repo.accounts = append(repo.accounts, third)
			h.concurrencyHelper = NewConcurrencyHelper(slots, SSEPingFormatComment, time.Millisecond)
			c, _ := gin.CreateTestContext(rec)
			setCompatibility400Auth(c)
			if route.chat {
				c.Request = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.2","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
				h.ChatCompletions(c)
			} else {
				c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5.2","stream":true,"input":"hello"}`))
				h.Responses(c)
			}
			require.Equal(t, []int64{1, 2}, upstream.calls)
			require.Equal(t, 200, rec.Code)
			require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
			wantEvent, errPath := "response.failed", "response.error"
			if route.chat {
				wantEvent, errPath = "error", "error"
			}
			heartbeats, data, ok := strings.Cut(rec.Body.String(), "event: "+wantEvent+"\ndata: ")
			require.True(t, ok, "missing terminal event after queue ping")
			require.NotEmpty(t, heartbeats)
			require.Empty(t, strings.Trim(heartbeats, ":\n"))
			require.True(t, gjson.Valid(data), "expected a single terminal event")
			fields := gjson.Get(data, errPath)
			require.Equal(t, "invalid_request_error", fields.Get("type").Str)
			require.Equal(t, "invalid_request_error", fields.Get("code").Str, "must report B's code")
			require.Equal(t, "Unsupported content type", fields.Get("message").Str)
			require.Equal(t, "input[2].content", fields.Get("param").Str)
		})
	}
}

func TestOpenAICompatibility400SkipMonitoringByCode(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed=%t", mixed), func(t *testing.T) {
			upstream := &openAICompatibility400Upstream{successAccount: 2}
			h, accounts, _ := newCompatibility400Handler(t, upstream, true, false, nil)
			wantCalls := []int64{1, 2}
			if mixed {
				upstream.successAccount, upstream.secondCode = 3, "invalid_request_error"
				third := newPinnedCodexAccount(3, service.StatusActive, true, false)
				third.Extra = accounts.accounts[1].Extra
				accounts.accounts = append(accounts.accounts, third)
				wantCalls = append(wantCalls, 3)
			}
			rule := newBodyLimitPassthroughRule(422, "unused")
			rule.ErrorCodes, rule.Keywords, rule.MatchMode, rule.SkipMonitoring = []int{400}, []string{"unsupported_content_type"}, "all", true
			h.errorPassthroughService = newBodyLimitPassthroughHandler(t, rule).errorPassthroughService
			setupOpsErrorLogTestQueue(t, 2)
			repo := &ingressRejectOpsRepo{}
			ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			router := gin.New()
			router.Use(OpsErrorLoggerMiddleware(ops))
			var events []*service.OpsUpstreamErrorEvent
			router.POST("/v1/responses", func(c *gin.Context) {
				setCompatibility400Auth(c)
				h.Responses(c)
				var ok bool
				events, ok = c.MustGet(service.OpsUpstreamErrorsKey).([]*service.OpsUpstreamErrorEvent)
				require.True(t, ok)
			})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5.2","input":"hello"}`)))
			require.Equal(t, wantCalls, upstream.calls)
			require.Equal(t, 200, rec.Code)
			require.Len(t, events, len(wantCalls)-1)
			require.True(t, events[0].SkipMonitoring)
			require.Empty(t, events[0].Detail)
			require.Empty(t, events[0].UpstreamResponseBody)
			require.Empty(t, events[0].UpstreamRequestID)
			if !mixed {
				require.Empty(t, opsErrorLogQueue)
				return
			}
			require.False(t, events[1].SkipMonitoring)
			require.Len(t, opsErrorLogQueue, 1)
			flushOpsErrorLogBatch([]opsErrorLogJob{<-opsErrorLogQueue})
			require.Len(t, repo.entries, 1)
			require.NotNil(t, repo.entries[0].UpstreamErrorsJSON)
			saved, err := service.ParseOpsUpstreamErrors(*repo.entries[0].UpstreamErrorsJSON)
			require.NoError(t, err)
			require.Len(t, saved, 1)
			require.Equal(t, int64(2), saved[0].AccountID)
			require.NotContains(t, *repo.entries[0].UpstreamErrorsJSON, "private detail")
		})
	}
}

// The wire expectations here are shared with the unmodified v0.2.26 handlers (f53641e).
func TestOpenAICompatibility400DisabledBaseline(t *testing.T) {
	const nativeJSON = `{"error":{"code":"unsupported_content_type","message":"Unsupported content type","param":"input[1].content","type":"invalid_request_error"}}`
	const chatJSON = `{"error":{"message":"Unsupported content type","type":"invalid_request_error"}}`
	const successJSON = `{"id":"resp_B","model":"gpt-5.2","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"served by B"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`
	const proxyJSON = `{"error":{"message":"Upstream request failed","type":"upstream_error"}}`
	for _, tc := range []struct {
		name                                       string
		chat, responsesUpstream, passthrough, rule bool
		status                                     int
		body                                       string
	}{
		{"responses", false, true, false, false, 400, nativeJSON},
		{"passthrough", false, true, true, false, 400, proxyJSON},
		{"passthrough rule", false, true, true, true, 422, nativeJSON},
		{"passthrough with pool retry", false, true, true, false, 200, successJSON},
		{"chat", true, false, false, false, 400, chatJSON},
		{"chat via responses", true, true, false, false, 400, chatJSON},
		{"responses via chat", false, false, false, false, 400, nativeJSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAICompatibility400Upstream{successAccount: 2}
			h, accounts, usage := newCompatibility400Handler(t, upstream, tc.responsesUpstream, tc.passthrough, nil)
			h.cfg.Gateway.FailoverOn400 = false
			for _, a := range accounts.accounts {
				a.Credentials["pool_mode"] = tc.status == http.StatusOK
			}
			if tc.rule {
				rule := newBodyLimitPassthroughRule(422, "unused")
				rule.ErrorCodes, rule.PassthroughBody = []int{400}, true
				h.errorPassthroughService = newBodyLimitPassthroughHandler(t, rule).errorPassthroughService
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			setCompatibility400Auth(c)
			if tc.chat {
				c.Request = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.2","messages":[{"role":"user","content":"hello"}]}`))
				h.ChatCompletions(c)
			} else {
				c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5.2","input":"hello"}`))
				h.Responses(c)
			}
			require.Equal(t, tc.status, rec.Code)
			require.Equal(t, tc.body, rec.Body.String())
			if tc.status == http.StatusOK {
				require.Equal(t, []int64{1, 1, 1, 1, 2}, upstream.calls)
				require.Len(t, usage.created, 1)
				require.Equal(t, int64(2), (<-usage.created).AccountID)
			} else {
				require.Equal(t, []int64{1}, upstream.calls)
				require.Empty(t, usage.created)
			}
			if events, ok := c.Get(service.OpsUpstreamErrorsKey); ok {
				list, isList := events.([]*service.OpsUpstreamErrorEvent)
				require.True(t, isList)
				for _, e := range list {
					require.NotEqual(t, "failover_on_400", e.Kind)
				}
			}
		})
	}
}

func TestOpenAICompatibility400DisabledQueuePingBaseline(t *testing.T) {
	for _, chat := range []bool{false, true} {
		t.Run(fmt.Sprintf("chat=%t", chat), func(t *testing.T) {
			rec := httptest.NewRecorder()
			slots := service.NewConcurrencyService(&compatibility400WaitingSlots{rec: rec, waitFirst: true})
			upstream := &openAICompatibility400Upstream{successAccount: 2}
			h, _, _ := newCompatibility400Handler(t, upstream, !chat, false, slots)
			h.cfg.Gateway.FailoverOn400 = false
			h.concurrencyHelper = NewConcurrencyHelper(slots, SSEPingFormatComment, time.Millisecond)
			c, _ := gin.CreateTestContext(rec)
			setCompatibility400Auth(c)
			var want string
			if chat {
				c.Request = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.2","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
				h.ChatCompletions(c)
				// The queue ping committed the SSE response, so the error is framed as data.
				want = "data: " + `{"error":{"message":"Unsupported content type","type":"invalid_request_error"}}` + "\n\n"
			} else {
				c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-5.2","stream":true,"input":"hello"}`))
				h.Responses(c)
			}
			require.Equal(t, []int64{1}, upstream.calls)
			require.Equal(t, 200, rec.Code)
			require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
			// The setting stays off, so this matches main: queue comments, then its error.
			require.True(t, strings.HasPrefix(rec.Body.String(), string(SSEPingFormatComment)))
			got := strings.TrimLeft(rec.Body.String(), ":\n")
			if chat {
				require.Equal(t, want, got)
				return
			}
			// Responses ends a committed stream with a terminal response.failed event.
			event, ok := strings.CutPrefix(got, "event: response.failed\ndata: ")
			require.True(t, ok, got)
			require.Equal(t, 1, strings.Count(got, "data: "))
			require.Equal(t, "unsupported_content_type", gjson.Get(event, "response.error.code").String())
			require.Equal(t, "Unsupported content type", gjson.Get(event, "response.error.message").String())
		})
	}
}
