//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCloseOpenAIWSFailoverExhausted_ReportsUnavailableModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const planGated = "The 'gpt-5.4' model is not supported when using Codex with a ChatGPT account."
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		wantMessage string
	}{
		{name: "model unavailable", status: http.StatusBadRequest, wantMessage: planGated,
			body: `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"model_not_found","message":"` + planGated + `"}}`},
		{name: "account rejected", status: http.StatusUnauthorized,
			body: `{"error":{"code":"token_revoked","message":"private account detail"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = r
				closeOpenAIWSFailoverExhausted(c, conn, &service.UpstreamFailoverError{StatusCode: tc.status, ResponseBody: []byte(tc.body)})
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = client.CloseNow() }()
			if tc.wantMessage != "" {
				_, event, readErr := client.Read(ctx)
				require.NoError(t, readErr)
				require.Equal(t, "error", gjson.GetBytes(event, "type").String())
				require.Equal(t, int64(http.StatusBadRequest), gjson.GetBytes(event, "status").Int())
				require.Equal(t, tc.wantMessage, gjson.GetBytes(event, "error.message").String())
			}
			_, _, err = client.Read(ctx)
			require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(err))
			require.NotContains(t, err.Error(), "private account detail")
		})
	}
}

type planGatedAccountRepo struct {
	openAIWSFailoverHandlerAccountRepoStub
}

func (r *planGatedAccountRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	return nil
}

func (r *planGatedAccountRepo) ListModelAvailabilityCandidates(context.Context, *int64, []string, bool) ([]service.Account, error) {
	return r.accounts, nil
}

// newPlanGatedWSClient connects a client to a gateway that serves accounts.
func newPlanGatedWSClient(t *testing.T, accounts ...service.Account) (context.Context, *coderws.Conn) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	groupID := int64(4301)
	repo := &planGatedAccountRepo{openAIWSFailoverHandlerAccountRepoStub{accounts: accounts}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(
		repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil),
		service.NewRateLimitService(repo, nil, cfg, nil, nil), billing, nil, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	slots := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := &OpenAIGatewayHandler{
		gatewayService: gateway, billingCacheService: billing, apiKeyService: &service.APIKeyService{},
		concurrencyHelper:  NewConcurrencyHelper(service.NewConcurrencyService(slots), SSEPingFormatNone, time.Second),
		maxAccountSwitches: 3,
	}
	apiKey := &service.APIKey{
		ID: 1811, GroupID: &groupID, User: &service.User{ID: 1711, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive},
	}
	router := gin.New()
	router.GET("/openai/v1/responses", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		h.ResponsesWebSocket(c)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/openai/v1/responses", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.CloseNow() })
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(planGatedWSRequest)))
	return ctx, client
}

const planGatedWSRequest = `{"type":"response.create","model":"gpt-5.4","input":[{"type":"message","role":"user","content":"hi"}]}`

// Once every account cooled down because its plan lacks the model, later
// connections must get the reason instead of a retryable close.
func TestOpenAIResponsesWebSocket_ReportsUnavailableModelWhileAccountsCoolDown(t *testing.T) {
	ctx, client := newPlanGatedWSClient(t, service.Account{
		ID: 9911, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"access_token": "synthetic"},
		Extra: map[string]any{
			"openai_oauth_responses_websockets_v2_enabled": true,
			"openai_oauth_responses_websockets_v2_mode":    service.OpenAIWSIngressModeCtxPool,
			"model_rate_limits": map[string]any{"gpt-5.4": map[string]any{
				"reason":              "upstream_400_codex_plan_gated_model",
				"rate_limit_reset_at": time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339),
			}},
		},
	})
	_, event, err := client.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "error", gjson.GetBytes(event, "type").String())
	require.Equal(t, int64(http.StatusBadRequest), gjson.GetBytes(event, "status").Int())
	require.Equal(t, "model_not_found", gjson.GetBytes(event, "error.code").String())
	_, _, err = client.Read(ctx)
	require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(err))
}

// A later turn cannot be replayed by the gateway. The client must be told to
// reconnect, not that the request failed: another account may serve it.
func TestOpenAIResponsesWebSocket_LaterTurnAccountFailureAsksForReconnect(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for _, reply := range []string{
			`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.4","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`,
			`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"model_not_found","message":"The 'gpt-5.4' model is not supported when using Codex with a ChatGPT account."}}`,
		} {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(reply))
		}
		_, _, _ = conn.Read(r.Context())
	}))
	defer upstream.Close()
	ctx, client := newPlanGatedWSClient(t, service.Account{
		ID: 9912, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic", "base_url": upstream.URL},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": true,
			"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModeCtxPool,
		},
	})
	_, event, err := client.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(planGatedWSRequest)))
	_, event, err = client.Read(ctx)
	require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(err), "event=%s", event)
}
