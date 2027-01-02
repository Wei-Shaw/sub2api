package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newOpenAIWSExecutionScopeTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	return cfg
}

func dialOpenAIWSExecutionScopeClient(t *testing.T, wsURL, threadID string) *coderws.Conn {
	t.Helper()
	header := http.Header{}
	header.Set("session-id", "root-session")
	if threadID != "" {
		header.Set(openAIWSTurnMetadataHeader, `{"session_id":"root-session","thread_id":"`+threadID+`"}`)
	}
	dialCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsURL, "http"), &coderws.DialOptions{HTTPHeader: header})
	require.NoError(t, err)
	return conn
}

func writeOpenAIWSExecutionScopeRequest(t *testing.T, conn *coderws.Conn, body string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(body)))
}

func readOpenAIWSExecutionScopeEvent(t *testing.T, conn *coderws.Conn) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, ev, err := conn.Read(ctx)
	require.NoError(t, err)
	return ev
}

func captureOpenAIWSWrite(t *testing.T, conn *openAIWSCaptureConn, idx int) []byte {
	t.Helper()
	conn.mu.Lock()
	require.Greater(t, len(conn.writes), idx)
	raw, err := json.Marshal(conn.writes[idx])
	conn.mu.Unlock()
	require.NoError(t, err)
	return raw
}

// 场景：codex 子智能体与父线程共用 session-id 头，只有 x-codex-turn-metadata 的 thread_id 不同。
// ctx_pool 下的 turn state 绑定与 store=false 的上游连接绑定必须落在执行作用域键下，
// 不能落在按 session-id 算出的会话哈希下，否则子智能体会覆盖父线程的绑定。
func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_StateBoundToExecutionScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := newOpenAIWSExecutionScopeTestConfig()

	captureConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_exec_scope","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	handshake := http.Header{}
	handshake.Set(openAIWSTurnStateHeader, "turn-state-from-upstream")
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn, handshake: handshake})
	defer pool.Close()

	stateStore := NewOpenAIWSStateStore(nil)
	svc := &OpenAIGatewayService{
		cfg:                cfg,
		httpUpstream:       &httpUpstreamRecorder{},
		cache:              &stubGatewayCache{},
		openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:      NewCodexToolCorrector(),
		openaiWSPool:       pool,
		openaiWSStateStore: stateStore,
	}
	groupID := int64(9)
	account := &Account{
		ID:          454,
		Name:        "openai-ingress-exec-scope",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	serverErrCh := make(chan error, 1)
	keysCh := make(chan [2]string, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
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
		ginCtx.Set("api_key", &APIKey{ID: 21, GroupID: &groupID})
		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		scope, _ := resolveOpenAIWSExecutionScope(ginCtx, firstMessage, 21)
		keysCh <- [2]string{svc.GenerateSessionHash(ginCtx, firstMessage), scope}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
	}))
	defer wsServer.Close()

	clientConn := dialOpenAIWSExecutionScopeClient(t, wsServer.URL, "child-thread")
	defer func() { _ = clientConn.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, clientConn, `{"type":"response.create","model":"gpt-5.1","stream":false,"store":false,"input":[{"role":"user","content":"first"}]}`)

	readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	_, completed, readErr := clientConn.Read(readCtx)
	cancelRead()
	require.NoError(t, readErr)
	require.Equal(t, "resp_exec_scope", gjson.GetBytes(completed, "response.id").String())
	require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))

	select {
	case serverErr := <-serverErrCh:
		require.NoError(t, serverErr)
	case <-time.After(5 * time.Second):
		t.Fatal("等待 ingress websocket 结束超时")
	}
	keys := <-keysCh
	legacyHash, scope := keys[0], keys[1]
	require.NotEmpty(t, legacyHash)
	require.Len(t, scope, 16)
	require.NotEqual(t, legacyHash, scope)

	_, connBoundToLegacy := stateStore.GetSessionConn(groupID, legacyHash)
	require.False(t, connBoundToLegacy, "上游连接不得绑定到按 session-id 算出的会话哈希")
	_, connBoundToScope := stateStore.GetSessionConn(groupID, scope)
	require.True(t, connBoundToScope, "上游连接应绑定到执行作用域")
	_, turnStateOnLegacy := stateStore.GetSessionTurnState(groupID, legacyHash)
	require.False(t, turnStateOnLegacy, "turn state 不得绑定到会话哈希")
	turnState, turnStateOnScope := stateStore.GetSessionTurnState(groupID, scope)
	require.True(t, turnStateOnScope, "turn state 应绑定到执行作用域")
	require.Equal(t, "turn-state-from-upstream", turnState)
}

