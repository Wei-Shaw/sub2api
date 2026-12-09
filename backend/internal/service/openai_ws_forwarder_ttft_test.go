package service

import (
	"context"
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

// TestOpenAIWSStreamDataStartsTTFT pins the shared WebSocket first-token rule:
// the configured openai_ttft_mode decides when a Responses WS frame starts the
// TTFT clock, exactly like SSE and the WSv2 passthrough relay.
func TestOpenAIWSStreamDataStartsTTFT(t *testing.T) {
	const (
		reasoningItemAdded = `{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_test","type":"reasoning","summary":[]}}`
		visibleTextDelta   = `{"type":"response.output_text.delta","output_index":1,"delta":"Hi"}`
		emptyTextDelta     = `{"type":"response.output_text.delta","output_index":1,"delta":""}`
		created            = `{"type":"response.created","response":{"id":"resp_test"}}`
		inProgress         = `{"type":"response.in_progress","response":{"id":"resp_test"}}`
		keepalive          = `{"type":"keepalive"}`
		codexRateLimits    = `{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":1}}}`
		completedVisible   = `{"type":"response.completed","response":{"id":"resp_test","output":[{"type":"message","content":[{"type":"output_text","text":"Hi"}]}]}}`
		doneVisible        = `{"type":"response.done","response":{"id":"resp_test","output":[{"type":"message","content":[{"type":"output_text","text":"Hi"}]}]}}`
		failed             = `{"type":"response.failed","response":{"id":"resp_test","status":"failed","error":{"code":"server_error","message":"boom"}}}`
		bareError          = `{"type":"error","error":{"code":"server_error","message":"boom"}}`
		untypedFrame       = `{"response":{"id":"resp_test"}}`
		messageItemAdded   = `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_test","type":"message","content":[{"type":"output_text","text":"Hi"}]}}`
	)

	tests := []struct {
		name      string
		eventType string
		message   string
		mode      string
		want      bool
	}{
		{
			name:      "semantic_reasoning_item_added_starts_clock",
			eventType: "response.output_item.added",
			message:   reasoningItemAdded,
			mode:      OpenAITTFTModeSemantic,
			want:      true,
		},
		{
			name:      "visible_reasoning_item_added_does_not_start_clock",
			eventType: "response.output_item.added",
			message:   reasoningItemAdded,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		{
			name:      "visible_text_delta_starts_clock",
			eventType: "response.output_text.delta",
			message:   visibleTextDelta,
			mode:      OpenAITTFTModeVisible,
			want:      true,
		},
		{
			name:      "visible_empty_text_delta_does_not_start_clock",
			eventType: "response.output_text.delta",
			message:   emptyTextDelta,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		{
			name:      "semantic_created_does_not_start_clock",
			eventType: "response.created",
			message:   created,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		{
			name:      "visible_created_does_not_start_clock",
			eventType: "response.created",
			message:   created,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		{
			name:      "semantic_in_progress_does_not_start_clock",
			eventType: "response.in_progress",
			message:   inProgress,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		{
			name:      "visible_in_progress_does_not_start_clock",
			eventType: "response.in_progress",
			message:   inProgress,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		{
			name:      "semantic_keepalive_does_not_start_clock",
			eventType: "keepalive",
			message:   keepalive,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		{
			name:      "visible_keepalive_does_not_start_clock",
			eventType: "keepalive",
			message:   keepalive,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		{
			name:      "semantic_codex_rate_limits_does_not_start_clock",
			eventType: "codex.rate_limits",
			message:   codexRateLimits,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		{
			name:      "visible_codex_rate_limits_does_not_start_clock",
			eventType: "codex.rate_limits",
			message:   codexRateLimits,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		// Terminal frames carry the whole turn's output. They must never start
		// the clock even when a visible payload would otherwise qualify.
		{
			name:      "semantic_completed_does_not_start_clock",
			eventType: "response.completed",
			message:   completedVisible,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		{
			name:      "visible_completed_does_not_start_clock",
			eventType: "response.completed",
			message:   completedVisible,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		{
			name:      "semantic_done_does_not_start_clock",
			eventType: "response.done",
			message:   doneVisible,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		{
			name:      "visible_done_does_not_start_clock",
			eventType: "response.done",
			message:   doneVisible,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		{
			name:      "semantic_failed_does_not_start_clock",
			eventType: "response.failed",
			message:   failed,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		{
			name:      "visible_failed_does_not_start_clock",
			eventType: "response.failed",
			message:   failed,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		{
			name:      "semantic_error_does_not_start_clock",
			eventType: "error",
			message:   bareError,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		{
			name:      "visible_error_does_not_start_clock",
			eventType: "error",
			message:   bareError,
			mode:      OpenAITTFTModeVisible,
			want:      false,
		},
		// An untyped frame cannot be classified; it must not start the clock as
		// an implicit "semantic" event.
		{
			name:      "semantic_untyped_frame_does_not_start_clock",
			eventType: "",
			message:   untypedFrame,
			mode:      OpenAITTFTModeSemantic,
			want:      false,
		},
		// Semantic mode counts the first non-metadata frame even without visible
		// text, while visible mode needs real output content to qualify.
		{
			name:      "semantic_empty_text_delta_starts_clock",
			eventType: "response.output_text.delta",
			message:   emptyTextDelta,
			mode:      OpenAITTFTModeSemantic,
			want:      true,
		},
		{
			name:      "semantic_message_item_added_starts_clock",
			eventType: "response.output_item.added",
			message:   messageItemAdded,
			mode:      OpenAITTFTModeSemantic,
			want:      true,
		},
		{
			name:      "visible_message_item_added_starts_clock",
			eventType: "response.output_item.added",
			message:   messageItemAdded,
			mode:      OpenAITTFTModeVisible,
			want:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, openAIWSStreamDataStartsTTFT(tt.eventType, []byte(tt.message), tt.mode))
		})
	}
}

// TestProxyOpenAIWSHTTPBridgeTurnFirstTokenFollowsTTFTMode drives the HTTP
// bridge read loop with a reasoning-only preamble and checks that the recorded
// first-token time follows openai_ttft_mode. The stream ends without a terminal
// event, so the turn returns an error alongside its partial result; only the
// presence of FirstTokenMs is asserted, never a wall-clock value.
func TestProxyOpenAIWSHTTPBridgeTurnFirstTokenFollowsTTFTMode(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_ttft"}}`,
		"",
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"rs_ttft","type":"reasoning","summary":[]}}`,
		"",
	}, "\n")

	for _, tc := range []struct {
		name         string
		mode         string
		wantFirstTok bool
	}{
		{name: "semantic", mode: OpenAITTFTModeSemantic, wantFirstTok: true},
		{name: "visible", mode: OpenAITTFTModeVisible, wantFirstTok: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: tc.mode, expiresAt: time.Now().Add(time.Minute).UnixNano()})
			t.Cleanup(func() {
				gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: OpenAITTFTModeSemantic, expiresAt: time.Now().Add(time.Minute).UnixNano()})
			})

			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(body)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{ID: 9306, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
			var writes [][]byte

			// A continuation turn commits staged events to the client; on turn 1
			// the bridge would fail over before returning a result because the
			// reasoning-only preamble writes nothing downstream.
			result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
				context.Background(), c, account, "sk-test", payload, len(payload),
				"gpt-5", "", "", "", "", 2,
				nil,
				func(message []byte) error {
					writes = append(writes, append([]byte(nil), message...))
					return nil
				},
			)

			require.NotNil(t, result)
			require.Error(t, err)
			require.Contains(t, err.Error(), "ended before terminal event")
			// The TTFT mode only changes when the clock starts; both modes relay
			// the same preamble frames to the client.
			require.Len(t, writes, 2)
			if tc.wantFirstTok {
				require.NotNil(t, result.FirstTokenMs)
			} else {
				require.Nil(t, result.FirstTokenMs)
			}
		})
	}
}

// TestProxyResponsesWebSocketFromClientFirstTokenFollowsTTFTMode covers the
// native ctx_pool ingress relay: a reasoning-only turn must record a first-token
// time under semantic mode and none under visible mode.
func TestProxyResponsesWebSocketFromClientFirstTokenFollowsTTFTMode(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name         string
		mode         string
		wantFirstTok bool
	}{
		{name: "semantic", mode: OpenAITTFTModeSemantic, wantFirstTok: true},
		{name: "visible", mode: OpenAITTFTModeVisible, wantFirstTok: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: tc.mode, expiresAt: time.Now().Add(time.Minute).UnixNano()})
			t.Cleanup(func() {
				gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: OpenAITTFTModeSemantic, expiresAt: time.Now().Add(time.Minute).UnixNano()})
			})

			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.OAuthEnabled = true
			cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
			cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

			captureConn := &openAIWSCaptureConn{
				events: [][]byte{
					[]byte(`{"type":"response.created","response":{"id":"resp_ingress_ttft","model":"gpt-5.1"}}`),
					[]byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_ingress_ttft","type":"reasoning","summary":[]}}`),
					[]byte(`{"type":"response.completed","response":{"id":"resp_ingress_ttft","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
				},
			}
			pool := newOpenAIWSConnPool(cfg)
			pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn})

			svc := &OpenAIGatewayService{
				cfg:              cfg,
				httpUpstream:     &httpUpstreamRecorder{},
				cache:            &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
				toolCorrector:    NewCodexToolCorrector(),
				openaiWSPool:     pool,
			}

			account := &Account{
				ID:          9306,
				Name:        "openai-ingress-ttft-mode",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{
					"api_key": "sk-test",
				},
				Extra: map[string]any{
					"responses_websockets_v2_enabled": true,
				},
			}
			// Guard the transport under test: with SSE-to-WS ingress disabled and
			// no previous_response_id, this must stay on the native ctx_pool path
			// instead of silently drifting to the http_bridge (both now share the
			// same first-token rule, so a drift would still pass).
			require.False(t, svc.shouldBridgeOpenAIWSHTTP(account, 64, ""))

			serverErrCh := make(chan error, 1)
			resultCh := make(chan *OpenAIForwardResult, 1)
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
					serverErrCh <- err
					return
				}
				defer func() {
					_ = conn.CloseNow()
				}()

				recorder := httptest.NewRecorder()
				ginCtx, _ := gin.CreateTestContext(recorder)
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

				serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, hooks)
			}))
			defer wsServer.Close()

			dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
			clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
			cancelDial()
			require.NoError(t, err)
			defer func() {
				_ = clientConn.CloseNow()
			}()

			writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
			require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","stream":false}`)))
			cancelWrite()

			readUntilCompleted := func() {
				for {
					readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
					msgType, message, readErr := clientConn.Read(readCtx)
					cancelRead()
					require.NoError(t, readErr)
					require.Equal(t, coderws.MessageText, msgType)
					if gjson.GetBytes(message, "type").String() == "response.completed" {
						return
					}
				}
			}
			readUntilCompleted()

			var result *OpenAIForwardResult
			select {
			case result = <-resultCh:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for the ingress turn result")
			}
			require.NotNil(t, result)
			require.Equal(t, "response.completed", result.UpstreamTerminalEvent)
			if tc.wantFirstTok {
				require.NotNil(t, result.FirstTokenMs)
			} else {
				require.Nil(t, result.FirstTokenMs)
			}

			_ = clientConn.Close(coderws.StatusNormalClosure, "done")
			select {
			case serverErr := <-serverErrCh:
				require.NoError(t, serverErr)
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for the ingress websocket to finish")
			}
		})
	}
}

// openAIWSReadGateConn blocks the upstream read loop after a fixed number of
// frames so a test can observe what the forwarder has already written to the
// client at that point.
type openAIWSReadGateConn struct {
	*openAIWSCaptureConn
	gateAfterReads int
	reads          int
	afterRead      chan struct{}
	afterReadOnce  sync.Once
	release        chan struct{}
}

func (c *openAIWSReadGateConn) ReadMessage(ctx context.Context) ([]byte, error) {
	if c.reads == c.gateAfterReads {
		c.afterReadOnce.Do(func() { close(c.afterRead) })
		select {
		case <-c.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c.reads++
	return c.openAIWSCaptureConn.ReadMessage(ctx)
}

// TestForwardOpenAIWSV2SemanticReasoningAnnouncementStaysBuffered guards the
// decoupling of downstream buffering from the TTFT clock: under semantic mode
// the reasoning-item announcement starts the clock, but it must still be
// buffered with the turn preamble until the first token event.
func TestForwardOpenAIWSV2SemanticReasoningAnnouncementStaysBuffered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: OpenAITTFTModeSemantic, expiresAt: time.Now().Add(time.Minute).UnixNano()})
	t.Cleanup(func() {
		gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: OpenAITTFTModeSemantic, expiresAt: time.Now().Add(time.Minute).UnixNano()})
	})

	captureConn := &openAIWSReadGateConn{
		openAIWSCaptureConn: &openAIWSCaptureConn{events: [][]byte{
			[]byte(`{"type":"response.created","response":{"id":"resp_buffer","status":"in_progress"},"sequence_number":1}`),
			[]byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_buffer","type":"reasoning","summary":[]},"sequence_number":2}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_buffer","status":"completed","usage":{"input_tokens":1,"output_tokens":1}},"sequence_number":3}`),
		}},
		gateAfterReads: 2,
		afterRead:      make(chan struct{}),
		release:        make(chan struct{}),
	}

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	// Keep the upstream read timeout well above the 5s test waits below: a read
	// timeout would surface as a retryable read_event, the retry would acquire
	// the same gated connection, and a second gate hit would panic on a closed
	// channel before the test could finish.
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 20
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSSingleConnDialer{conn: captureConn})
	svc := &OpenAIGatewayService{
		cfg:              cfg,
		cache:            &stubGatewayCache{},
		httpUpstream:     &httpUpstreamRecorder{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		openaiWSPool:     pool,
		toolCorrector:    NewCodexToolCorrector(),
	}
	account := &Account{
		ID:          9307,
		Name:        "ws-semantic-buffering",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	groupID := int64(1)
	c.Set("api_key", &APIKey{GroupID: &groupID})

	type forwardOutcome struct {
		result *OpenAIForwardResult
		err    error
	}
	outcomeCh := make(chan forwardOutcome, 1)
	go func() {
		result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6-sol","stream":true,"input":"hello"}`))
		outcomeCh <- forwardOutcome{result: result, err: err}
	}()

	var releaseOnce sync.Once
	releaseGate := func() { releaseOnce.Do(func() { close(captureConn.release) }) }
	t.Cleanup(releaseGate)

	select {
	case <-captureConn.afterRead:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the reasoning announcement frame")
	}
	require.Empty(t, recorder.Body.String(), "semantic TTFT must not flush the reasoning announcement before the first token event")
	releaseGate()

	var outcome forwardOutcome
	select {
	case outcome = <-outcomeCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the forward result")
	}
	require.NoError(t, outcome.err)
	require.NotNil(t, outcome.result)
	require.NotNil(t, outcome.result.FirstTokenMs)
	assertOpenAISSEFrames(t, recorder.Body.String(), []string{
		"response.created",
		"response.output_item.added",
		"response.completed",
	})
}
