//go:build unit

package handler

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type geminiGroupAntigravityAccountRepo struct {
	cachedBillingAccountRepo
}

func (*geminiGroupAntigravityAccountRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	return nil
}

// geminiGroupAntigravitySlotCache makes the first try for a user slot fail, so
// a streaming request gets pings while it waits.
type geminiGroupAntigravitySlotCache struct {
	fakeConcurrencyCache
	busy bool
}

func (c *geminiGroupAntigravitySlotCache) AcquireUserSlot(context.Context, int64, int, string) (bool, error) {
	busy := c.busy
	c.busy = false
	return !busy, nil
}

type geminiGroupAntigravityOptions struct {
	model      string
	fields     string
	bound      int64
	stream     bool
	profitGate bool
	waitSlot   bool
}

type geminiGroupAntigravityRun struct {
	rec      *httptest.ResponseRecorder
	upstream *geminiResponsesHandlerUpstreamStub
	usage    *cachedBillingUsageRepo
	bound    int64
}

func geminiGroupAntigravityOAuth(id int64) *service.Account {
	rate := 0.1
	return &service.Account{
		ID: id, Name: "agy", Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 5, Priority: int(id), RateMultiplier: &rate,
		Credentials: map[string]any{"access_token": "tok", "project_id": "proj-test"},
		Extra:       map[string]any{"mixed_scheduling": true},
	}
}

func serveGeminiGroupMessages(t *testing.T, accounts []*service.Account, opts geminiGroupAntigravityOptions, respond func(int, *http.Request, []byte) *http.Response) geminiGroupAntigravityRun {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Gateway.MaxLineSize = 1024 * 1024
	groupID := int64(9900)
	group := &service.Group{
		ID: groupID, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive, RateMultiplier: 1,
		ProfitControlEnabled: opts.profitGate, ProfitMinMargin: 0.5, AllowImageGeneration: true,
	}
	byID := make(map[int64]*service.Account, len(accounts))
	for _, account := range accounts {
		account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: groupID}}
		byID[account.ID] = account
	}

	upstream := &geminiResponsesHandlerUpstreamStub{respond: respond}
	usage := &cachedBillingUsageRepo{}
	userRepo := &cachedBillingUserRepo{balance: 100}
	accountRepo := &geminiGroupAntigravityAccountRepo{cachedBillingAccountRepo: cachedBillingAccountRepo{accounts: byID}}
	cache := &stickyRollbackTestCache{stickyWritebackCache: stickyWritebackCache{accountID: opts.bound}}
	billingCache := service.NewBillingCacheService(nil, userRepo, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
	h := &GatewayHandler{
		gatewayService: service.NewGatewayService(accountRepo, &fakeGroupRepo{group: group}, usage, nil, userRepo, nil, nil, cache, cfg, snapshot, nil,
			service.NewBillingService(cfg, nil), nil, billingCache, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil),
		antigravityGatewayService: service.NewAntigravityGatewayService(accountRepo, cache, snapshot, service.NewAntigravityTokenProvider(accountRepo, nil, nil), nil, upstream,
			service.NewSettingService(&geminiSignatureSettingRepoStub{}, cfg), nil),
		billingCacheService:      billingCache,
		concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(&geminiGroupAntigravitySlotCache{busy: opts.waitSlot}), SSEPingFormatClaude, 10*time.Millisecond),
		maxAccountSwitchesGemini: 3,
		cfg:                      cfg,
	}

	if opts.model == "" {
		opts.model = "gemini-2.5-flash"
	}
	body := `{"model":"` + opts.model + `","max_tokens":64,"system":"be brief","messages":[{"role":"user","content":"hi there"}]` + opts.fields
	if opts.stream {
		body += `,"stream":true`
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body+"}"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: 9901, UserID: 9902, GroupID: &groupID, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 9902, Concurrency: 10, Balance: 100},
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9902, Concurrency: 10})
	h.Messages(c)
	return geminiGroupAntigravityRun{rec: rec, upstream: upstream, usage: usage, bound: cache.accountID}
}

