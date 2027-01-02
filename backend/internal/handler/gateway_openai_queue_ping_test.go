//go:build unit

package handler

import (
	"bytes"
	"context"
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
	"go.uber.org/zap"
)

type stubUMQCache struct{}

func (stubUMQCache) AcquireLock(context.Context, int64, string, int) (bool, error) { return false, nil }
func (stubUMQCache) ReleaseLock(context.Context, int64, string) (bool, error)      { return true, nil }
func (stubUMQCache) GetLastCompletedMs(context.Context, int64) (int64, error)      { return 0, nil }
func (stubUMQCache) GetCurrentTimeMs(context.Context) (int64, error)               { return 0, nil }
func (stubUMQCache) ReconcileExpiredLockCandidates(context.Context, int) (int, error) {
	return 0, nil
}

func TestResolveSSEPingFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newCtx := func(path string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, path, nil)
		return c
	}

	cases := []struct {
		path string
		want SSEPingFormat
	}{
		{"/v1/chat/completions", SSEPingFormatComment},
		{"/chat/completions", SSEPingFormatComment},
		{"/v1/chat/completions/", SSEPingFormatComment},
		{"/antigravity/v1/chat/completions", SSEPingFormatComment},
		{"/v1/responses", SSEPingFormatComment},
		{"/responses", SSEPingFormatComment},
		{"/v1/responses/compact", SSEPingFormatComment},
		{"/backend-api/codex/responses", SSEPingFormatComment},
		{"/backend-api/codex/responses/compact", SSEPingFormatComment},
		{"/v1/messages", SSEPingFormatClaude},
		{"/antigravity/v1/messages", SSEPingFormatClaude},
		{"/", SSEPingFormatClaude},
		{"/v1/chat/completions_extra", SSEPingFormatClaude},
		{"/v1/responses_extra", SSEPingFormatClaude},
	}
	for _, tc := range cases {
		c := newCtx(tc.path)
		require.Equal(t, tc.want, resolveSSEPingFormat(c, SSEPingFormatClaude), tc.path)
		require.Equal(t, SSEPingFormatNone, resolveSSEPingFormat(c, SSEPingFormatNone), tc.path)
		require.Equal(t, SSEPingFormatComment, resolveSSEPingFormat(c, SSEPingFormatComment), tc.path)
	}

	t.Run("gin router full paths", func(t *testing.T) {
		r := gin.New()
		var got SSEPingFormat
		h := func(c *gin.Context) {
			got = resolveSSEPingFormat(c, SSEPingFormatClaude)
			c.Status(http.StatusOK)
		}
		for _, route := range []string{
			"/v1/chat/completions", "/chat/completions", "/v1/responses",
			"/v1/responses/*subpath", "/responses/*subpath", "/backend-api/codex/responses/*subpath",
			"/v1/messages", "/antigravity/v1/messages",
		} {
			r.POST(route, h)
		}
		for _, tc := range []struct {
			path string
			want SSEPingFormat
		}{
			{"/v1/chat/completions", SSEPingFormatComment},
			{"/chat/completions", SSEPingFormatComment},
			{"/v1/responses", SSEPingFormatComment},
			{"/v1/responses/compact", SSEPingFormatComment},
			{"/responses/compact", SSEPingFormatComment},
			{"/backend-api/codex/responses/compact", SSEPingFormatComment},
			{"/v1/messages", SSEPingFormatClaude},
			{"/antigravity/v1/messages", SSEPingFormatClaude},
		} {
			got = ""
			r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, tc.path, nil))
			require.Equal(t, tc.want, got, tc.path)
		}
	})

	t.Run("inbound endpoint key and nil context", func(t *testing.T) {
		for _, ep := range []string{EndpointChatCompletions, "/chat/completions", EndpointResponses, EndpointResponsesCompact} {
			c := newCtx("/")
			c.Set(ctxKeyInboundEndpoint, ep)
			require.Equal(t, SSEPingFormatComment, resolveSSEPingFormat(c, SSEPingFormatClaude), ep)
		}
		require.Equal(t, SSEPingFormatClaude, resolveSSEPingFormat(nil, SSEPingFormatClaude))
		require.Equal(t, SSEPingFormatNone, resolveSSEPingFormat(nil, SSEPingFormatNone))
	})
}

func TestConcurrencyWaitPingFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	runWait := func(t *testing.T, slotType, path string, format SSEPingFormat, interval time.Duration) (*httptest.ResponseRecorder, *gin.Context, bool) {
		t.Helper()
		helper := NewConcurrencyHelper(service.NewConcurrencyService(&helperConcurrencyCacheStub{}), format, interval)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, path, nil)
		started := false
		_, err := helper.waitForSlotWithPingTimeout(c, slotType, 1, 1, 50*time.Millisecond, true, &started, false)
		var concErr *ConcurrencyError
		require.ErrorAs(t, err, &concErr)
		require.True(t, concErr.IsTimeout)
		return w, c, started
	}

	for _, tc := range []struct {
		name     string
		slotType string
		path     string
		want     SSEPingFormat
	}{
		{"user chat completions", "user", "/v1/chat/completions", SSEPingFormatComment},
		{"account chat completions", "account", "/chat/completions", SSEPingFormatComment},
		{"user responses", "user", "/v1/responses", SSEPingFormatComment},
		{"account responses compact", "account", "/backend-api/codex/responses/compact", SSEPingFormatComment},
		{"user messages", "user", "/v1/messages", SSEPingFormatClaude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, c, started := runWait(t, tc.slotType, tc.path, SSEPingFormatClaude, 5*time.Millisecond)
			require.True(t, started)
			require.True(t, w.Flushed)
			require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
			require.Contains(t, w.Body.String(), string(tc.want))
			if tc.want == SSEPingFormatComment {
				require.NotContains(t, w.Body.String(), `"ping"`)
			}
			require.True(t, gatewayStreamHasOnlyHeartbeats(c))
		})
	}

	t.Run("disabled", func(t *testing.T) {
		for _, tc := range []struct {
			format   SSEPingFormat
			interval time.Duration
		}{
			{SSEPingFormatNone, 5 * time.Millisecond},
			{SSEPingFormatClaude, 0},
		} {
			w, _, started := runWait(t, "account", "/v1/chat/completions", tc.format, tc.interval)
			require.False(t, started)
			require.Empty(t, w.Body.String())
		}
	})
}

func TestUserMsgQueueWaitPingFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newHelper := func(format SSEPingFormat, interval time.Duration) *UserMsgQueueHelper {
		svc := service.NewUserMessageQueueService(stubUMQCache{}, nil, &config.UserMessageQueueConfig{
			MinDelayMs: 50,
			MaxDelayMs: 50,
		})
		return NewUserMsgQueueHelper(svc, format, interval)
	}

	for _, tc := range []struct {
		name     string
		path     string
		throttle bool
		want     SSEPingFormat
	}{
		{"lock wait chat completions", "/v1/chat/completions", false, SSEPingFormatComment},
		{"throttle responses", "/v1/responses", true, SSEPingFormatComment},
		{"lock wait messages", "/v1/messages", false, SSEPingFormatClaude},
		{"throttle messages", "/v1/messages", true, SSEPingFormatClaude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
			started := false
			h := newHelper(SSEPingFormatClaude, 5*time.Millisecond)
			if tc.throttle {
				require.NoError(t, h.ThrottleWithPing(c, 1, 10, true, &started, time.Second, zap.NewNop()))
			} else {
				_, err := h.AcquireWithWait(c, 1, 10, true, &started, 50*time.Millisecond, zap.NewNop())
				require.Error(t, err)
			}
			require.True(t, started)
			require.Contains(t, w.Body.String(), string(tc.want))
			if tc.want == SSEPingFormatComment {
				require.NotContains(t, w.Body.String(), `"ping"`)
			}
		})
	}

	t.Run("disabled", func(t *testing.T) {
		for _, h := range []*UserMsgQueueHelper{
			newHelper(SSEPingFormatNone, 5*time.Millisecond),
			newHelper(SSEPingFormatClaude, 0),
		} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			started := false
			require.NoError(t, h.ThrottleWithPing(c, 1, 10, true, &started, time.Second, zap.NewNop()))
			require.False(t, started)
			require.Empty(t, w.Body.String())
		}
	})
}

