package handler

import (
	"context"
	"fmt"
	"io"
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

func TestResponsesWSBridgeWriter(t *testing.T) {
	t.Run("split SSE with keepalive and multiline data", func(t *testing.T) {
		var frames []string
		w := &responsesWSBridgeWriter{
			header:       http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			maxEventSize: 1024,
			writeFrame: func(event []byte) error {
				frames = append(frames, string(event))
				return nil
			},
		}
		for _, part := range []string{
			": ping\r\n\r\nevent: response.output_text.delta\r\nda",
			"ta: {\r\ndata: \"delta\":\"hello\"}\r\n\r\ndata: {\"type\":\"response.completed\",",
			"\"response\":{\"id\":\"resp_1\"}}\n\ndata: [DONE]\n\n",
		} {
			_, err := io.WriteString(w, part)
			require.NoError(t, err)
		}
		require.NoError(t, w.finish())
		require.Len(t, frames, 2)
		require.JSONEq(t, `{"type":"response.output_text.delta","delta":"hello"}`, frames[0])
		require.JSONEq(t, `{"type":"response.completed","response":{"id":"resp_1"}}`, frames[1])
	})

	for _, tc := range []struct {
		name, contentType, body, code string
		status, expectedStatus        int
	}{
		{"HTTP error", "application/json", `{"error":{"type":"rate_limit_error","code":"rate_limited","message":"Try again"}}`, "rate_limited", 429, 429},
		{"partial SSE", "text/event-stream", "data: {\"type\":\"response.created\"}\n\n", "incomplete_response_stream", 200, 502},
		{"oversized record", "text/event-stream", "data: " + strings.Repeat("x", 130), "incomplete_response_stream", 200, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var event []byte
			w := &responsesWSBridgeWriter{
				header:       http.Header{"Content-Type": []string{tc.contentType}},
				maxEventSize: 128,
				writeFrame: func(frame []byte) error {
					event = append([]byte(nil), frame...)
					return nil
				},
			}
			w.WriteHeader(tc.status)
			_, err := io.WriteString(w, tc.body)
			require.NoError(t, err)
			require.NoError(t, w.finish())
			require.Equal(t, "error", gjson.GetBytes(event, "type").String())
			require.Equal(t, int64(tc.expectedStatus), gjson.GetBytes(event, "status").Int())
			require.Equal(t, tc.code, gjson.GetBytes(event, "error.code").String())
		})
	}
}

func TestResponsesWSHTTPBridgeThroughGateway(t *testing.T) {
	for _, mode := range []string{service.OpenAIWSIngressModeDedicated, service.OpenAIWSIngressModePassthrough} {
		t.Run(mode, func(t *testing.T) {
			testResponsesWSHTTPBridgeThroughGateway(t, mode)
		})
	}
}

