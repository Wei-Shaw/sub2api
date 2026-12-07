package handler

import (
	"context"
	"encoding/json"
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
	const userItem = `{"type":"message","role":"user","content":[{"type":"input_text","text":"Find the result"}]}`
	const toolCall = `{"type":"function_call","id":"fc_lookup","call_id":"call_lookup","name":"lookup","arguments":"{}"}`
	const toolOutput = `{"type":"function_call_output","call_id":"call_lookup","output":"42"}`
	const assistantItem = `{"id":"msg_answer","type":"message","role":"assistant","content":[{"type":"output_text","text":"The result is 42."}]}`
	const nextUserItem = `{"type":"message","role":"user","content":[{"type":"input_text","text":"Summarize"}]}`
	var changePostRoute atomic.Bool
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
			output := assistantItem
			if turn == 1 {
				output = toolCall
				_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":%s}\n\n", toolCall)
			} else {
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n")
			}
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_http_%d\",\"model\":%q,\"status\":\"completed\",\"output\":[%s],\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n", turn, mappedBridgeModel, output)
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

	group := compositeWSGroup(nativeModel, bridgeModel, "kimi-k2.5")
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
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 5)}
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
	finished := make(chan struct{})
	handle := h.ResponsesWebSocketWithHTTPBridge(router)
	router.GET(path, func(c *gin.Context) {
		defer close(finished)
		handle(c)
	})
	router.POST(path, func(c *gin.Context) {
		posts.Add(1)
		if c.GetHeader("Upgrade") != "" || c.GetHeader("Authorization") != "Bearer test" {
			t.Error("bridged request must keep API authorization and remove upgrade headers")
		}
		if changePostRoute.Swap(false) {
			c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), service.PlatformKimi))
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
	readHTTP := func(id string, tool bool) {
		require.Equal(t, id, gjson.GetBytes(read("response.created"), "response.id").String())
		if tool {
			require.JSONEq(t, toolCall, gjson.GetBytes(read("response.output_item.done"), "item").Raw)
		} else {
			require.Equal(t, "hello", gjson.GetBytes(read("response.output_text.delta"), "delta").String())
		}
		completed := read("response.completed")
		require.Equal(t, id, gjson.GetBytes(completed, "response.id").String())
		require.Equal(t, bridgeModel, gjson.GetBytes(completed, "response.model").String())
	}
	readContinuationError := func() {
		event := read("error")
		require.Equal(t, int64(http.StatusBadRequest), gjson.GetBytes(event, "status").Int())
		require.Equal(t, "previous_response_not_found", gjson.GetBytes(event, "error.code").String())
		require.Contains(t, gjson.GetBytes(event, "error.message").String(), "send the full input")
	}

	send(`{"type":"response.create","model":"deepseek-flash","input":[` + userItem + `]}`)
	readHTTP("resp_http_1", true)
	send(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_http_1","input":"invalid"}`)
	readContinuationError()
	send(`{"type":"response.create","model":"kimi-k2.5","previous_response_id":"resp_http_1","input":"invalid"}`)
	readContinuationError()
	send(`{"type":"response.create","model":"gpt-5.4","input":"native"}`)
	read("response.completed")
	send(`{"type":"response.create","model":"deepseek-flash","previous_response_id":"resp_native_1","input":"invalid"}`)
	readContinuationError()

	second := `{"type":"response.create","model":"deepseek-flash","previous_response_id":"resp_http_1","input":[` + toolOutput + `]}`
	changePostRoute.Store(true)
	send(second)
	readContinuationError()
	send(second)
	readHTTP("resp_http_2", false)
	send(`{"type":"response.create","previous_response_id":"resp_http_2","input":[` + nextUserItem + `]}`)
	readHTTP("resp_http_3", false)
	send(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_native_1","input":"continued"}`)
	read("response.completed")

	require.Equal(t, int32(4), posts.Load(), "bridged turns, including the POST whose route changed")
	require.Equal(t, int32(3), httpTurns.Load())
	require.Equal(t, int32(1), nativeConnections.Load(), "native upstream connection survived a bridged turn")
	require.Equal(t, int32(2), nativeTurns.Load())
	wantInput := []string{
		"[" + userItem + "]",
		"[" + strings.Join([]string{userItem, toolCall, toolOutput}, ",") + "]",
		"[" + strings.Join([]string{userItem, toolCall, toolOutput, assistantItem, nextUserItem}, ",") + "]",
	}
	for _, want := range wantInput {
		body := <-httpRequests
		require.JSONEq(t, want, gjson.GetBytes(body, "input").Raw)
		require.Equal(t, mappedBridgeModel, gjson.GetBytes(body, "model").String())
		require.True(t, gjson.GetBytes(body, "stream").Bool())
		require.False(t, gjson.GetBytes(body, "type").Exists())
		require.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
	}
	<-nativeRequests
	require.Equal(t, "resp_native_1", gjson.GetBytes(<-nativeRequests, "previous_response_id").String())

	usageByAccount := make(map[int64]int)
	for range 5 {
		select {
		case log := <-usage.created:
			usageByAccount[log.AccountID]++
			require.Equal(t, 2, log.InputTokens)
			require.Equal(t, 1, log.OutputTokens)
		case <-ctx.Done():
			t.Fatal("missing usage record")
		}
	}
	require.Equal(t, map[int64]int{9901: 2, 9902: 3}, usageByAccount)

	require.NoError(t, client.Close(coderws.StatusNormalClosure, ""))
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("gateway did not finish the websocket")
	}
}

