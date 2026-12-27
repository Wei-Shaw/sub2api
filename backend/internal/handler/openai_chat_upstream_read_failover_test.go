//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	chatUpstreamRole  = `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}` + "\n\n"
	chatUpstreamUsage = `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":17,"completion_tokens":1,"total_tokens":18}}` + "\n\n"
	chatUpstreamText  = `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}` + "\n\n"

	chatUpstreamAnswerStream = `data: {"id":"chatcmpl_2","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"chatcmpl_2","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"answer from second account"},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"chatcmpl_2","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}` + "\n\n" +
		"data: [DONE]\n\n"
	chatUpstreamAnswerJSON = `{"id":"chatcmpl_2","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"answer from second account"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`
)

type chatUpstreamReadScenario struct {
	path     string
	stream   bool
	accounts int
	slotPing bool
	// first is what the first account sends before its body ends with end. A
	// nil end leaves the body open.
	first string
	end   error
}

// serveChatUpstreamRead runs one request against accounts that only speak Chat
// Completions. Every account after the first answers in full.
func serveChatUpstreamRead(t *testing.T, sc chatUpstreamReadScenario) (*httptest.ResponseRecorder, *preContentFailoverUpstream, []*service.UsageLog) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	accounts := preContentAccounts(sc.accounts)
	for i := range accounts {
		accounts[i].Extra = map[string]any{"openai_responses_supported": false}
	}
	upstream := &preContentFailoverUpstream{respond: func(call int) (*http.Response, error) {
		if call > 1 {
			if sc.stream {
				return preContentSSEResponse(io.NopCloser(strings.NewReader(chatUpstreamAnswerStream))), nil
			}
			resp := preContentSSEResponse(io.NopCloser(strings.NewReader(chatUpstreamAnswerJSON)))
			resp.Header.Set("Content-Type", "application/json")
			return resp, nil
		}
		pr, pw := io.Pipe()
		go func() {
			_, _ = io.WriteString(pw, sc.first)
			if sc.end != nil {
				_ = pw.CloseWithError(sc.end)
			}
		}()
		return preContentSSEResponse(pr), nil
	}}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = 3
	cfg.Gateway.StreamDataIntervalTimeout = 60
	if sc.end == nil {
		cfg.Gateway.StreamDataIntervalTimeout = 1
	}
	cfg.Gateway.MaxLineSize = 64 * 1024
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	usage := &compositePoolUsageLogRepo{}
	repo := &preContentFailoverAccountRepo{&grokCredentialHandlerRepo{accounts: accounts, missingOnGet: map[int64]bool{}}}
	gateway := service.NewOpenAIGatewayService(
		repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, nil, nil, nil,
	)
	rec := httptest.NewRecorder()
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			return !sc.slotPing || rec.Body.Len() > 0, nil
		},
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	if sc.slotPing {
		h.concurrencyHelper = NewConcurrencyHelper(concurrency, SSEPingFormatComment, 10*time.Millisecond)
	}

	groupID := int64(9111)
	apiKey := &service.APIKey{
		ID: 9112, UserID: 9113, GroupID: &groupID, Status: service.StatusActive,
		User:  &service.User{ID: 9113, Status: service.StatusActive, Concurrency: 1, Balance: 100},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true},
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9113, Concurrency: 1})
		c.Next()
	})
	router.POST("/v1/messages", h.Messages)
	router.POST("/v1/responses", h.Responses)

	body := `{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hello"}]`
	if sc.path == "/v1/responses" {
		body = `{"model":"gpt-5.4","input":"hello"`
	}
	if sc.stream {
		body += `,"stream":true`
	}
	req := httptest.NewRequest(http.MethodPost, sc.path, strings.NewReader(body+"}"))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec, upstream, usage.snapshot()
}