// openAIWSGatedConn 是只回一个事件的假上游连接：收到请求后关闭 sent，
// 事件要等 gate 打开才吐出，让用例精确控制“A 在飞时 B 接入”的先后。
type openAIWSGatedConn struct {
	mu       sync.Mutex
	event    []byte
	sent     chan struct{}
	gate     chan struct{}
	closed   bool
	consumed bool
}

func newOpenAIWSGatedConn(event string) *openAIWSGatedConn {
	return &openAIWSGatedConn{event: []byte(event), sent: make(chan struct{}), gate: make(chan struct{})}
}

func (c *openAIWSGatedConn) WriteJSON(ctx context.Context, value any) error {
	_ = ctx
	_ = value
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errOpenAIWSConnClosed
	}
	select {
	case <-c.sent:
	default:
		close(c.sent)
	}
	return nil
}

func (c *openAIWSGatedConn) ReadMessage(ctx context.Context) ([]byte, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errOpenAIWSConnClosed
	}
	if c.consumed {
		c.mu.Unlock()
		return nil, io.EOF
	}
	c.consumed = true
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.gate:
	}
	return c.event, nil
}

func (c *openAIWSGatedConn) Ping(ctx context.Context) error {
	_ = ctx
	return nil
}

func (c *openAIWSGatedConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}

type openAIWSCodexPairRequest struct {
	headers http.Header
	body    string
}

func dialOpenAIWSExecutionScopeClientWithHeaders(t *testing.T, wsURL string, header http.Header) *coderws.Conn {
	t.Helper()
	dialCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsURL, "http"), &coderws.DialOptions{HTTPHeader: header})
	require.NoError(t, err)
	return conn
}