func TestResponsesWSHTTPBridgeHistoryLimits(t *testing.T) {
	for _, limit := range []string{"snapshots", "connection", "expanded input"} {
		t.Run(limit, func(t *testing.T) {
			bridge := &responsesWSHTTPBridge{
				responseIDs: make(map[string]struct{}),
			}
			t.Cleanup(bridge.close)
			const id = "resp_old"
			save := func(id string, history responsesWSBridgeHistory) {
				require.True(t, bridge.reserve(history.bytes, ""))
				bridge.rememberResponseID(id)
				bridge.saveHistory(id, history)
			}
			// Model switch guards still recognize response IDs after their replay
			// snapshots are evicted.
			old := []json.RawMessage{json.RawMessage(`{"type":"message","role":"user","content":"old"}`)}
			save(id, responsesWSBridgeHistory{routePlatform: service.PlatformDeepseek,
				items: old, bytes: service.ResponsesWSBridgeReplayItemsBytes(old)})
			payload := `{"type":"response.create","previous_response_id":"resp_old","input":"next"}`
			switch limit {
			case "snapshots":
				for i := range responsesWSBridgeMaxHistoryTurns {
					save(fmt.Sprintf("resp_%d", i), responsesWSBridgeHistory{bytes: 2})
				}
				require.Len(t, bridge.history, responsesWSBridgeMaxHistoryTurns)
			case "connection":
				save("resp_full", responsesWSBridgeHistory{bytes: service.ResponsesWSBridgeHistoryLimit})
				require.Len(t, bridge.history, 1)
			case "expanded input":
				// Shared immutable bytes exercise expansion without allocating 64 MiB.
				const mib = 1 << 20
				item := json.RawMessage(`{"type":"message","role":"user","content":"` + strings.Repeat("x", mib) + `"}`)
				items := make([]json.RawMessage, service.ResponsesWSBridgeHistoryLimit/mib-1)
				for i := range items {
					items[i] = item
				}
				bridge.forgetHistory(id)
				save(id, responsesWSBridgeHistory{
					routePlatform: service.PlatformDeepseek,
					items:         items,
					bytes:         service.ResponsesWSBridgeReplayItemsBytes(items),
				})
				payload = `{"type":"response.create","previous_response_id":"resp_old","input":"` +
					strings.Repeat("y", 2*mib) + `"}`
			}
			// There is no POST handler. The budget check must precede dispatch.
			handled, err := bridge.handle(t.Context(), []byte(payload), "deepseek-flash", service.PlatformDeepseek)
			require.True(t, handled)
			require.ErrorIs(t, err, service.ErrResponsesWSBridgeHistoryLimit)
			var closeErr *service.OpenAIWSClientCloseError
			require.ErrorAs(t, err, &closeErr)
			require.Equal(t, coderws.StatusTryAgainLater, closeErr.StatusCode())
		})
	}
}