func geminiGroupAntigravityResponse(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func geminiGroupAntigravitySent(t *testing.T, raw []byte) gjson.Result {
	t.Helper()
	if bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		require.NoError(t, err)
		raw, err = io.ReadAll(reader)
		require.NoError(t, err)
	}
	return gjson.ParseBytes(raw)
}

const geminiGroupAntigravityStream = "data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":12,\"candidatesTokenCount\":5}}}\n\n"

func TestGatewayMessagesGeminiGroupAntigravityOAuth(t *testing.T) {
	for _, stream := range []bool{false, true} {
		run := serveGeminiGroupMessages(t, []*service.Account{geminiGroupAntigravityOAuth(1)}, geminiGroupAntigravityOptions{stream: stream}, func(int, *http.Request, []byte) *http.Response {
			return geminiGroupAntigravityResponse(http.StatusOK, "text/event-stream", geminiGroupAntigravityStream)
		})

		require.Equal(t, http.StatusOK, run.rec.Code, run.rec.Body.String())
		require.Len(t, run.upstream.bodies, 1)
		sent := geminiGroupAntigravitySent(t, run.upstream.bodies[0])
		require.Equal(t, "hi there", sent.Get("request.contents.0.parts.0.text").String(), sent.Raw)
		require.False(t, sent.Get("request.messages").Exists(), sent.Raw)

		if stream {
			require.Contains(t, run.rec.Body.String(), "event: message_start")
			require.Contains(t, run.rec.Body.String(), `"text":"hello"`)
			require.Contains(t, run.rec.Body.String(), "event: message_stop")
		} else {
			reply := gjson.ParseBytes(run.rec.Body.Bytes())
			require.Equal(t, "message", reply.Get("type").String(), reply.Raw)
			require.Equal(t, "hello", reply.Get("content.0.text").String(), reply.Raw)
		}

		require.Len(t, run.usage.logs, 1)
		require.Equal(t, 12, run.usage.logs[0].InputTokens)
		require.Equal(t, 5, run.usage.logs[0].OutputTokens)
		require.Equal(t, stream, run.usage.logs[0].Stream)
	}
}

func TestGatewayMessagesGeminiGroupAntigravityImageModelIsUnchanged(t *testing.T) {
	const imageModel = "gemini-3.1-flash-image"
	for _, tt := range []struct {
		name       string
		model      string
		fields     string
		wantModel  string
		wantImages int
	}{
		{name: "image model", model: imageModel, wantModel: imageModel, wantImages: 1},
		{name: "alias", model: "my-image", wantModel: imageModel, wantImages: 1},
		{name: "low level mapped to it, Claude thinking off", model: "gemini-3.8-flash", fields: `,"thinking":{"type":"disabled"}`, wantModel: "gemini-3.8-flash-high"},
		{name: "low level mapped to it, Claude budget", model: "gemini-3.8-flash", fields: `,"thinking":{"type":"enabled","budget_tokens":1024}`, wantModel: "gemini-3.8-flash-high"},
		{name: "low level mapped to it, Gemini level", model: "gemini-3.8-flash", fields: `,"generationConfig":{"thinkingConfig":{"thinkingLevel":"low"}}`, wantModel: imageModel, wantImages: 1},
		{name: "xhigh level mapped to it, Gemini level", model: "gemini-4-neon", fields: `,"generationConfig":{"thinkingConfig":{"thinkingLevel":"xhigh"}}`, wantModel: imageModel, wantImages: 1},
	} {
		for _, stream := range []bool{false, true} {
			account := geminiGroupAntigravityOAuth(1)
			account.Credentials["model_mapping"] = map[string]any{
				imageModel: imageModel, "my-image": imageModel,
				"gemini-3.8-flash": "gemini-3.8-flash", "gemini-3.8-flash-high": "gemini-3.8-flash-high", "gemini-3.8-flash-low": imageModel,
				"gemini-4-neon": "gemini-4-neon", "gemini-4-neon-high": "gemini-4-neon-high", "gemini-4-neon-xhigh": imageModel,
			}
			run := serveGeminiGroupMessages(t, []*service.Account{account}, geminiGroupAntigravityOptions{model: tt.model, fields: tt.fields, stream: stream}, func(int, *http.Request, []byte) *http.Response {
				return geminiGroupAntigravityResponse(http.StatusOK, "text/event-stream", geminiGroupAntigravityStream)
			})

			require.Equal(t, http.StatusOK, run.rec.Code, run.rec.Body.String())
			require.Len(t, run.upstream.bodies, 1)
			sent := geminiGroupAntigravitySent(t, run.upstream.bodies[0])
			require.Equal(t, tt.wantModel, sent.Get("model").String(), "%s: %s", tt.name, sent.Raw)
			require.Equal(t, "hi there", sent.Get("request.messages.0.content").String(), sent.Raw)
			require.False(t, sent.Get("request.contents").Exists(), sent.Raw)
			require.Len(t, run.usage.logs, 1)
			require.Equal(t, tt.wantImages, run.usage.logs[0].ImageCount, tt.name)
			if tt.wantImages > 0 {
				require.NotNil(t, run.usage.logs[0].BillingMode)
				require.Equal(t, string(service.BillingModeImage), *run.usage.logs[0].BillingMode)
				require.Positive(t, run.usage.logs[0].TotalCost)
			}
		}
	}
}