func testResponsesWSHTTPBridgeThroughGateway(t *testing.T, mode string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	const path = "/v1/responses"
	const nativeModel = "gpt-5.4"
	const bridgeModel = "deepseek-flash"
	const mappedBridgeModel = "deepseek-v4-flash"
	var nativeConnections, nativeTurns, httpTurns, posts atomic.Int32
	httpRequests := make(chan []byte, 4)
	nativeRequests := make(chan []byte, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			httpRequests <- body
			turn := httpTurns.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_http_%d\",\"model\":%q}}\n\n", turn, mappedBridgeModel)
			_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_http_%d\",\"model\":%q,\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n", turn, mappedBridgeModel)
			return
		}
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.CloseNow() }()
		nativeConnections.Add(1)
		for {
			_, payload, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			nativeRequests <- payload
			turn := nativeTurns.Add(1)
			event := fmt.Appendf(nil, `{"type":"response.completed","response":{"id":"resp_native_%d","model":%q,"usage":{"input_tokens":2,"output_tokens":1}}}`, turn, nativeModel)
			if err := conn.Write(r.Context(), coderws.MessageText, event); err != nil {
				return
			}
		}
	}))
	t.Cleanup(upstream.Close)

	group := compositeWSGroup(nativeModel, bridgeModel)
	groupID := group.ID
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS = config.GatewayOpenAIWSConfig{
		Enabled: true, APIKeyEnabled: true, ResponsesWebsocketsV2: true, ModeRouterV2Enabled: true,
		DialTimeoutSeconds: 3, ReadTimeoutSeconds: 3, WriteTimeoutSeconds: 3,
	}
	accounts := &openAIWSFailoverHandlerAccountRepoStub{accounts: []service.Account{
		{
			ID: 9901, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{"api_key": "test", "base_url": upstream.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": mode},
		},
		{
			ID: 9902, Platform: service.PlatformDeepseek, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{
				"api_key": "test", "base_url": upstream.URL, "api_protocol": service.APIProtocolResponses,
				"model_mapping": map[string]any{bridgeModel: mappedBridgeModel},
			},
		},
	}}
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	gateway := service.NewOpenAIGatewayService(accounts, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, &compositeWSHTTPUpstream{}, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	h := &OpenAIGatewayHandler{
		cfg: cfg, gatewayService: gateway, billingCacheService: billing, apiKeyService: &service.APIKeyService{},
		concurrencyHelper: NewConcurrencyHelper(concurrency, SSEPingFormatNone, time.Second),
		compositeResolver: service.NewCompositeRouteResolver(nil),
	}
	router := gin.New()
	apiKey := &service.APIKey{ID: 1801, Group: group, GroupID: &groupID, User: &service.User{ID: 1701, Status: service.StatusActive}}
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
	})
	router.GET(path, h.ResponsesWebSocketWithHTTPBridge(router))
	router.POST(path, func(c *gin.Context) {
		posts.Add(1)
		if c.GetHeader("Upgrade") != "" || c.GetHeader("Authorization") != "Bearer test" {
			t.Error("bridged request must keep API authorization and remove upgrade headers")
		}
		h.Responses(c)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	headers := http.Header{"Authorization": []string{"Bearer test"}}
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+path, &coderws.DialOptions{HTTPHeader: headers})
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()
	send := func(payload string) {
		require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(payload)))
	}
	read := func(wantType string) []byte {
		_, event, err := client.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, wantType, gjson.GetBytes(event, "type").String(), "%s", event)
		return event
	}
	readHTTP := func(id string) {
		require.Equal(t, id, gjson.GetBytes(read("response.created"), "response.id").String())
		require.Equal(t, "hello", gjson.GetBytes(read("response.output_text.delta"), "delta").String())
		require.Equal(t, bridgeModel, gjson.GetBytes(read("response.completed"), "response.model").String())
	}
	readContinuationError := func() {
		event := read("error")
		require.Equal(t, int64(http.StatusBadRequest), gjson.GetBytes(event, "status").Int())
		require.Contains(t, gjson.GetBytes(event, "error.message").String(), "send the full input")
	}

	send(`{"type":"response.create","model":"deepseek-flash","input":"first"}`)
	readHTTP("resp_http_1")
	send(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_http_1","input":"invalid"}`)
	readContinuationError()
	send(`{"type":"response.create","model":"gpt-5.4","input":"native"}`)
	read("response.completed")
	send(`{"type":"response.create","model":"deepseek-flash","previous_response_id":"resp_native_1","input":"invalid"}`)
	readContinuationError()
	send(`{"type":"response.create","model":"deepseek-flash","input":"second"}`)
	readHTTP("resp_http_2")
	send(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_native_1","input":"continued"}`)
	read("response.completed")

	require.Equal(t, int32(2), posts.Load(), "bridged turns dispatched to the POST route")
	require.Equal(t, int32(2), httpTurns.Load())
	require.Equal(t, int32(1), nativeConnections.Load(), "native upstream connection survived a bridged turn")
	require.Equal(t, int32(2), nativeTurns.Load())
	for range 2 {
		body := <-httpRequests
		require.Equal(t, mappedBridgeModel, gjson.GetBytes(body, "model").String())
		require.True(t, gjson.GetBytes(body, "stream").Bool())
		require.False(t, gjson.GetBytes(body, "type").Exists())
		require.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
	}
	<-nativeRequests
	require.Equal(t, "resp_native_1", gjson.GetBytes(<-nativeRequests, "previous_response_id").String())

	usageByAccount := make(map[int64]int)
	for range 4 {
		select {
		case log := <-usage.created:
			usageByAccount[log.AccountID]++
			require.Equal(t, 2, log.InputTokens)
			require.Equal(t, 1, log.OutputTokens)
		case <-ctx.Done():
			t.Fatal("missing usage record")
		}
	}
	require.Equal(t, map[int64]int{9901: 2, 9902: 2}, usageByAccount)
}