func TestGatewayOpenAIWaitPing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(1)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	gatewayService := service.NewGatewayService(
		nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	apiKey := &service.APIKey{
		ID: 2, UserID: 3, GroupID: &groupID, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 3, Concurrency: 1, Balance: 100},
	}

	for _, tc := range []struct {
		name      string
		path      string
		body      string
		call      func(*GatewayHandler, *gin.Context)
		wantPing  bool
		wantError string
	}{
		{
			name:      "chat completions stream",
			path:      "/v1/chat/completions",
			body:      `{"model":"claude-test","messages":[{"role":"user","content":"hi"}],"stream":true}`,
			call:      (*GatewayHandler).ChatCompletions,
			wantPing:  true,
			wantError: `"error":`,
		},
		{
			name:      "responses stream",
			path:      "/v1/responses",
			body:      `{"model":"claude-test","input":"hi","stream":true}`,
			call:      (*GatewayHandler).Responses,
			wantPing:  true,
			wantError: "event: response.failed",
		},
		{
			name:     "chat completions non-streaming",
			path:     "/v1/chat/completions",
			body:     `{"model":"claude-test","messages":[{"role":"user","content":"hi"}],"stream":false}`,
			call:     (*GatewayHandler).ChatCompletions,
			wantPing: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &GatewayHandler{
				gatewayService:     gatewayService,
				concurrencyHelper:  NewConcurrencyHelper(service.NewConcurrencyService(&helperConcurrencyCacheStub{waitAllowed: true}), SSEPingFormatClaude, 5*time.Millisecond),
				maxAccountSwitches: 1,
				cfg:                cfg,
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			ctx = context.WithValue(ctx, ctxkey.Group, group)
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			c.Request = req
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 1})

			tc.call(h, c)

			body := w.Body.String()
			require.NotContains(t, body, `"ping"`)
			if tc.wantPing {
				require.Contains(t, body, string(SSEPingFormatComment))
				require.Contains(t, body, tc.wantError)
			} else {
				require.NotContains(t, body, string(SSEPingFormatComment))
			}
		})
	}
}

// pingedUserSlotCache grants the user slot once a queue ping has been written.
type pingedUserSlotCache struct {
	helperConcurrencyCacheStub
	rec *httptest.ResponseRecorder
}

func (s *pingedUserSlotCache) AcquireUserSlot(context.Context, int64, int, string) (bool, error) {
	return s.rec.Body.Len() > 0, nil
}