func TestChatUpstreamReadErrorBeforeContentSwitchesAccount(t *testing.T) {
	for _, tt := range []struct {
		name, path, first string
		stream            bool
		openings          string
	}{
		{name: "messages stream, no event", path: "/v1/messages", stream: true, openings: "event: message_start"},
		{name: "messages stream, role and usage", path: "/v1/messages", stream: true, first: chatUpstreamRole + chatUpstreamUsage, openings: "event: message_start"},
		{name: "messages buffered", path: "/v1/messages", first: chatUpstreamAnswerJSON[:40]},
		{name: "responses stream, no event", path: "/v1/responses", stream: true, openings: "event: response.created"},
		{name: "responses stream, role and usage", path: "/v1/responses", stream: true, first: chatUpstreamRole + chatUpstreamUsage, openings: "event: response.created"},
		{name: "responses buffered", path: "/v1/responses", first: chatUpstreamAnswerJSON[:40]},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec, upstream, usage := serveChatUpstreamRead(t, chatUpstreamReadScenario{
				path: tt.path, stream: tt.stream, accounts: 2, first: tt.first, end: io.ErrUnexpectedEOF,
			})
			body := rec.Body.String()
			require.Equal(t, 2, upstream.calls(), "body: %q", body)
			require.Equal(t, http.StatusOK, rec.Code, "body: %q", body)
			require.Contains(t, body, "answer from second account")
			require.NotContains(t, body, "chatcmpl_1")
			if tt.stream {
				require.Equal(t, 1, strings.Count(body, tt.openings), "body: %q", body)
			}
			require.Len(t, usage, 1)
			require.Equal(t, upstream.hits[1], usage[0].AccountID)
			require.Equal(t, 3, usage[0].InputTokens)
		})
	}
}

func TestChatUpstreamReadErrorExhaustedReturnsError(t *testing.T) {
	for _, tt := range []struct {
		name, path, first string
		stream, slotPing  bool
		event, message    string
	}{
		{name: "messages stream", path: "/v1/messages", stream: true, first: chatUpstreamRole, message: "Upstream service temporarily unavailable"},
		{name: "messages stream, slot wait ping", path: "/v1/messages", stream: true, slotPing: true, first: chatUpstreamRole, event: "event: error\ndata: ", message: "Upstream service temporarily unavailable"},
		{name: "messages buffered", path: "/v1/messages", first: chatUpstreamAnswerJSON[:40], message: "Upstream service temporarily unavailable"},
		{name: "responses stream", path: "/v1/responses", stream: true, first: chatUpstreamRole, message: "Upstream response stream was interrupted"},
		{name: "responses stream, slot wait ping", path: "/v1/responses", stream: true, slotPing: true, first: chatUpstreamRole, event: "event: response.failed\ndata: ", message: "Upstream response stream was interrupted"},
		{name: "responses buffered", path: "/v1/responses", first: chatUpstreamAnswerJSON[:40], message: "Upstream response stream was interrupted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec, upstream, usage := serveChatUpstreamRead(t, chatUpstreamReadScenario{
				path: tt.path, stream: tt.stream, slotPing: tt.slotPing, accounts: 1, first: tt.first, end: io.ErrUnexpectedEOF,
			})
			body := rec.Body.String()
			require.Equal(t, 1, upstream.calls(), "body: %q", body)
			payload := body
			if tt.slotPing {
				_, after, found := strings.Cut(body, tt.event)
				require.True(t, found, "body: %q", body)
				payload = after
			} else {
				require.Equal(t, http.StatusBadGateway, rec.Code, "body: %q", body)
			}
			message := gjson.Get(payload, "error.message").String()
			if message == "" {
				message = gjson.Get(payload, "response.error.message").String()
			}
			require.Equal(t, tt.message, message, "body: %q", body)
			require.NotContains(t, body, "message_start")
			require.NotContains(t, body, "response.created")
			require.Empty(t, usage)
		})
	}
}

func TestChatUpstreamFailureThatDoesNotSwitchAccountKeepsStream(t *testing.T) {
	for path, opening := range map[string]string{"/v1/messages": "event: message_start", "/v1/responses": "event: response.created"} {
		for _, tt := range []struct {
			name, first string
			end         error
			content     bool
		}{
			{name: "read error after content", first: chatUpstreamRole + chatUpstreamUsage + chatUpstreamText, end: io.ErrUnexpectedEOF, content: true},
			{name: "idle timeout before content", first: chatUpstreamRole + chatUpstreamUsage},
			{name: "line too long before content", first: chatUpstreamRole + chatUpstreamUsage + "data: " + strings.Repeat("x", 128*1024), end: io.EOF},
		} {
			t.Run(path+", "+tt.name, func(t *testing.T) {
				rec, upstream, usage := serveChatUpstreamRead(t, chatUpstreamReadScenario{
					path: path, stream: true, accounts: 2, first: tt.first, end: tt.end,
				})
				body := rec.Body.String()
				require.Equal(t, 1, upstream.calls(), "body: %q", body)
				require.Equal(t, 1, strings.Count(body, opening), "body: %q", body)
				require.Equal(t, tt.content, strings.Contains(body, "partial"), "body: %q", body)
				require.Len(t, usage, 1)
				require.Equal(t, 17, usage[0].InputTokens)
			})
		}
	}
}
