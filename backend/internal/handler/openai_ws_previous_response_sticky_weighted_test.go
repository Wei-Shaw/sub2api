//go:build unit

package handler

import (
	"context"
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

func TestOpenAIResponsesWebSocket_FirstFrameContinuationPinsBoundAccountInStickyWeightedMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	service.EnableOpenAIAdvancedSchedulerStickyWeightedForTest(t)

	var preferredHits atomic.Int32
	boundReceivedCh := make(chan []byte, 4)

	preferredUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		preferredHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer preferredUpstream.Close()

	boundUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()

		for i := 0; i < 2; i++ {
			readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
			_, payload, readErr := conn.Read(readCtx)
			cancelRead()
			if readErr != nil {
				return
			}
			boundReceivedCh <- append([]byte(nil), payload...)
			respID := "resp_ws_weighted_turn_1"
			if i == 1 {
				respID = "resp_ws_weighted_turn_2"
			}
			writeCtx, cancelWrite := context.WithTimeout(r.Context(), 3*time.Second)
			_ = conn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"`+respID+`","model":"gpt-5.1","usage":{"input_tokens":5,"output_tokens":2}}}`))
			cancelWrite()
		}
	}))
	defer boundUpstream.Close()

	groupID := int64(4213)
	// Account 9913 starts schedulable=false during turn 1 so turn 1 binds to 9914 (Priority 100).
	// Before turn 2 reconnects, 9913 (higher priority 0) becomes schedulable. With sticky-weighted
	// mode and LBTopK=1, a movable continuation would pick 9913 (StickyPreviousHit=false) and fail;
	// pinning continuation scheduling (previousResponseCanMove=false) keeps turn 2 on 9914.
	accounts := []service.Account{
		{
			ID:          9913,
			Name:        "openai-ws-higher-priority",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: false,
			Concurrency: 2,
			Priority:    0,
			Credentials: map[string]any{
				"api_key":  "sk-preferred",
				"base_url": preferredUpstream.URL,
			},
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModeCtxPool,
			},
		},
		{
			ID:          9914,
			Name:        "openai-ws-bound-owner",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 2,
			Priority:    100,
			Credentials: map[string]any{
				"api_key":  "sk-bound",
				"base_url": boundUpstream.URL,
			},
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModeCtxPool,
			},
		},
	}

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.LBTopK = 1
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 1
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	cfg.Gateway.MaxAccountSwitches = 2

	accountRepo := &openAIWSFailoverHandlerAccountRepoStub{accounts: accounts}
	rateLimitSvc := service.NewRateLimitService(accountRepo, nil, cfg, nil, nil)
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayService(
		accountRepo,
		nil, nil, nil, nil, nil, nil,
		cfg,
		nil, nil,
		service.NewBillingService(cfg, nil),
		rateLimitSvc,
		billingCacheSvc,
		nil,
		&service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)

	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(ctx context.Context, userID int64, maxConcurrency int, requestID string) (bool, error) {
			return true, nil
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
		maxAccountSwitches:  2,
	}

	apiKey := &service.APIKey{
		ID:      1813,
		GroupID: &groupID,
		User:    &service.User{ID: 1713, Status: service.StatusActive},
		Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive},
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
	})
	router.GET("/openai/v1/responses", h.ResponsesWebSocket)
	handlerServer := httptest.NewServer(router)
	defer handlerServer.Close()

	dial := func() *coderws.Conn {
		dialCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn, _, err := coderws.Dial(
			dialCtx,
			"ws"+strings.TrimPrefix(handlerServer.URL, "http")+"/openai/v1/responses",
			&coderws.DialOptions{CompressionMode: coderws.CompressionContextTakeover},
		)
		require.NoError(t, err)
		return conn
	}

	// Socket A binds resp_ws_weighted_turn_1 to account 9914.
	connA := dial()
	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, connA.Write(writeCtx, coderws.MessageText, []byte(
		`{"type":"response.create","model":"gpt-5.1","store":false,"input":[{"type":"message","role":"user","content":"Remember PLUM"}]}`,
	)))
	cancelWrite()
	readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	_, msgA, err := connA.Read(readCtx)
	cancelRead()
	require.NoError(t, err)
	require.Equal(t, "resp_ws_weighted_turn_1", gjson.GetBytes(msgA, "response.id").String())
	require.NoError(t, connA.Close(coderws.StatusNormalClosure, "done"))

	// Make higher-priority account 9913 schedulable before reconnecting on Socket B.
	accountRepo.accounts[0].Schedulable = true

	connB := dial()
	defer func() { _ = connB.CloseNow() }()
	writeCtx2, cancelWrite2 := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, connB.Write(writeCtx2, coderws.MessageText, []byte(
		`{"type":"response.create","model":"gpt-5.1","store":false,"previous_response_id":"resp_ws_weighted_turn_1","input":[{"type":"message","role":"user","content":"Which word?"}]}`,
	)))
	cancelWrite2()
	readCtx2, cancelRead2 := context.WithTimeout(context.Background(), 3*time.Second)
	_, msgB, err := connB.Read(readCtx2)
	cancelRead2()
	require.NoError(t, err)
	require.Equal(t, "response.completed", gjson.GetBytes(msgB, "type").String())
	require.Equal(t, "resp_ws_weighted_turn_2", gjson.GetBytes(msgB, "response.id").String())
	require.Equal(t, int32(0), preferredHits.Load(), "bound continuation must pin to owning account rather than drifting to higher-priority account")
}