func TestGatewayMessagesErrorAfterQueuePing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(1)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	account := &service.Account{
		ID: 4, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
		Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{AccountID: 4, GroupID: groupID}},
		Credentials: map[string]any{"api_key": "test-key"},
	}
	apiKey := &service.APIKey{
		ID: 2, UserID: 3, GroupID: &groupID, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 3, Concurrency: 1, Balance: 100},
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	settings := service.NewSettingService(&staticHandlerSettingRepo{values: map[string]string{
		service.SettingKeyBetaPolicySettings: `{"rules":[{"beta_token":"blocked-beta","action":"block","scope":"all","error_message":"\u001b[31mask <admin> & retry"}]}`,
	}}, cfg)

	for _, tc := range []struct {
		name        string
		accounts    []*service.Account
		beta        string
		thinking    string
		wantType    string
		wantMessage string
	}{
		{"no available accounts", nil, "", "adaptive", "api_error", "No available accounts: "},
		{"unsupported settings", []*service.Account{account}, "", "disabled", "invalid_request_error", "claude-opus-5-5 requires adaptive thinking; omit thinking or use thinking.type=adaptive and output_config.effort"},
		{"blocked beta", []*service.Account{account}, "blocked-beta", "adaptive", "invalid_request_error", "\x1b[31mask <admin> & retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h := &GatewayHandler{
				gatewayService: service.NewGatewayService(
					nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, nil, cfg,
					service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: tc.accounts}, nil, nil, nil, nil),
					nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil,
				),
				billingCacheService: billing,
				concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&pingedUserSlotCache{
					helperConcurrencyCacheStub: helperConcurrencyCacheStub{waitAllowed: true}, rec: rec,
				}), SSEPingFormatClaude, 5*time.Millisecond),
				maxAccountSwitches: 1,
				cfg:                cfg,
			}
			c, _ := gin.CreateTestContext(rec)
			body := `{"model":"claude-opus-5-5","max_tokens":64,"stream":true,"thinking":{"type":"` + tc.thinking + `"},"messages":[{"role":"user","content":"hi"}]}`
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
			c.Request.Header.Set("anthropic-beta", tc.beta)
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 1})

			h.Messages(c)

			require.Equal(t, http.StatusOK, rec.Code)
			frames := strings.Split(strings.ReplaceAll(rec.Body.String(), string(SSEPingFormatClaude), ""), "\n\n")
			require.Len(t, frames, 2, "want one complete frame after the pings: %q", rec.Body.String())
			require.Empty(t, frames[1])
			event, data, _ := strings.Cut(frames[0], "\n")
			require.Equal(t, "error", strings.TrimSpace(strings.TrimPrefix(event, "event:")), rec.Body.String())
			payload := strings.TrimPrefix(data, "data:")
			require.True(t, gjson.Valid(payload), payload)
			require.NotContains(t, payload, `\u003c`)
			require.Equal(t, "error", gjson.Get(payload, "type").String())
			require.Equal(t, tc.wantType, gjson.Get(payload, "error.type").String())
			require.Contains(t, gjson.Get(payload, "error.message").String(), tc.wantMessage)
		})
	}
}

func TestGatewayMessagesFailoverExhaustedErrorType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(1)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	account := &service.Account{
		ID: 4, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
		Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{AccountID: 4, GroupID: groupID}},
		Credentials: map[string]any{"api_key": "test-key", "pool_mode": true, "pool_mode_retry_count": 0},
		Extra:       map[string]any{"anthropic_passthrough": true},
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)

	for _, tc := range []struct {
		name     string
		pinged   bool
		upstream cutStreamUpstream
		wantType string
		opsType  string
	}{
		{"server error", false, cutStreamUpstream{status: http.StatusBadGateway}, "upstream_error", "upstream_error"},
		{"server error after a ping", true, cutStreamUpstream{status: http.StatusBadGateway}, "api_error", "upstream_error"},
		{"connection reset after a ping", true, cutStreamUpstream{}, "api_error", "upstream_error"},
		{"rate limit after a ping", true, cutStreamUpstream{status: http.StatusTooManyRequests}, "rate_limit_error", "rate_limit_error"},
		{"overloaded after a ping", true, cutStreamUpstream{status: 529}, "overloaded_error", "overloaded_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupOpsErrorLogTestQueue(t, 2)
			rec := httptest.NewRecorder()
			var slots service.ConcurrencyCache = &fakeConcurrencyCache{}
			if tc.pinged {
				slots = &pingedUserSlotCache{helperConcurrencyCacheStub: helperConcurrencyCacheStub{waitAllowed: true, accountSeq: []bool{true}}, rec: rec}
			}
			h := &GatewayHandler{
				gatewayService: service.NewGatewayService(
					nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, nil, cfg,
					service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, nil),
					nil, nil, nil, nil, nil, &tc.upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				),
				billingCacheService: billing, cfg: cfg, maxAccountSwitches: 1,
				concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(slots), SSEPingFormatClaude, 5*time.Millisecond),
			}
			router := gin.New()
			router.Use(OpsErrorLoggerMiddleware(service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)))
			router.POST("/v1/messages", func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 2, UserID: 3, GroupID: &groupID, Group: group, User: &service.User{ID: 3, Concurrency: 1, Balance: 100}})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 3, Concurrency: 1})
				h.Messages(c)
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))

			router.ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group)))

			payload := rec.Body.String()
			if tc.pinged {
				_, data, found := strings.Cut(payload, "event: error\ndata: ")
				require.True(t, found, payload)
				payload = data
			} else {
				require.Equal(t, http.StatusBadGateway, rec.Code)
			}
			require.Equal(t, tc.wantType, gjson.Get(payload, "error.type").String(), rec.Body.String())
			require.Len(t, opsErrorLogQueue, 1)
			entry := (<-opsErrorLogQueue).entry
			require.Equal(t, tc.opsType, entry.ErrorType)
			require.Equal(t, "upstream", entry.ErrorPhase)
		})
	}
}

