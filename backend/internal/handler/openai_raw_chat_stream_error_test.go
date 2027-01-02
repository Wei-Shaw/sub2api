//go:build unit

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type rawChatStreamResult struct {
	body  string
	ops   []*service.OpsInsertErrorLogInput
	usage int
}

func serveRawChatStream(t *testing.T, stream string) rawChatStreamResult {
	t.Helper()
	return serveRawChatRequest(t, stream, 0, 0)
}

// serveRawChatRequest fails the first account with failFirst and skips monitoring of upstream errors with skipStatus, if these are set.
func serveRawChatRequest(t *testing.T, stream string, failFirst, skipStatus int) rawChatStreamResult {
	t.Helper()
	setupOpsErrorLogTestQueue(t, 4)
	gin.SetMode(gin.TestMode)
	accounts := preContentAccounts(2)
	for i := range accounts {
		accounts[i].Extra = map[string]any{"openai_responses_supported": false}
	}
	upstream := &preContentFailoverUpstream{respond: func(call int) (*http.Response, error) {
		if call == 1 && failFirst != 0 {
			return &http.Response{StatusCode: failFirst, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"first account down"}}`))}, nil
		}
		return preContentSSEResponse(io.NopCloser(strings.NewReader(stream))), nil
	}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	usage := &compositePoolUsageLogRepo{}
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	repo := &preContentFailoverAccountRepo{&grokCredentialHandlerRepo{accounts: accounts, missingOnGet: map[int64]bool{}}}
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil,
		billingCache, upstream, service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(&fakeConcurrencyCache{}), billingCache, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	h.errorPassthroughService = service.NewErrorPassthroughService(&errorPassthroughRepoStub{rules: []*model.ErrorPassthroughRule{{
		ID: 1, Enabled: skipStatus != 0, ErrorCodes: []int{skipStatus}, MatchMode: model.MatchModeAny, PassthroughCode: true, PassthroughBody: true, SkipMonitoring: true,
	}}}, nil)

	groupID := int64(9101)
	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)))
	router.POST("/v1/chat/completions", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 9102, GroupID: &groupID, User: &service.User{ID: 9103, Status: service.StatusActive},
			Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9103, Concurrency: 1})
		h.ChatCompletions(c)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	result := rawChatStreamResult{body: rec.Body.String(), usage: len(usage.snapshot())}
	for OpsErrorLogQueueLength() > int64(len(result.ops)) {
		result.ops = append(result.ops, (<-opsErrorLogQueue).entry)
	}
	return result
}

func TestRawChatStreamErrorReachesClientOnce(t *testing.T) {
	const (
		text   = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n"
		finish = "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
		usage  = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\n"
		done   = "data: [DONE]\n\n"
	)
	for name, tt := range map[string]struct{ upstreamError, message string }{
		"object":    {`{"type":"rate_limit_error","message":"Concurrency limit exceeded"}`, "Concurrency limit exceeded"},
		"string":    {`"engine died"`, "engine died"},
		"code only": {`{"code":"context_length_exceeded"}`, "context_length_exceeded"},
	} {
		chunk := "data: {\"error\":" + tt.upstreamError + "}\n\n"
		for ending, stream := range map[string]string{
			"first": chunk, "after text": text + chunk, "then done": text + chunk + done, "after usage": text + usage + chunk, "after finish": text + finish + chunk,
		} {
			t.Run(name+"/"+ending, func(t *testing.T) {
				got := serveRawChatStream(t, stream)
				require.Equal(t, stream, got.body)
				require.Equal(t, 1, got.usage)
				require.Len(t, got.ops, 1)
				require.Equal(t, http.StatusBadGateway, got.ops[0].StatusCode)
				require.Equal(t, tt.message, got.ops[0].ErrorMessage)
			})
		}
	}

	// Ops reads these from the stream itself and keeps its own reading.
	for name, chunk := range map[string]string{
		"error event": "event: error\ndata: {\"error\":{\"type\":\"invalid_request_error\",\"message\":\"too long\"}}\n\n",
		"error type":  "data: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"too long\"}}\n\n",
	} {
		for ending, stream := range map[string]string{"closed": text + chunk, "then done": text + chunk + done} {
			t.Run(name+"/"+ending, func(t *testing.T) {
				got := serveRawChatStream(t, stream)
				require.Equal(t, stream, got.body)
				require.Len(t, got.ops, 1)
				require.Equal(t, http.StatusBadRequest, got.ops[0].StatusCode)
				require.Equal(t, "client", got.ops[0].ErrorOwner)
				require.Equal(t, "too long", got.ops[0].ErrorMessage)
			})
		}
	}
	t.Run("too long for ops to read", func(t *testing.T) {
		stream := text + "data: {\"type\":\"error\",\"error\":{\"message\":\"engine died\"},\"trace\":\"" + strings.Repeat("x", 16*1024) + "\"}\n\n"
		got := serveRawChatStream(t, stream)
		require.Equal(t, stream, got.body)
		require.Len(t, got.ops, 1)
		require.Equal(t, "engine died", got.ops[0].ErrorMessage)
	})
	for name, tt := range map[string]struct {
		message               string
		failFirst, skipStatus int
		account               int64
		wantRows              int
	}{
		"after another account":                 {"The engine stopped", 500, 0, 9202, 1},
		"after another account that is skipped": {"The engine stopped", 500, 500, 9202, 1},
		"skipped itself":                        {"The engine stopped", 0, 502, 9201, 0},
		"worded like a local limit":             {"Concurrency limit exceeded", 0, 0, 9201, 1},
	} {
		for ending, end := range map[string]string{"closed": "", "then done": done} {
			t.Run("attribution "+name+"/"+ending, func(t *testing.T) {
				stream := text + "data: {\"error\":{\"message\":\"" + tt.message + "\"}}\n\n" + end
				got := serveRawChatRequest(t, stream, tt.failFirst, tt.skipStatus)
				require.Equal(t, stream, got.body)
				require.Len(t, got.ops, tt.wantRows)
				for _, row := range got.ops {
					require.Equal(t, "provider", row.ErrorOwner)
					require.False(t, row.IsBusinessLimited)
					require.Equal(t, tt.account, *row.AccountID)
					require.Equal(t, http.StatusBadGateway, *row.UpstreamStatusCode)
					require.Equal(t, tt.message, *row.UpstreamErrorMessage)
					require.Contains(t, *row.UpstreamErrorsJSON, tt.message)
				}
			})
		}
	}
	for _, value := range []string{"null", "{}", "\"\"", "{\"message\":\"\",\"code\":0}", "{\"message\":\"\",\"code\":\"  \"}"} {
		t.Run("empty "+value, func(t *testing.T) {
			stream := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"answer\"}}],\"error\":" + value + "}\n\n" + done
			got := serveRawChatStream(t, stream)
			require.Equal(t, stream, got.body)
			require.Empty(t, got.ops)
		})
	}
}
