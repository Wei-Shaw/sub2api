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
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type chatFirstOutputAttempts struct {
	service.HTTPUpstream
	accounts []int64
	recover  bool
}

func (u *chatFirstOutputAttempts) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.accounts = append(u.accounts, id)
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}}
	if u.recover && len(u.accounts) == 2 {
		resp.Body = io.NopCloser(strings.NewReader(
			"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_healthy\"}}\n\n" +
				"data: {\"type\":\"response.output_text.delta\",\"delta\":\"success\"}\n\n" +
				`data: {"type":"response.completed","response":{"id":"resp_healthy","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"success"}]}],"usage":{"input_tokens":10,"output_tokens":3}}}` + "\n\n"))
		return resp, nil
	}
	reader, writer := io.Pipe()
	resp.Body = reader
	go func() {
		defer func() { _ = writer.Close() }()
		_, _ = io.WriteString(writer, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_stalled\"}}\n\n")
		select {
		case <-req.Context().Done():
		case <-time.After(90 * time.Second):
		}
	}()
	return resp, nil
}

func TestChatResponsesFirstOutputSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name                    string
		stream, recover, cancel bool
	}{
		{name: "stream after keepalive", stream: true, recover: true},
		{name: "buffered", recover: true},
		{name: "at most one switch", stream: true},
		{name: "buffered at most one switch"},
		{name: "disconnected clients are not replayed", stream: true, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Construct services outside virtual time: the shared price cache runs
			// its own background cleanup ticker.
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 4
			cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 30
			cfg.Gateway.OpenAIChatFirstOutputTimeoutEnabled = true
			cfg.Gateway.StreamKeepaliveInterval = 5
			repo := &openAIWSFailoverHandlerAccountRepoStub{}
			for i := 1; i <= 3; i++ {
				repo.accounts = append(repo.accounts, service.Account{
					ID: int64(i), Name: fmt.Sprintf("account-%d", i), Platform: service.PlatformOpenAI,
					Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Priority: i,
					Credentials: map[string]any{"api_key": "test-key", "base_url": "https://upstream.example"},
					Extra:       map[string]any{"openai_responses_supported": true},
				})
			}
			upstream := &chatFirstOutputAttempts{recover: tc.recover}
			logs := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 3)}
			cache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			defer cache.Stop()
			svc := service.NewOpenAIGatewayService(repo, logs, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, cache, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), cache,
				service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
			synctest.Test(t, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				body := fmt.Sprintf(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"stream":%t}`, tc.stream)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.cancel {
					time.AfterFunc(8*time.Second, cancel)
				}
				c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				groupID := int64(4211)
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
					ID: 13, GroupID: &groupID, User: &service.User{ID: 12, Status: service.StatusActive},
					Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive},
				})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 12})
				h.ChatCompletions(c)
				require.NotContains(t, rec.Body.String(), "resp_stalled")
				if tc.cancel {
					require.Equal(t, []int64{1}, upstream.accounts)
					return
				}
				require.Equal(t, []int64{1, 2}, upstream.accounts)
				if tc.stream {
					require.Contains(t, rec.Body.String(), ":\n\n")
				}
				if tc.recover {
					require.Equal(t, 200, rec.Code)
					require.Equal(t, 1, strings.Count(rec.Body.String(), "success"))
					require.NotContains(t, rec.Body.String(), "event: error")
					require.Len(t, logs.created, 1)
					require.Equal(t, int64(2), (<-logs.created).AccountID)
				} else {
					require.Contains(t, rec.Body.String(), "error")
					require.Empty(t, logs.created)
				}
			})
		})
	}
}