func TestHandleCCFailoverExhaustedAfterQueueHeartbeat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("queue heartbeat only", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Header("Content-Type", "text/event-stream")
		written, err := c.Writer.Write([]byte(SSEPingFormatComment))
		require.NoError(t, err)
		recordGatewayStreamHeartbeat(c, written)

		(&GatewayHandler{}).handleCCFailoverExhausted(c, &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}, true)

		require.Contains(t, w.Body.String(), string(SSEPingFormatComment))
		require.Contains(t, w.Body.String(), `data: {"type":"error",`)
	})

	t.Run("queue heartbeat plus service keepalive", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Header("Content-Type", "text/event-stream")
		written, err := c.Writer.Write([]byte(SSEPingFormatComment))
		require.NoError(t, err)
		recordGatewayStreamHeartbeat(c, written)

		service.MarkOpenAICompactClientStream(c)
		stop := service.StartOpenAICompactSSEKeepalive(c, 5*time.Millisecond)
		require.Eventually(t, func() bool { return c.Writer.Size() > written }, time.Second, 5*time.Millisecond)
		stop()
		require.Greater(t, w.Body.Len(), written)

		require.True(t, gatewayStreamHasOnlyHeartbeats(c))
		(&GatewayHandler{}).handleCCFailoverExhausted(c, &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}, true)
		require.Contains(t, w.Body.String(), `data: {"type":"error",`)
	})

	t.Run("after body written", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Header("Content-Type", "text/event-stream")
		written, err := c.Writer.Write([]byte(SSEPingFormatComment))
		require.NoError(t, err)
		recordGatewayStreamHeartbeat(c, written)
		_, err = c.Writer.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		require.NoError(t, err)

		(&GatewayHandler{}).handleCCFailoverExhausted(c, &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}, true)
		require.NotContains(t, w.Body.String(), `"error":`)
	})

	t.Run("queue heartbeat excluded from OpenAI keepalive adjusted written size and messages fallback", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Header("Content-Type", "text/event-stream")
		written, err := c.Writer.Write([]byte(SSEPingFormatClaude))
		require.NoError(t, err)
		recordGatewayStreamHeartbeat(c, written)

		require.Equal(t, -1, service.OpenAICompactKeepaliveAdjustedWrittenSize(c))
		require.True(t, gatewayStreamHasOnlyHeartbeats(c))

		// OpenAI Messages fallback must still emit an SSE error event after queue heartbeat only.
		h := &OpenAIGatewayHandler{}
		require.True(t, h.ensureAnthropicErrorResponse(c, true))
		require.Contains(t, w.Body.String(), "event: error\n")
		require.Contains(t, w.Body.String(), `"Upstream request failed"`)
	})

	t.Run("responses failover exhausted emits response.failed after OpenAI keepalive only", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Header("Content-Type", "text/event-stream")
		written, err := c.Writer.Write([]byte(": keepalive\n\n"))
		require.NoError(t, err)
		service.RecordOpenAIStreamKeepaliveBytes(c, written)

		require.True(t, gatewayStreamHasOnlyHeartbeats(c))
		(&GatewayHandler{}).handleResponsesFailoverExhausted(c, &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}, true)
		require.Contains(t, w.Body.String(), "event: response.failed\n")
		require.Contains(t, w.Body.String(), "All available accounts exhausted")
	})
}
