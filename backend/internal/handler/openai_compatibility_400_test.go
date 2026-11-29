package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type openAICompatibility400Upstream struct {
	service.HTTPUpstream
	calls            []int64
	successAccount   int64
	chatViaResponses bool
}

func (u *openAICompatibility400Upstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls = append(u.calls, accountID)
	status := http.StatusBadRequest
	contentType := "application/json"
	body := fmt.Sprintf(`{"error":{"type":"invalid_request_error","message":"Unsupported content type","code":"unsupported_content_type","param":"input[%d].sk-pinned-%d","debug":"private detail"}}`, accountID, accountID)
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
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body))}, nil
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
					cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{FailoverOn400: true}}
					upstream := &openAICompatibility400Upstream{successAccount: tc.successAccount, chatViaResponses: route.path == "/v1/chat/completions" && route.responsesUpstream}
					repo := &openAIWSFailoverHandlerAccountRepoStub{}
					for id := int64(1); id <= 2; id++ {
						a := newPinnedCodexAccount(id, service.StatusActive, true, false)
						a.Extra = map[string]any{"openai_passthrough": route.passthrough, "openai_responses_supported": route.responsesUpstream}
						a.Credentials["pool_mode"] = true
						a.Credentials["pool_mode_retry_status_codes"] = []any{float64(400)}
						repo.accounts = append(repo.accounts, a)
					}
					usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
					billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
					t.Cleanup(billing.Stop)
					gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg,
						nil, nil, service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil),
						billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
					h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
					h.maxAccountSwitches = tc.maxSwitches
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.request))
					group := &service.Group{ID: 42, Platform: service.PlatformOpenAI}
					c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 2}})
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})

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
						require.NotContains(t, rec.Body.String(), "Unsupported content type")
					} else {
						require.Equal(t, http.StatusBadRequest, rec.Code)
						require.JSONEq(t, fmt.Sprintf(`{"error":{"type":"invalid_request_error","message":"Unsupported content type","code":"unsupported_content_type","param":"input[%d].[redacted]"}}`, lastAccount), rec.Body.String())
						require.Equal(t, http.StatusBadRequest, c.GetInt(service.OpsUpstreamStatusCodeKey))
					}
				})
			}
		})
	}
}
