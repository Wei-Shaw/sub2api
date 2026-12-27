package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type openAIWSTTFTModeTestEvent struct {
	delay   time.Duration
	payload string
}

// Start each scripted turn only after its response.create reaches the upstream.
// Otherwise the reader can consume the next turn's delays while the client is
// still handling the previous response, before that turn's TTFT clock starts.
type openAIWSTTFTModeConn struct {
	*openAIWSCaptureConn
	requests chan struct{}
	nextTurn bool
}

func (c *openAIWSTTFTModeConn) WriteJSON(ctx context.Context, value any) error {
	if err := c.openAIWSCaptureConn.WriteJSON(ctx, value); err != nil {
		return err
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if gjson.GetBytes(payload, "type").String() == "response.create" {
		select {
		case c.requests <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (c *openAIWSTTFTModeConn) ReadMessage(ctx context.Context) ([]byte, error) {
	if c.nextTurn {
		select {
		case <-c.requests:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	payload, err := c.openAIWSCaptureConn.ReadMessage(ctx)
	c.nextTurn = gjson.GetBytes(payload, "type").String() == "response.completed"
	return payload, err
}

func (c *openAIWSTTFTModeConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	payload, err := c.ReadMessage(ctx)
	return coderws.MessageText, payload, err
}

func (c *openAIWSTTFTModeConn) WriteFrame(ctx context.Context, _ coderws.MessageType, payload []byte) error {
	return c.WriteJSON(ctx, json.RawMessage(payload))
}

// openAIWSTTFTModeTestTurn replays a reasoning turn: the reasoning item is
// announced shortly after the out-of-band codex.* frame, the first delta only
// arrives after the reasoning ends.
func openAIWSTTFTModeTestTurn(responseID string, startDelay, reasoningDelay time.Duration) []openAIWSTTFTModeTestEvent {
	return []openAIWSTTFTModeTestEvent{
		{startDelay, `{"type":"response.created","response":{"id":"` + responseID + `","model":"gpt-5.4"}}`},
		{0, `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":1}}}`},
		{0, `{"type":"response.in_progress","response":{"id":"` + responseID + `"}}`},
		{300 * time.Millisecond, `{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_` + responseID + `","type":"reasoning","summary":[]}}`},
		{reasoningDelay, `{"type":"response.output_text.delta","output_index":1,"delta":"Hi"}`},
		{0, `{"type":"response.completed","response":{"id":"` + responseID + `","model":"gpt-5.4","usage":{"input_tokens":3,"output_tokens":2}}}`},
	}
}

// openAIWSTTFTModeHTTPExpectedMs is the first-token time the SSE path would
// report for the same events: the delay up to the first event that
// openAIStreamDataStartsTTFT accepts. codex.* frames only exist on WebSocket.
func openAIWSTTFTModeHTTPExpectedMs(t *testing.T, events []openAIWSTTFTModeTestEvent, mode string) time.Duration {
	t.Helper()
	var elapsed time.Duration
	for _, event := range events {
		elapsed += event.delay
		eventType := gjson.Get(event.payload, "type").String()
		if strings.HasPrefix(eventType, "codex.") {
			continue
		}
		if openAIStreamDataStartsTTFT(event.payload, eventType, false, mode) {
			return elapsed
		}
	}
	t.Fatalf("no first-token event for mode %s", mode)
	return 0
}

func TestOpenAIWSFirstTokenFollowsTTFTMode(t *testing.T) {
	for _, ingressMode := range []string{OpenAIWSIngressModePassthrough, OpenAIWSIngressModeCtxPool} {
		t.Run(ingressMode, func(t *testing.T) {
			testOpenAIWSFirstTokenByMode(t, ingressMode)
		})
	}
}

func testOpenAIWSFirstTokenByMode(t *testing.T, ingressMode string) {
	for _, mode := range []string{OpenAITTFTModeSemantic, OpenAITTFTModeVisible} {
		t.Run(mode, func(t *testing.T) {
			for _, client := range []struct {
				name  string
				delay time.Duration
			}{{"immediate", 0}, {"delayed", 75 * time.Millisecond}} {
				t.Run(client.name, func(t *testing.T) {
					runOpenAIWSTTFTModeCase(t, ingressMode, mode, client.delay)
				})
			}
		})
	}
}

func runOpenAIWSTTFTModeCase(t *testing.T, ingressMode, mode string, clientDelay time.Duration) {
	gin.SetMode(gin.TestMode)
	previousSettings, _ := gatewayForwardingCache.Load().(*cachedGatewayForwardingSettings)
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: mode, expiresAt: time.Now().Add(time.Minute).UnixNano()})
	t.Cleanup(func() { gatewayForwardingCache.Store(previousSettings) })

	const reasoningDelay = 600 * time.Millisecond
	const tolerance = 250 * time.Millisecond
	// Retain an upstream response delay on the second turn as well as the
	// request gate, so both turns still check the full SSE timing rule.
	turns := [][]openAIWSTTFTModeTestEvent{
		openAIWSTTFTModeTestTurn("resp_ttft_1", 0, reasoningDelay),
		openAIWSTTFTModeTestTurn("resp_ttft_2", 200*time.Millisecond, reasoningDelay),
	}

	upstreamConn := &openAIWSTTFTModeConn{
		openAIWSCaptureConn: &openAIWSCaptureConn{},
		requests:            make(chan struct{}, 1),
		nextTurn:            true,
	}
	for _, turn := range turns {
		for _, event := range turn {
			upstreamConn.events = append(upstreamConn.events, []byte(event.payload))
			upstreamConn.readDelays = append(upstreamConn.readDelays, event.delay)
		}
	}

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	dialer := &openAIWSSingleConnDialer{conn: upstreamConn}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)
	t.Cleanup(pool.Close)
	svc := &OpenAIGatewayService{
		cfg:                       cfg,
		httpUpstream:              &httpUpstreamRecorder{},
		cache:                     &stubGatewayCache{},
		openaiWSResolver:          NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:             NewCodexToolCorrector(),
		openaiWSPassthroughDialer: dialer,
		openaiWSPool:              pool,
	}
	account := &Account{
		ID: 454, Name: "openai-ws-ttft-mode", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": ingressMode},
	}

	resultCh := make(chan *OpenAIForwardResult, len(turns))
	hooks := &OpenAIWSIngressHooks{
		AfterTurn: func(_ int, result *OpenAIForwardResult, turnErr error) {
			if turnErr == nil && result != nil {
				resultCh <- result
			}
		},
	}
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ginCtx.Request = r.Clone(r.Context())
		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			return
		}
		_ = svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, hooks)
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	request := []byte(`{"type":"response.create","model":"gpt-5.4","input":"hi"}`)
	for i, turn := range turns {
		if i > 0 {
			time.Sleep(clientDelay)
		}
		writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
		require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, request))
		cancelWrite()
		for {
			readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
			_, message, readErr := clientConn.Read(readCtx)
			cancelRead()
			require.NoError(t, readErr)
			if gjson.GetBytes(message, "type").String() == "response.completed" {
				break
			}
		}

		var result *OpenAIForwardResult
		select {
		case result = <-resultCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("turn %d result was not reported", i+1)
		}
		expected := openAIWSTTFTModeHTTPExpectedMs(t, turn, mode)
		require.NotNil(t, result.FirstTokenMs, "turn %d must record first token", i+1)
		got := time.Duration(*result.FirstTokenMs) * time.Millisecond
		require.GreaterOrEqual(t, got, expected, "turn %d first token must not precede the SSE first-token event", i+1)
		require.Less(t, got, expected+tolerance, "turn %d first token must match the SSE rule for mode %s", i+1, mode)
		require.NotNil(t, result.ScheduleFirstTokenMs())
		if ingressMode == OpenAIWSIngressModeCtxPool && mode == OpenAITTFTModeSemantic {
			require.GreaterOrEqual(t, *result.ScheduleFirstTokenMs()-*result.FirstTokenMs, int(reasoningDelay.Milliseconds()))
		}
	}
	_ = clientConn.Close(coderws.StatusNormalClosure, "done")
}