func TestGatewayMessagesGeminiGroupAntigravityRejectedRequest(t *testing.T) {
	for upstream, want := range map[string]string{"Prompt is too long": "Prompt is too long", "Bad schema": "Invalid request"} {
		for _, opts := range []geminiGroupAntigravityOptions{{}, {stream: true}, {stream: true, waitSlot: true}} {
			run := serveGeminiGroupMessages(t, []*service.Account{geminiGroupAntigravityOAuth(1)}, opts, func(int, *http.Request, []byte) *http.Response {
				return geminiGroupAntigravityResponse(http.StatusBadRequest, "application/json", `{"error":{"code":400,"message":"`+upstream+`","status":"INVALID_ARGUMENT"}}`)
			})

			wantBody := `{"error":{"message":"` + want + `","type":"invalid_request_error"},"type":"error"}`
			require.Empty(t, run.usage.logs)
			if !opts.waitSlot {
				require.Equal(t, http.StatusBadRequest, run.rec.Code)
				require.Equal(t, wantBody, run.rec.Body.String())
				continue
			}
			require.Contains(t, run.rec.Body.String(), `{"type": "ping"}`)
			require.Equal(t, 1, strings.Count(run.rec.Body.String(), "event: error"), run.rec.Body.String())
			require.True(t, strings.HasSuffix(run.rec.Body.String(), "event: error\ndata: "+wantBody+"\n\n"), run.rec.Body.String())
		}
	}
}

func TestGatewayMessagesGeminiGroupAntigravityFailoverMovesStickySession(t *testing.T) {
	const limited = `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"quota","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"model":"gemini-2.5-flash"}},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"600s"}]}}`
	for _, stream := range []bool{false, true} {
		for _, profitGate := range []bool{false, true} {
			first, second := geminiGroupAntigravityOAuth(1), geminiGroupAntigravityOAuth(2)
			run := serveGeminiGroupMessages(t, []*service.Account{first, second}, geminiGroupAntigravityOptions{bound: first.ID, stream: stream, profitGate: profitGate}, func(call int, _ *http.Request, _ []byte) *http.Response {
				if call == 0 {
					return geminiGroupAntigravityResponse(http.StatusTooManyRequests, "application/json", limited)
				}
				return geminiGroupAntigravityResponse(http.StatusOK, "text/event-stream", geminiGroupAntigravityStream)
			})

			require.Equal(t, http.StatusOK, run.rec.Code, run.rec.Body.String())
			require.Contains(t, run.rec.Body.String(), `"type":"message"`)
			require.Len(t, run.upstream.bodies, 2)
			require.Equal(t, second.ID, run.bound, "profit gate %v", profitGate)
			require.Len(t, run.usage.logs, 1)
			require.Equal(t, 12, run.usage.logs[0].CacheReadTokens, "a session moved off its account is billed as cache reads")
		}
	}
}