// runOpenAIWSCodexRequestPair 用 OAuth ctx_pool 账号跑两条并发接入：
// A 的请求发到上游后 B 才接入并立即完成，B 完成后才放行 A 的上游事件。
// 返回 A 与 B 的服务端返回值、A 客户端读结果的错误。
func runOpenAIWSCodexRequestPair(t *testing.T, reqA, reqB openAIWSCodexPairRequest, expectPreempt bool) (serverErrs []error, aReadErr error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := newOpenAIWSExecutionScopeTestConfig()
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool

	gatedConn := newOpenAIWSGatedConn(`{"type":"response.completed","response":{"id":"resp_thread_a","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)
	fastConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_thread_b","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSQueueDialer{conns: []openAIWSClientConn{gatedConn, fastConn}})
	defer pool.Close()

	svc := &OpenAIGatewayService{
		cfg:                cfg,
		httpUpstream:       &httpUpstreamRecorder{},
		cache:              &stubGatewayCache{},
		openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:      NewCodexToolCorrector(),
		openaiWSPool:       pool,
		openaiWSStateStore: NewOpenAIWSStateStore(nil),
	}
	groupID := int64(9)
	account := &Account{
		ID:          455,
		Name:        "openai-ingress-thread-pair",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Credentials: map[string]any{"access_token": "test-token"},
		Extra: map[string]any{
			"openai_oauth_responses_websockets_v2_enabled": true,
			"openai_oauth_responses_websockets_v2_mode":    OpenAIWSIngressModeCtxPool,
		},
	}

	serverErrCh := make(chan error, 2)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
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
		ginCtx.Set("api_key", &APIKey{ID: 21, GroupID: &groupID})
		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "test-token", firstMessage, nil)
	}))
	defer wsServer.Close()

	connA := dialOpenAIWSExecutionScopeClientWithHeaders(t, wsServer.URL, reqA.headers)
	defer func() { _ = connA.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connA, reqA.body)
	select {
	case <-gatedConn.sent:
	case <-time.After(3 * time.Second):
		t.Fatal("A 的请求应先到达上游")
	}

	connB := dialOpenAIWSExecutionScopeClientWithHeaders(t, wsServer.URL, reqB.headers)
	defer func() { _ = connB.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connB, reqB.body)
	readCtxB, cancelB := context.WithTimeout(context.Background(), 3*time.Second)
	_, completedB, readErrB := connB.Read(readCtxB)
	cancelB()
	require.NoError(t, readErrB, "B 必须正常完成")
	require.Equal(t, "resp_thread_b", gjson.GetBytes(completedB, "response.id").String())
	close(gatedConn.gate)

	readCtxA, cancelA := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelA()
	for {
		var completedA []byte
		_, completedA, aReadErr = connA.Read(readCtxA)
		if aReadErr != nil {
			break
		}
		require.Equal(t, "resp_thread_a", gjson.GetBytes(completedA, "response.id").String())
		if !expectPreempt {
			break
		}
		// 抢占关闭帧异步发送，已在飞的响应可能先到达；预期抢占时必须继续读到关闭帧。
	}
	cancelA()
	if aReadErr == nil {
		require.NoError(t, connA.Close(coderws.StatusNormalClosure, "done"))
	}
	require.NoError(t, connB.Close(coderws.StatusNormalClosure, "done"))

	for i := 0; i < 2; i++ {
		select {
		case err := <-serverErrCh:
			serverErrs = append(serverErrs, err)
		case <-time.After(5 * time.Second):
			t.Fatal("等待 ingress websocket 结束超时")
		}
	}
	return serverErrs, aReadErr
}

// runOpenAIWSCodexThreadPair 用 OAuth 账号（抢占只对 OAuth ctx_pool 生效）跑两条并发接入：
// A 的请求发到上游后 B 才接入并立即完成，B 完成后才放行 A 的上游事件。
// 返回 A 与 B 的服务端返回值、A 客户端读结果的错误。
func runOpenAIWSCodexThreadPair(t *testing.T, threadA, threadB string) (serverErrs []error, aReadErr error) {
	t.Helper()
	makeReq := func(threadID, content string) openAIWSCodexPairRequest {
		header := http.Header{}
		header.Set("session-id", "root-session")
		if threadID != "" {
			header.Set(openAIWSTurnMetadataHeader, `{"session_id":"root-session","thread_id":"`+threadID+`"}`)
		}
		return openAIWSCodexPairRequest{
			headers: header,
			body:    `{"type":"response.create","model":"gpt-5.1","stream":false,"input":[{"role":"user","content":"` + content + `"}]}`,
		}
	}
	return runOpenAIWSCodexRequestPair(t, makeReq(threadA, "thread a"), makeReq(threadB, "thread b"), threadA == threadB)
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_CodexThreadsDoNotPreemptEachOther(t *testing.T) {
	serverErrs, aReadErr := runOpenAIWSCodexThreadPair(t, "thread-a", "thread-b")
	require.NoError(t, aReadErr, "子智能体接入后父线程在飞的请求必须继续完成")
	for _, err := range serverErrs {
		require.NoError(t, err)
	}
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_SameCodexThreadStillPreempts(t *testing.T) {
	serverErrs, aReadErr := runOpenAIWSCodexThreadPair(t, "thread-a", "thread-a")
	require.Error(t, aReadErr, "同线程重连必须取代旧连接")
	var closeErr coderws.CloseError
	require.True(t, errors.As(aReadErr, &closeErr), "被取代的连接应收到关闭帧而不是裸断开: %v", aReadErr)
	require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
	require.Equal(t, openAIWSSessionPreemptedCloseReason, closeErr.Reason)
	preempted := 0
	for _, err := range serverErrs {
		if IsOpenAIWSSessionPreemptedError(err) {
			preempted++
		} else {
			require.NoError(t, err)
		}
	}
	require.Equal(t, 1, preempted, "应恰好有一条会话被抢占")
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_AsyncCompactionDoesNotPreemptSameThreadTurn(t *testing.T) {
	turnHeaders := http.Header{}
	turnHeaders.Set("session-id", "root-session")
	turnHeaders.Set(openAIWSThreadIDHeader, "thread-async")
	turnHeaders.Set(openAIWSTurnMetadataHeader, `{"session_id":"root-session","thread_id":"thread-async","request_kind":"turn"}`)
	turnReq := openAIWSCodexPairRequest{
		headers: turnHeaders,
		body:    `{"type":"response.create","model":"gpt-5.1","stream":false,"input":[{"role":"user","content":"foreground turn"}]}`,
	}

	t.Run("explicit request_kind compaction", func(t *testing.T) {
		compactionHeaders := http.Header{}
		compactionHeaders.Set("session-id", "root-session")
		compactionHeaders.Set(openAIWSThreadIDHeader, "thread-async")
		compactionHeaders.Set(openAIWSTurnMetadataHeader, `{"session_id":"root-session","thread_id":"thread-async","request_kind":"compaction"}`)
		compactionReq := openAIWSCodexPairRequest{
			headers: compactionHeaders,
			body:    `{"type":"response.create","model":"gpt-5.1","stream":false,"input":[{"role":"user","content":"history"},{"type":"compaction_trigger"}]}`,
		}

		serverErrs, aReadErr := runOpenAIWSCodexRequestPair(t, turnReq, compactionReq, false)
		require.NoError(t, aReadErr, "同线程并发 compaction 不得 1013 抢占在飞 turn")
		for _, err := range serverErrs {
			require.NoError(t, err)
		}
	})

	t.Run("compaction_trigger without request_kind", func(t *testing.T) {
		compactionHeaders := http.Header{}
		compactionHeaders.Set("session-id", "root-session")
		compactionHeaders.Set(openAIWSThreadIDHeader, "thread-async")
		compactionReq := openAIWSCodexPairRequest{
			headers: compactionHeaders,
			body:    `{"type":"response.create","model":"gpt-5.1","stream":false,"input":[{"role":"user","content":"history"},{"type":"compaction_trigger"}]}`,
		}

		serverErrs, aReadErr := runOpenAIWSCodexRequestPair(t, turnReq, compactionReq, false)
		require.NoError(t, aReadErr, "剥离 request_kind 后带 compaction_trigger 的同线程压缩也不得 1013 抢占在飞 turn")
		for _, err := range serverErrs {
			require.NoError(t, err)
		}
	})

	t.Run("same-thread turn reconnect still preempts with 1013", func(t *testing.T) {
		turnReconnect := openAIWSCodexPairRequest{
			headers: turnHeaders.Clone(),
			body:    `{"type":"response.create","model":"gpt-5.1","stream":false,"input":[{"role":"user","content":"foreground turn retry"}]}`,
		}

		serverErrs, aReadErr := runOpenAIWSCodexRequestPair(t, turnReq, turnReconnect, true)
		require.Error(t, aReadErr, "同线程 turn 重连仍必须 1013 抢占旧 turn 连接")
		var closeErr coderws.CloseError
		require.True(t, errors.As(aReadErr, &closeErr), "被抢占的 turn 应收到关闭帧: %v", aReadErr)
		require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
		require.Equal(t, openAIWSSessionPreemptedCloseReason, closeErr.Reason)
		preempted := 0
		for _, err := range serverErrs {
			if IsOpenAIWSSessionPreemptedError(err) {
				preempted++
			} else {
				require.NoError(t, err)
			}
		}
		require.Equal(t, 1, preempted, "应恰好有一条 turn 会话被抢占")
	})
}

func startOpenAIWSLineageTestServer(
	t *testing.T,
	conns []openAIWSClientConn,
	groupID int64,
	route func() (*Account, int64, string),
) (*OpenAIGatewayService, *httptest.Server, chan error) {
	t.Helper()
	cfg := newOpenAIWSExecutionScopeTestConfig()
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSQueueDialer{conns: conns})
	t.Cleanup(pool.Close)

	svc := &OpenAIGatewayService{
		cfg:                cfg,
		httpUpstream:       &httpUpstreamRecorder{},
		cache:              &stubGatewayCache{},
		openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:      NewCodexToolCorrector(),
		openaiWSPool:       pool,
		openaiWSStateStore: NewOpenAIWSStateStore(nil),
	}

	serverErrCh := make(chan error, len(conns))
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		acc, keyID, cred := route()
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "codex_cli_rs/0.177.3")
		ginCtx.Request = req
		ginCtx.Set("api_key", &APIKey{ID: keyID, GroupID: &groupID})

		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, acc, cred, firstMessage, nil)
	}))
	t.Cleanup(wsServer.Close)
	return svc, wsServer, serverErrCh
}

// 同一分组、同一 API Key、同一账号下，自动审核线程触发带 item ID 的 invalid_encrypted_content 后，
// 主线程（不同 thread_id）应仅剥离该条目并保留其余加密历史；路由回原账号或切到其他 API Key 时不受影响。
func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_InvalidEncryptedLineageTargetedAcrossThreads(t *testing.T) {
	gin.SetMode(gin.TestMode)

	reviewUpstream := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_review_1","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
			[]byte(`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_encrypted_content","message":"The encrypted content could not be verified."}}`),
			[]byte(`{"type":"response.failed","response":{"id":"resp_review_2","model":"gpt-6.3-astra","error":{"code":"invalid_encrypted_content","message":"The encrypted content for item cmp_bad could not be verified. Reason: Encrypted content item_id did not match the target item id."}}}`),
		},
	}
	mainUpstream := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_main_1","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_main_2","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	otherAccountUpstream := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_orig_acct","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	otherKeyUpstream := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_other_key","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}

	groupID := int64(9)
	oauthAccountB := &Account{
		ID:          601,
		Name:        "openai-oauth-b",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Credentials: map[string]any{"access_token": "tok-b"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}
	apiKeyAccountA := &Account{
		ID:          602,
		Name:        "openai-apikey-a",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Credentials: map[string]any{"api_key": "sk-a"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	var mu sync.Mutex
	activeAccount := oauthAccountB
	activeAPIKeyID := int64(21)

	svc, wsServer, serverErrCh := startOpenAIWSLineageTestServer(
		t,
		[]openAIWSClientConn{reviewUpstream, mainUpstream, otherAccountUpstream, otherKeyUpstream},
		groupID,
		func() (*Account, int64, string) {
			mu.Lock()
			defer mu.Unlock()
			cred := "tok-b"
			if activeAccount.ID == apiKeyAccountA.ID {
				cred = "sk-a"
			}
			return activeAccount, activeAPIKeyID, cred
		},
	)

	// 自动审核线程 turn2 先收泛化 error 再收点名 response.failed。
	connReview := dialOpenAIWSExecutionScopeClient(t, wsServer.URL, "thread-review")
	defer func() { _ = connReview.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connReview, `{"type":"response.create","model":"gpt-6.3-astra","store":false,"prompt_cache_key":"pc-1","input":[{"type":"message","role":"user","content":"warmup"}]}`)
	require.Equal(t, "response.completed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connReview), "type").String())

	writeOpenAIWSExecutionScopeRequest(t, connReview, `{"type":"response.create","model":"gpt-6.3-astra","store":false,"prompt_cache_key":"pc-1","input":[{"type":"compaction","id":"cmp_bad","encrypted_content":"enc-cmp-bad"},{"type":"compaction","id":"cmp_good","encrypted_content":"enc-cmp-good"},{"type":"message","role":"user","content":"review"}]}`)
	require.Equal(t, "error", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connReview), "type").String())
	require.Equal(t, "response.failed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connReview), "type").String())
	require.NoError(t, connReview.Close(coderws.StatusNormalClosure, "done"))
	require.NoError(t, <-serverErrCh)

	// 同线程记录中不应带入未失效的 cmp_good。
	reviewHdrCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	reviewHdrReq := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	reviewHdrReq.Header.Set("session-id", "root-session")
	reviewHdrReq.Header.Set(openAIWSTurnMetadataHeader, `{"session_id":"root-session","thread_id":"thread-review"}`)
	reviewHdrCtx.Request = reviewHdrReq
	reviewScope, _ := resolveOpenAIWSExecutionScope(reviewHdrCtx, nil, 21)
	reviewDigests := svc.invalidEncryptedContentDigestsForAccount(groupID, reviewScope, 21, oauthAccountB.ID)
	require.Contains(t, reviewDigests, openAIEncryptedContentDigest("enc-cmp-bad"))
	require.NotContains(t, reviewDigests, openAIEncryptedContentDigest("enc-cmp-good"))

	// 主线程只剥离 cmp_bad，其余 compaction 与 reasoning 保留。
	mainPayload := `{"type":"response.create","model":"gpt-6.3-astra","store":false,"prompt_cache_key":"pc-1","input":[` +
		`{"type":"compaction","id":"cmp_bad","encrypted_content":"enc-cmp-bad"},` +
		`{"type":"compaction","id":"cmp_good","encrypted_content":"enc-cmp-good"},` +
		`{"type":"reasoning","id":"rs_1","encrypted_content":"enc-rs-1","summary":[{"type":"summary_text","text":"s1"}]},` +
		`{"type":"reasoning","id":"rs_2","encrypted_content":"enc-rs-2","summary":[{"type":"summary_text","text":"s2"}]},` +
		`{"type":"message","role":"user","content":"main turn"}]}`
	connMain := dialOpenAIWSExecutionScopeClient(t, wsServer.URL, "thread-main")
	defer func() { _ = connMain.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connMain, mainPayload)
	require.Equal(t, "response.completed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connMain), "type").String())

	writeOpenAIWSExecutionScopeRequest(t, connMain, `{"type":"response.create","model":"gpt-6.3-astra","store":false,"input":[{"type":"compaction","id":"cmp_good","encrypted_content":"enc-cmp-good"},{"type":"message","role":"user","content":"follow up"}]}`)
	require.Equal(t, "response.completed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connMain), "type").String())
	require.NoError(t, connMain.Close(coderws.StatusNormalClosure, "done"))
	require.NoError(t, <-serverErrCh)

	mainInput := gjson.GetBytes(captureOpenAIWSWrite(t, mainUpstream, 0), "input").Array()
	require.Len(t, mainInput, 4)
	require.Equal(t, "cmp_good", mainInput[0].Get("id").String())
	require.Equal(t, "enc-cmp-good", mainInput[0].Get("encrypted_content").String())
	require.Equal(t, "rs_1", mainInput[1].Get("id").String())
	require.Equal(t, "enc-rs-1", mainInput[1].Get("encrypted_content").String())
	require.Equal(t, "rs_2", mainInput[2].Get("id").String())
	require.Equal(t, "enc-rs-2", mainInput[2].Get("encrypted_content").String())

	followUpInput := gjson.GetBytes(captureOpenAIWSWrite(t, mainUpstream, 1), "input").Array()
	require.Len(t, followUpInput, 2)
	require.Equal(t, "cmp_good", followUpInput[0].Get("id").String())

	// 切回原账号或换 API Key 时不剥离。
	mu.Lock()
	activeAccount = apiKeyAccountA
	activeAPIKeyID = 21
	mu.Unlock()
	connOrigAcct := dialOpenAIWSExecutionScopeClient(t, wsServer.URL, "thread-review")
	defer func() { _ = connOrigAcct.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connOrigAcct, mainPayload)
	require.Equal(t, "response.completed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connOrigAcct), "type").String())
	require.NoError(t, connOrigAcct.Close(coderws.StatusNormalClosure, "done"))
	require.NoError(t, <-serverErrCh)
	require.Len(t, gjson.GetBytes(captureOpenAIWSWrite(t, otherAccountUpstream, 0), "input").Array(), 5)

	mu.Lock()
	activeAccount = oauthAccountB
	activeAPIKeyID = 99
	mu.Unlock()
	connOtherKey := dialOpenAIWSExecutionScopeClient(t, wsServer.URL, "thread-other-key")
	defer func() { _ = connOtherKey.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connOtherKey, mainPayload)
	require.Equal(t, "response.completed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connOtherKey), "type").String())
	require.NoError(t, connOtherKey.Close(coderws.StatusNormalClosure, "done"))
	require.NoError(t, <-serverErrCh)
	require.Len(t, gjson.GetBytes(captureOpenAIWSWrite(t, otherKeyUpstream, 0), "input").Array(), 5)
}

// 同一 thread-id 下 guardian lane 仅通过 response.failed 报点名错误时，主线程应共享该精准剥离；
// 含多个密文项且未点名具体条目的错误则保持在当前线程内，不跨线程外溢。
func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_InvalidEncryptedLineageLaneAndUntargetedBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)

	guardianUpstream := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.failed","response":{"id":"resp_guardian_fail","model":"gpt-6.3-astra","error":{"code":"invalid_encrypted_content","message":"The encrypted content for item cmp_lane could not be verified."}}}`),
		},
	}
	mainAfterGuardian := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_main_ok","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	untargetedUpstream := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_encrypted_content","message":"The encrypted content could not be verified"}}`),
			[]byte(`{"type":"response.failed","response":{"id":"resp_untargeted_fail","model":"gpt-6.3-astra","error":{"code":"invalid_encrypted_content","message":"The encrypted content could not be verified"}}}`),
		},
	}
	siblingAfterUntargeted := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_sibling_untargeted","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}

	groupID := int64(9)
	account := &Account{
		ID:          604,
		Name:        "openai-oauth-lane",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Credentials: map[string]any{"access_token": "tok-lane"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	_, wsServer, serverErrCh := startOpenAIWSLineageTestServer(
		t,
		[]openAIWSClientConn{guardianUpstream, mainAfterGuardian, untargetedUpstream, siblingAfterUntargeted},
		groupID,
		func() (*Account, int64, string) {
			return account, 21, "tok-lane"
		},
	)

	dialWithHeaders := func(hdr http.Header) *coderws.Conn {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), &coderws.DialOptions{HTTPHeader: hdr})
		require.NoError(t, err)
		return conn
	}

	guardianHdr := make(http.Header)
	guardianHdr.Set("session-id", "root-session")
	guardianHdr.Set("thread-id", "shared-thread")
	guardianHdr.Set("x-openai-subagent", "guardian")
	connGuardian := dialWithHeaders(guardianHdr)
	defer func() { _ = connGuardian.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connGuardian, `{"type":"response.create","model":"gpt-6.3-astra","store":false,"input":[{"type":"compaction","id":"cmp_lane","encrypted_content":"enc-lane"},{"type":"message","role":"user","content":"check"}]}`)
	require.Equal(t, "response.failed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connGuardian), "type").String())
	require.NoError(t, connGuardian.Close(coderws.StatusNormalClosure, "done"))
	require.NoError(t, <-serverErrCh)

	mainHdr := make(http.Header)
	mainHdr.Set("session-id", "root-session")
	mainHdr.Set("thread-id", "shared-thread")
	connMain := dialWithHeaders(mainHdr)
	defer func() { _ = connMain.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connMain, `{"type":"response.create","model":"gpt-6.3-astra","store":false,"input":[{"type":"compaction","id":"cmp_lane","encrypted_content":"enc-lane"},{"type":"message","role":"user","content":"proceed"}]}`)
	require.Equal(t, "response.completed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connMain), "type").String())
	require.NoError(t, connMain.Close(coderws.StatusNormalClosure, "done"))
	require.NoError(t, <-serverErrCh)
	require.Len(t, gjson.GetBytes(captureOpenAIWSWrite(t, mainAfterGuardian, 0), "input").Array(), 1)

	multiUntargeted := `{"type":"response.create","model":"gpt-6.3-astra","store":false,"input":[` +
		`{"type":"compaction","id":"cmp_u1","encrypted_content":"enc-u1"},` +
		`{"type":"compaction","id":"cmp_u2","encrypted_content":"enc-u2"},` +
		`{"type":"message","role":"user","content":"work"}]}`
	connU1 := dialOpenAIWSExecutionScopeClient(t, wsServer.URL, "thread-u1")
	defer func() { _ = connU1.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connU1, multiUntargeted)
	readOpenAIWSExecutionScopeEvent(t, connU1)
	readOpenAIWSExecutionScopeEvent(t, connU1)
	require.NoError(t, connU1.Close(coderws.StatusNormalClosure, "done"))
	require.NoError(t, <-serverErrCh)

	connU2 := dialOpenAIWSExecutionScopeClient(t, wsServer.URL, "thread-u2")
	defer func() { _ = connU2.CloseNow() }()
	writeOpenAIWSExecutionScopeRequest(t, connU2, multiUntargeted)
	require.Equal(t, "response.completed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, connU2), "type").String())
	require.NoError(t, connU2.Close(coderws.StatusNormalClosure, "done"))
	require.NoError(t, <-serverErrCh)
	require.Len(t, gjson.GetBytes(captureOpenAIWSWrite(t, siblingAfterUntargeted, 0), "input").Array(), 3)
}
