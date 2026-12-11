package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

// newOpenAIWSUserSlotTestServer starts a WebSocket gateway in front of one
// upstream account. userSlotFree decides every user slot acquisition attempt;
// the account slot is always free. The returned counter reports how many
// messages reached the upstream.
func newOpenAIWSUserSlotTestServer(t *testing.T, userSlotFree func(attempt int32) bool) (string, *atomic.Int32) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	var upstreamMessages atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			_, _, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			turn := upstreamMessages.Add(1)
			completed := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_slot_wait_%d","model":"gpt-5.1","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`, turn)
			if err := conn.Write(r.Context(), coderws.MessageText, []byte(completed)); err != nil {
				return
			}
		}
	}))
	t.Cleanup(upstream.Close)

	groupID := int64(4301)
	accounts := []service.Account{{
		ID:          9951,
		Name:        "openai-ws-slot-wait",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 5,
		Priority:    1,
		Credentials: map[string]any{
			"api_key":  "sk-slot-wait",
			"base_url": upstream.URL,
		},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": true,
			"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModeCtxPool,
		},
	}}

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	accountRepo := &openAIWSFailoverHandlerAccountRepoStub{accounts: accounts}
	rateLimitSvc := service.NewRateLimitService(accountRepo, nil, cfg, nil, nil)
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayService(
		accountRepo, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), rateLimitSvc, billingCacheSvc, nil,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)

	var userAttempts atomic.Int32
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(ctx context.Context, userID int64, maxConcurrency int, requestID string) (bool, error) {
			return userSlotFree(userAttempts.Add(1)), nil
		},
		acquireAccountSlotFn: func(ctx context.Context, accountID int64, maxConcurrency int, requestID string) (bool, error) {
			return true, nil
		},
	}
	h := &OpenAIGatewayHandler{
		gatewayService:      gatewaySvc,
		billingCacheService: billingCacheSvc,
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
		maxAccountSwitches:  1,
	}

	apiKey := &service.APIKey{
		ID:      1951,
		GroupID: &groupID,
		User:    &service.User{ID: 1851, Status: service.StatusActive},
		Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive},
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
	})
	router.GET("/openai/v1/responses", h.ResponsesWebSocket)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	return "ws" + strings.TrimPrefix(server.URL, "http") + "/openai/v1/responses", &upstreamMessages
}

func dialOpenAIWSUserSlotTestClient(t *testing.T, url string) *coderws.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, url, &coderws.DialOptions{CompressionMode: coderws.CompressionContextTakeover})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func writeOpenAIWSUserSlotTestMessage(t *testing.T, conn *coderws.Conn, message string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(message)))
}

func readOpenAIWSUserSlotTestEvent(conn *coderws.Conn) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, event, err := conn.Read(ctx)
	return event, err
}

func TestOpenAIResponsesWebSocket_WaitsForUserSlotOnEveryTurn(t *testing.T) {
	// Attempts 1-2 find the user at the limit, attempt 3 admits the first turn.
	// The second turn re-acquires its slot: attempt 4 is busy, attempt 5 admits it.
	url, upstreamMessages := newOpenAIWSUserSlotTestServer(t, func(attempt int32) bool {
		return attempt == 3 || attempt >= 5
	})
	conn := dialOpenAIWSUserSlotTestClient(t, url)

	writeOpenAIWSUserSlotTestMessage(t, conn, `{"type":"response.create","model":"gpt-5.1","input":[{"role":"user","content":"first"}]}`)
	event, err := readOpenAIWSUserSlotTestEvent(conn)
	require.NoError(t, err, "a busy user slot must queue the turn instead of closing the connection")
	require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
	require.Equal(t, "resp_slot_wait_1", gjson.GetBytes(event, "response.id").String())

	writeOpenAIWSUserSlotTestMessage(t, conn, `{"type":"response.create","model":"gpt-5.1","previous_response_id":"resp_slot_wait_1","input":[{"role":"user","content":"second"}]}`)
	event, err = readOpenAIWSUserSlotTestEvent(conn)
	require.NoError(t, err, "a later turn must also queue for its slot on the same connection")
	require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
	require.Equal(t, "resp_slot_wait_2", gjson.GetBytes(event, "response.id").String())

	require.Equal(t, int32(2), upstreamMessages.Load())
}

func TestOpenAIResponsesWebSocket_ClosesWhenUserSlotWaitTimesOut(t *testing.T) {
	previousWait := openAIWSUserSlotWait
	openAIWSUserSlotWait = 300 * time.Millisecond
	t.Cleanup(func() { openAIWSUserSlotWait = previousWait })

	url, upstreamMessages := newOpenAIWSUserSlotTestServer(t, func(int32) bool { return false })
	conn := dialOpenAIWSUserSlotTestClient(t, url)

	writeOpenAIWSUserSlotTestMessage(t, conn, `{"type":"response.create","model":"gpt-5.1","input":[{"role":"user","content":"first"}]}`)
	_, err := readOpenAIWSUserSlotTestEvent(conn)
	require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(err), "got %v", err)
	require.ErrorContains(t, err, "too many concurrent requests")
	require.Zero(t, upstreamMessages.Load(), "a turn without a user slot must not reach the upstream")
}