func TestResponsesWSHTTPBridgeLargeMultiTurnHistory(t *testing.T) {
	var posts int
	bridge := &responsesWSHTTPBridge{
		request:      httptest.NewRequest(http.MethodGet, "/v1/responses", nil),
		maxEventSize: 1024,
		responseIDs:  make(map[string]struct{}),
		writeFrame:   func(context.Context, []byte) error { return nil },
		dispatch: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.Less(t, posts*1_800_000, len(body))
			require.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
			scope, ok := r.Context().Value(responsesWSBridgeScopeKey{}).(*responsesWSBridgeScope)
			require.True(t, ok)
			scope.accountPlatform = service.PlatformDeepseek
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_%d\",\"output\":[]}}\n\n", posts)
		}),
	}
	t.Cleanup(bridge.close)
	for i := range 4 {
		previous := ""
		if i > 0 {
			previous = fmt.Sprintf(`"previous_response_id":"resp_%d",`, i)
		}
		payload := fmt.Appendf(nil, `{"type":"response.create",%s"input":%q}`, previous, strings.Repeat(string(rune('a'+i)), 1_800_000))
		handled, err := bridge.handle(t.Context(), payload, "deepseek-flash", service.PlatformDeepseek)
		require.NoError(t, err)
		require.True(t, handled)
	}
	require.Equal(t, 4, posts)
}

func TestResponsesWSHTTPBridgeProcessLimitReconnectsWithFullInput(t *testing.T) {
	// Other connections can temporarily hold the process budget. Keep them
	// live throughout the retry to verify a full turn can run without replay.
	for range 8 {
		budget := &service.ResponsesWSBridgeHistory{}
		require.True(t, budget.TryReserve(service.ResponsesWSBridgeHistoryLimit))
		t.Cleanup(func() { budget.Release(service.ResponsesWSBridgeHistoryLimit) })
	}

	group := &service.Group{ID: 2, Platform: service.PlatformDeepseek}
	apiKey := &service.APIKey{ID: 1, Group: group, GroupID: &group.ID}
	h := &OpenAIGatewayHandler{
		cfg: &config.Config{}, gatewayService: &service.OpenAIGatewayService{},
		billingCacheService: &service.BillingCacheService{}, apiKeyService: &service.APIKeyService{},
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(nil), SSEPingFormatNone, 0),
	}
	router := gin.New()
	posted := make(chan []byte, 2)
	finished := make(chan struct{}, 2)
	const path = "/v1/responses"
	handle := h.ResponsesWebSocketWithHTTPBridge(router)
	router.GET(path, func(c *gin.Context) {
		defer func() { finished <- struct{}{} }()
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		handle(c)
	})
	var posts atomic.Int32
	router.POST(path, func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			t.Error(err)
			return
		}
		scope := responsesWSBridgeScopeFromContext(c)
		scope.accountPlatform = service.PlatformDeepseek
		posted <- body
		c.Header("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(c.Writer, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_%d\",\"output\":[]}}\n\n", posts.Add(1))
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dial := func() *coderws.Conn {
		conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+path, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.CloseNow() })
		return conn
	}
	send := func(conn *coderws.Conn, payload string) {
		require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(payload)))
	}
	readCompleted := func(conn *coderws.Conn, wantID string) {
		_, event, err := conn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
		require.Equal(t, wantID, gjson.GetBytes(event, "response.id").String())
	}
	waitFinished := func() {
		select {
		case <-finished:
		case <-ctx.Done():
			t.Fatal("gateway did not finish the websocket")
		}
	}
	first := dial()
	send(first, `{"type":"response.create","model":"deepseek-flash","input":"initial"}`)
	readCompleted(first, "resp_1")
	send(first, `{"type":"response.create","model":"deepseek-flash","previous_response_id":"resp_1","input":"more"}`)
	_, _, err := first.Read(ctx)
	require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(err))
	waitFinished()
	require.Equal(t, int32(1), posts.Load())
	retry := dial()
	const full = `[{"type":"message","role":"user","content":"initial"},{"type":"message","role":"user","content":"more"}]`
	send(retry, `{"type":"response.create","model":"deepseek-flash","input":`+full+`}`)
	readCompleted(retry, "resp_2")
	require.NoError(t, retry.Close(coderws.StatusNormalClosure, ""))
	waitFinished()
	require.Equal(t, int32(2), posts.Load())
	<-posted
	body := <-posted
	require.JSONEq(t, full, gjson.GetBytes(body, "input").Raw)
	require.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
}
