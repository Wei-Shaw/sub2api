package service

import (
	"context"
	"errors"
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

func newWSFailLoudTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.IngressPreviousResponseRecoveryEnabled = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	return cfg
}

func startWSIngressTestServer(
	t *testing.T,
	svc *OpenAIGatewayService,
	account *Account,
) (*httptest.Server, chan error) {
	t.Helper()
	serverErrCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{
			CompressionMode: coderws.CompressionContextTakeover,
		})
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "unit-test-agent/1.0")
		ginCtx.Request = req

		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		msgType, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
			serverErrCh <- errors.New("unsupported websocket client message type")
			return
		}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
	}))
	t.Cleanup(wsServer.Close)
	return wsServer, serverErrCh
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_PreviousResponseNotFoundRelaysErrorOnDeltaSeededSocket(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := newWSFailLoudTestConfig()
	firstConn := &openAIWSCaptureConn{
		events: [][]byte{
			// Bare error event without a trailing response.failed, followed by a
			// completed full-history retry on the same open socket.
			[]byte(`{"type":"error","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"Previous response not found."}}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_full_retry_ok_1","model":"gpt-5.1","usage":{"input_tokens":10,"output_tokens":3}}}`),
		},
	}
	secondConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_should_never_happen","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	dialer := &openAIWSQueueDialer{conns: []openAIWSClientConn{firstConn, secondConn}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &httpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	account := &Account{
		ID:          211,
		Name:        "openai-ingress-delta-seed-fail-loud",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	wsServer, serverErrCh := startWSIngressTestServer(t, svc, account)
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(
		`{"type":"response.create","model":"gpt-5.1","stream":false,"previous_response_id":"resp_external_parent","input":[{"type":"input_text","text":"Which marker?"}]}`,
	)))
	cancelWrite()

	readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	_, msg, err := clientConn.Read(readCtx)
	cancelRead()
	require.NoError(t, err)
	require.Equal(t, "error", gjson.GetBytes(msg, "type").String())
	require.Equal(t, "previous_response_not_found", gjson.GetBytes(msg, "error.code").String())

	// Turn must finish immediately after the bare error so the client can retry
	// with full input history on the same socket without waiting for read timeout.
	writeRetryCtx, cancelWriteRetry := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeRetryCtx, coderws.MessageText, []byte(
		`{"type":"response.create","model":"gpt-5.1","stream":false,"input":[{"type":"input_text","text":"Full history retry"}]}`,
	)))
	cancelWriteRetry()

	readRetryCtx, cancelReadRetry := context.WithTimeout(context.Background(), 3*time.Second)
	_, retryMsg, err := clientConn.Read(readRetryCtx)
	cancelReadRetry()
	require.NoError(t, err)
	require.Equal(t, "response.completed", gjson.GetBytes(retryMsg, "type").String())
	require.Equal(t, "resp_full_retry_ok_1", gjson.GetBytes(retryMsg, "response.id").String())

	require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
	select {
	case serverErr := <-serverErrCh:
		require.NoError(t, serverErr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ingress websocket shutdown")
	}

	require.Equal(t, 1, dialer.DialCount(), "delta-seeded socket must not silently drop previous_response_id and retry")
	secondConn.mu.Lock()
	require.Empty(t, secondConn.writes)
	secondConn.mu.Unlock()
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_PreviousResponseNotFoundRelaysErrorWhenAssistantOutputOmitted(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := newWSFailLoudTestConfig()
	firstConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_turn_assistant_1","model":"gpt-5.1","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"Remembered PLUM."}]}],"usage":{"input_tokens":5,"output_tokens":3}}}`),
			[]byte(`{"type":"error","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"Previous response not found."}}`),
		},
	}
	secondConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_should_not_replay_without_assistant","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	dialer := &openAIWSQueueDialer{conns: []openAIWSClientConn{firstConn, secondConn}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &httpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	// API-key account uses replayCollector.Items() (tool-call items only), so turn 1's
	// assistant message output is not retained in wsReplayInput.
	account := &Account{
		ID:          212,
		Name:        "openai-ingress-assistant-omitted-fail-loud",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	wsServer, serverErrCh := startWSIngressTestServer(t, svc, account)
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeMsg := func(payload string) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(payload)))
	}
	readMsg := func() []byte {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, raw, readErr := clientConn.Read(ctx)
		require.NoError(t, readErr)
		return raw
	}

	writeMsg(`{"type":"response.create","model":"gpt-5.1","stream":false,"store":false,"input":[{"type":"input_text","text":"Remember PLUM"}]}`)
	turn1 := readMsg()
	require.Equal(t, "resp_turn_assistant_1", gjson.GetBytes(turn1, "response.id").String())

	writeMsg(`{"type":"response.create","model":"gpt-5.1","stream":false,"store":false,"previous_response_id":"resp_turn_assistant_1","input":[{"type":"input_text","text":"Which word?"}]}`)
	turn2 := readMsg()
	require.Equal(t, "error", gjson.GetBytes(turn2, "type").String())
	require.Equal(t, "previous_response_not_found", gjson.GetBytes(turn2, "error.code").String())

	require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
	select {
	case serverErr := <-serverErrCh:
		require.NoError(t, serverErr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ingress websocket shutdown")
	}

	require.Equal(t, 1, dialer.DialCount(), "must not silently replay when intervening assistant replies were omitted")
	secondConn.mu.Lock()
	require.Empty(t, secondConn.writes)
	secondConn.mu.Unlock()
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_PreviousResponseNotFoundRelaysErrorAfterEarlierToolOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := newWSFailLoudTestConfig()
	firstConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_tool_turn_1","model":"gpt-5.1","output":[{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}],"usage":{"input_tokens":5,"output_tokens":3}}}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_tool_turn_2","model":"gpt-5.1","usage":{"input_tokens":8,"output_tokens":2}}}`),
			[]byte(`{"type":"error","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"Previous response not found."}}`),
		},
	}
	secondConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_should_not_happen","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	dialer := &openAIWSQueueDialer{conns: []openAIWSClientConn{firstConn, secondConn}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &httpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	account := &Account{
		ID:          213,
		Name:        "openai-ingress-earlier-tool-output-fail-loud",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	wsServer, serverErrCh := startWSIngressTestServer(t, svc, account)
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeMsg := func(payload string) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(payload)))
	}
	readMsg := func() []byte {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, raw, readErr := clientConn.Read(ctx)
		require.NoError(t, readErr)
		return raw
	}

	writeMsg(`{"type":"response.create","model":"gpt-5.1","stream":false,"store":false,"input":[{"type":"input_text","text":"run lookup"}]}`)
	require.Equal(t, "resp_tool_turn_1", gjson.GetBytes(readMsg(), "response.id").String())

	writeMsg(`{"type":"response.create","model":"gpt-5.1","stream":false,"store":false,"previous_response_id":"resp_tool_turn_1","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
	require.Equal(t, "resp_tool_turn_2", gjson.GetBytes(readMsg(), "response.id").String())

	// Turn 3 is plain text (no function_call_output in turn 3 itself), but earlier turn 2 had one.
	writeMsg(`{"type":"response.create","model":"gpt-5.1","stream":false,"store":false,"previous_response_id":"resp_tool_turn_2","input":[{"type":"input_text","text":"summarize"}]}`)
	turn3 := readMsg()
	require.Equal(t, "error", gjson.GetBytes(turn3, "type").String())
	require.Equal(t, "previous_response_not_found", gjson.GetBytes(turn3, "error.code").String())

	require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
	select {
	case serverErr := <-serverErrCh:
		require.NoError(t, serverErr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ingress websocket shutdown")
	}

	require.Equal(t, 1, dialer.DialCount(), "must relay previous_response_not_found instead of swallowing it and failing opaquely")
	secondConn.mu.Lock()
	require.Empty(t, secondConn.writes)
	secondConn.mu.Unlock()
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_PreflightPingFailClosesLoudlyWhenDeltaSeeded(t *testing.T) {
	gin.SetMode(gin.TestMode)

	prevPreflightPingIdle := openAIWSIngressPreflightPingIdle
	openAIWSIngressPreflightPingIdle = 0
	defer func() {
		openAIWSIngressPreflightPingIdle = prevPreflightPingIdle
	}()

	cfg := newWSFailLoudTestConfig()
	firstConn := &openAIWSPreflightFailConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_ping_delta_1","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	secondConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_should_not_replay","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	dialer := &openAIWSQueueDialer{conns: []openAIWSClientConn{firstConn, secondConn}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &httpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	account := &Account{
		ID:          214,
		Name:        "openai-ingress-ping-delta-fail-loud",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}
	// Seed state store so turn 1's external parent does not trip ForcePreferredConn on turn 1,
	// or run with store:false only starting on turn 2? Easier: turn 1 has store=true (or seed no store=false)
	// wait: turn 1 with store=false and previous_response_id triggers ForcePreferredConn unless conn is bound.
	// So turn 1 uses store=true with external parent (not strict affinity on turn 1), turn 2 uses store=false.
	wsServer, serverErrCh := startWSIngressTestServer(t, svc, account)
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(
		`{"type":"response.create","model":"gpt-5.1","stream":false,"store":true,"previous_response_id":"resp_external_seed","input":[{"type":"input_text","text":"delta 1"}]}`,
	)))
	cancelWrite()

	readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	_, turn1, err := clientConn.Read(readCtx)
	cancelRead()
	require.NoError(t, err)
	require.Equal(t, "resp_ping_delta_1", gjson.GetBytes(turn1, "response.id").String())

	writeCtx2, cancelWrite2 := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx2, coderws.MessageText, []byte(
		`{"type":"response.create","model":"gpt-5.1","stream":false,"store":false,"previous_response_id":"resp_ping_delta_1","input":[{"type":"input_text","text":"delta 2"}]}`,
	)))
	cancelWrite2()

	select {
	case serverErr := <-serverErrCh:
		var closeErr *OpenAIWSClientCloseError
		require.ErrorAs(t, serverErr, &closeErr)
		require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())
		require.Contains(t, closeErr.Reason(), "upstream continuation connection is unavailable")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for preflight ping fail-close")
	}

	require.Equal(t, 1, dialer.DialCount(), "preflight ping fail on incomplete replay must fail-close instead of replaying partial delta")
	secondConn.mu.Lock()
	require.Empty(t, secondConn.writes)
	secondConn.mu.Unlock()
}
