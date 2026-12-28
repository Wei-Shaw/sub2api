//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesWSBridgeHistoryConcurrentProcessBudget(t *testing.T) {
	const connections = 12
	reserved := make(chan *ResponsesWSBridgeHistory, connections)
	var workers sync.WaitGroup
	for range connections {
		workers.Go(func() {
			history := &ResponsesWSBridgeHistory{}
			if history.TryReserve(ResponsesWSBridgeHistoryLimit) {
				reserved <- history
			}
		})
	}
	workers.Wait()
	close(reserved)
	require.Len(t, reserved, responsesWSBridgeProcessHistoryLimit/ResponsesWSBridgeHistoryLimit)
	for history := range reserved {
		history.Release(ResponsesWSBridgeHistoryLimit)
	}
	require.Zero(t, sharedResponsesWSBridgeHistory.bytes.Load())

	probe := &ResponsesWSBridgeHistory{}
	require.False(t, probe.TryReserve(ResponsesWSBridgeHistoryLimit+1))
	require.True(t, probe.TryReserve(ResponsesWSBridgeHistoryLimit))
	probe.Release(ResponsesWSBridgeHistoryLimit)
}

func TestOpenAIWSHTTPBridgeHistoryOverLimitReconnectsWithFullInput(t *testing.T) {
	for _, scope := range []string{"connection", "process"} {
		t.Run(scope, func(t *testing.T) {
			const free = 300
			firstConnectionHistory := &ResponsesWSBridgeHistory{}
			switch scope {
			case "connection":
				require.True(t, firstConnectionHistory.TryReserve(ResponsesWSBridgeHistoryLimit-free))
				t.Cleanup(func() { firstConnectionHistory.Release(ResponsesWSBridgeHistoryLimit - free) })
			case "process":
				for i := 0; i < responsesWSBridgeProcessHistoryLimit/ResponsesWSBridgeHistoryLimit; i++ {
					history := &ResponsesWSBridgeHistory{}
					size := ResponsesWSBridgeHistoryLimit
					if i == 0 {
						size -= free
					}
					require.True(t, history.TryReserve(size))
					t.Cleanup(func() { history.Release(size) })
				}
			}
			processBytes := sharedResponsesWSBridgeHistory.bytes.Load()
			overflows := sharedResponsesWSBridgeHistory.overflows.Load()

			response := func(id, output string) *http.Response {
				sse := fmt.Sprintf("data: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"output\":%s}}\n\n", id, output)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
				}
			}
			// A plain assistant message belongs only to the account-failover
			// sequence. Its size alone must invalidate the replay snapshot.
			output := fmt.Sprintf(`[{"type":"message","id":"assistant","role":"assistant","content":[{"type":"output_text","text":%q}]}]`,
				strings.Repeat("x", free))
			upstream := &httpUpstreamRecorder{responses: []*http.Response{
				response("resp_first", output),
				response("resp_retried", "[]"),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{
				ID: 71, Platform: PlatformGrok, Type: AccountTypeOAuth,
				Credentials: map[string]any{"base_url": xai.DefaultCLIBaseURL},
			}

			done := make(chan error, 2)
			wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				_, firstMessage, err := conn.Read(r.Context())
				if err != nil {
					done <- err
					return
				}
				ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
				ginCtx.Request = r
				hooks := &OpenAIWSIngressHooks{BridgeHistory: firstConnectionHistory}
				if r.URL.Path == "/retry" {
					hooks.BridgeHistory = nil
				}
				err = svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "access-token", firstMessage, hooks)
				var closeErr *OpenAIWSClientCloseError
				if errors.As(err, &closeErr) {
					_ = conn.Close(closeErr.StatusCode(), closeErr.Reason())
				}
				done <- err
			}))
			defer wsServer.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dial := func(path string) *coderws.Conn {
				conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(wsServer.URL, "http")+path, nil)
				require.NoError(t, err)
				t.Cleanup(func() { _ = conn.CloseNow() })
				return conn
			}
			send := func(conn *coderws.Conn, frame string) {
				require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(frame)))
			}
			readCompleted := func(conn *coderws.Conn, id string) {
				_, frame, err := conn.Read(ctx)
				require.NoError(t, err)
				require.Equal(t, "response.completed", gjson.GetBytes(frame, "type").String())
				require.Equal(t, id, gjson.GetBytes(frame, "response.id").String())
			}

			first := dial("/")
			send(first, `{"type":"response.create","model":"grok","input":"first"}`)
			readCompleted(first, "resp_first")
			send(first, `{"type":"response.create","model":"grok","previous_response_id":"resp_first","input":"second"}`)
			_, _, err := first.Read(ctx)
			require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(err))
			require.ErrorIs(t, <-done, ErrResponsesWSBridgeHistoryLimit)
			require.Equal(t, processBytes, sharedResponsesWSBridgeHistory.bytes.Load())
			require.Equal(t, overflows+1, sharedResponsesWSBridgeHistory.overflows.Load())
			require.Len(t, upstream.requests, 1)

			retry := dial("/retry")
			send(retry, `{"type":"response.create","model":"grok","input":[{"type":"message","role":"user","content":"first"},{"type":"message","role":"user","content":"second"}]}`)
			readCompleted(retry, "resp_retried")
			require.NoError(t, retry.Close(coderws.StatusNormalClosure, ""))
			require.NoError(t, <-done)
			require.Len(t, upstream.requests, 2)
			require.Len(t, gjson.GetBytes(upstream.bodies[1], "input").Array(), 2)
			require.False(t, gjson.GetBytes(upstream.bodies[1], "previous_response_id").Exists())
			require.Equal(t, processBytes, sharedResponsesWSBridgeHistory.bytes.Load())
		})
	}
}

func bridgeHistoryTestResponse(status int, body string) *http.Response {
	contentType := "text/event-stream"
	if status != http.StatusOK {
		contentType = "application/json"
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func bridgeHistoryTestCompleted(id string) string {
	return fmt.Sprintf("data: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"output\":[]}}\n\n", id)
}

func TestOpenAIWSHTTPBridgeCompactionContinuation(t *testing.T) {
	const compacted = `{"type":"compaction","id":"cmp_1","encrypted_content":"opaque"}`
	const update = `{"type":"configuration_update","reasoning":{"effort":"high"}}`
	const next = `{"type":"message","role":"user","content":"next"}`
	const trigger = `{"type":"compaction_trigger"}`
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		bridgeHistoryTestResponse(http.StatusOK, bridgeHistoryTestCompleted("resp_first")),
		bridgeHistoryTestResponse(http.StatusOK, `data: {"type":"response.completed","response":{"id":"resp_compact","output":[`+compacted+`,`+update+`]}}`+"\n\n"),
		bridgeHistoryTestResponse(http.StatusOK, bridgeHistoryTestCompleted("resp_next")),
		bridgeHistoryTestResponse(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`),
	}}
	cfg := newWSFailLoudTestConfig()
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	svc := &OpenAIGatewayService{
		cfg: cfg, httpUpstream: upstream, cache: &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
	}
	account := &Account{
		ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
		Schedulable: true, Concurrency: 1, Credentials: map[string]any{"access_token": "test-token"},
		Extra: map[string]any{
			"openai_oauth_responses_websockets_v2_enabled": true,
			"openai_oauth_responses_websockets_v2_mode":    OpenAIWSIngressModeHTTPBridge,
		},
	}
	server, done := startWSIngressTestServer(t, svc, account)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()

	send := func(parent, input string) {
		t.Helper()
		frame := fmt.Sprintf(`{"type":"response.create","model":"gpt-5.1","store":false,"previous_response_id":%q,"input":[%s]}`, parent, input)
		require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(frame)))
	}
	for _, turn := range []struct{ parent, input, id string }{
		{"", `{"type":"message","role":"user","content":"first"}`, "resp_first"},
		{"resp_first", trigger, "resp_compact"},
		{"resp_compact", next, "resp_next"},
	} {
		send(turn.parent, turn.input)
		_, event, err := client.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, turn.id, gjson.GetBytes(event, "response.id").String())
	}
	// A fresh compaction must still work, including a retry on another account.
	send("resp_next", trigger)
	select {
	case err = <-done:
	case <-ctx.Done():
		t.Fatal("waiting for bridge failover")
	}
	require.Len(t, upstream.bodies, 4)
	require.Equal(t, "compaction_trigger", gjson.GetBytes(upstream.bodies[1], "input.1.type").String())
	require.JSONEq(t, "["+compacted+","+update+","+next+"]", gjson.GetBytes(upstream.bodies[2], "input").Raw)
	retry, ok := OpenAIWSCurrentTurnRetryPayload(err)
	require.True(t, ok, "expected retry payload, got %v", err)
	for _, body := range [][]byte{upstream.bodies[3], retry} {
		require.JSONEq(t, "["+compacted+","+update+","+next+","+trigger+"]", gjson.GetBytes(body, "input").Raw)
	}
}

func TestOpenAIWSHTTPBridgeCompactionHistory(t *testing.T) {
	message := json.RawMessage(`{"type":"message","content":"compaction_trigger"}`)
	trigger := json.RawMessage(`{"type":"compaction_trigger"}`)
	assistant := json.RawMessage(`{"type":"message","role":"assistant","content":"prior"}`)
	summary := json.RawMessage(`{"type":"compaction_summary","encrypted_content":"opaque"}`)
	input := []json.RawMessage{message, trigger}
	failover := []json.RawMessage{message, assistant, trigger}

	// No compacted output: preserve the different histories without replaying the command.
	normal, retry := openAIWSBridgeNextHistory(PlatformOpenAI, input, failover, &OpenAIForwardResult{})
	require.Equal(t, []json.RawMessage{message}, normal)
	require.Equal(t, []json.RawMessage{message, assistant}, retry)
	require.Equal(t, trigger, input[1])
	require.Equal(t, trigger, failover[2])

	result := &OpenAIForwardResult{wsAccountFailoverReplayInput: []json.RawMessage{assistant, summary}}
	normal, retry = openAIWSBridgeNextHistory(PlatformOpenAI, input, failover, result)
	require.Equal(t, []json.RawMessage{summary}, normal)
	require.Equal(t, normal, retry)

	// Mentioning the command in message text must not change ordinary replay.
	normal, retry = openAIWSBridgeNextHistory(PlatformOpenAI, input[:1], input[:1], result)
	require.Equal(t, []json.RawMessage{message}, normal)
	require.Equal(t, []json.RawMessage{message, assistant, summary}, retry)
}

func TestResponsesWSBridgeReplayUnionBytes(t *testing.T) {
	shared := []json.RawMessage{json.RawMessage(`{"a":1}`), json.RawMessage(`{"b":2}`)}
	require.Equal(t, ResponsesWSBridgeReplayItemsBytes(shared), ResponsesWSBridgeReplayUnionBytes(shared, shared))
	require.Zero(t, ResponsesWSBridgeReplayUnionBytes(nil, nil))

	extended := append(append([]json.RawMessage(nil), shared...), json.RawMessage(`{"c":3}`))
	want := ResponsesWSBridgeReplayItemsBytes(extended) + len(shared)*responsesWSBridgeHistoryItemOverhead
	require.Equal(t, want, ResponsesWSBridgeReplayUnionBytes(extended, shared))

	distinct := []json.RawMessage{json.RawMessage(`{"a":1}`)}
	require.Equal(t, ResponsesWSBridgeReplayItemsBytes(shared)+ResponsesWSBridgeReplayItemsBytes(distinct),
		ResponsesWSBridgeReplayUnionBytes(shared, distinct))
}

// An independent turn that is not retained in history must still be able to
// fail over to another account with the current turn's input.
func TestOpenAIWSHTTPBridgeUncachedIndependentTurnKeepsFailoverRetryPayload(t *testing.T) {
	const free = 1000
	connHistory := &ResponsesWSBridgeHistory{}
	require.True(t, connHistory.TryReserve(ResponsesWSBridgeHistoryLimit-free))
	t.Cleanup(func() { connHistory.Release(ResponsesWSBridgeHistoryLimit - free) })
	processBytes := sharedResponsesWSBridgeHistory.bytes.Load()

	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		bridgeHistoryTestResponse(http.StatusOK, bridgeHistoryTestCompleted("resp_first")),
		bridgeHistoryTestResponse(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 72, Platform: PlatformGrok, Type: AccountTypeOAuth,
		Credentials: map[string]any{"base_url": xai.DefaultCLIBaseURL},
	}

	done := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, firstMessage, err := conn.Read(r.Context())
		if err != nil {
			done <- err
			return
		}
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ginCtx.Request = r
		hooks := &OpenAIWSIngressHooks{BridgeHistory: connHistory}
		done <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "access-token", firstMessage, hooks)
	}))
	defer wsServer.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.CloseNow() })

	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"grok","input":"first"}`)))
	_, frame, err := client.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "resp_first", gjson.GetBytes(frame, "response.id").String())

	// Larger than the remaining connection budget: this turn is not cached.
	big := strings.Repeat("y", 4*free)
	require.NoError(t, client.Write(ctx, coderws.MessageText,
		[]byte(fmt.Sprintf(`{"type":"response.create","model":"grok","input":[{"type":"message","role":"user","content":%q}]}`, big))))

	var runErr error
	select {
	case runErr = <-done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for bridge to return")
	}
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, runErr, &failoverErr)
	retryPayload, ok := OpenAIWSCurrentTurnRetryPayload(runErr)
	require.True(t, ok)
	require.NotEmpty(t, retryPayload, "uncached independent turn must remain retryable on another account")
	require.Equal(t, big, gjson.GetBytes(retryPayload, "input.0.content").String())
	require.False(t, gjson.GetBytes(retryPayload, "previous_response_id").Exists())
	require.Equal(t, processBytes, sharedResponsesWSBridgeHistory.bytes.Load())
}

// Replay and account-failover sequences share item bodies, so a single frame
// between limit/2 and limit must still be cacheable for a follow-up turn.
func TestOpenAIWSHTTPBridgeSharedItemsCountedOnceForLargeFrame(t *testing.T) {
	processBytes := sharedResponsesWSBridgeHistory.bytes.Load()
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		bridgeHistoryTestResponse(http.StatusOK, bridgeHistoryTestCompleted("resp_first")),
		bridgeHistoryTestResponse(http.StatusOK, bridgeHistoryTestCompleted("resp_second")),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 73, Platform: PlatformGrok, Type: AccountTypeOAuth,
		Credentials: map[string]any{"base_url": xai.DefaultCLIBaseURL},
	}

	// Between limit/2 and limit, so counting the shared items twice would overflow.
	bigSize := ResponsesWSBridgeHistoryLimit * 5 / 8
	big := strings.Repeat("z", bigSize)

	done := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(int64(bigSize) + 4096)
		_, firstMessage, err := conn.Read(r.Context())
		if err != nil {
			done <- err
			return
		}
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ginCtx.Request = r
		done <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "access-token", firstMessage, nil)
	}))
	defer wsServer.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.CloseNow() })
	client.SetReadLimit(1 << 20)

	read := func(id string) {
		_, frame, readErr := client.Read(ctx)
		require.NoError(t, readErr)
		require.Equal(t, id, gjson.GetBytes(frame, "response.id").String())
	}
	require.NoError(t, client.Write(ctx, coderws.MessageText,
		[]byte(fmt.Sprintf(`{"type":"response.create","model":"grok","input":[{"type":"message","role":"user","content":%q}]}`, big))))
	read("resp_first")
	require.Greater(t, sharedResponsesWSBridgeHistory.bytes.Load()-processBytes, int64(bigSize))
	require.Less(t, sharedResponsesWSBridgeHistory.bytes.Load()-processBytes, int64(ResponsesWSBridgeHistoryLimit))

	require.NoError(t, client.Write(ctx, coderws.MessageText,
		[]byte(`{"type":"response.create","model":"grok","previous_response_id":"resp_first","input":"next"}`)))
	read("resp_second")
	require.Len(t, upstream.requests, 2)

	require.NoError(t, client.Close(coderws.StatusNormalClosure, ""))
	require.NoError(t, <-done)
	require.Equal(t, processBytes, sharedResponsesWSBridgeHistory.bytes.Load())
}

func TestResponsesWSBridgeReplayUnionBytesPrefixAndAliases(t *testing.T) {
	head := []json.RawMessage{json.RawMessage(`{"a":1}`), json.RawMessage(`{"b":2}`)}
	replay := append(append([]json.RawMessage(nil), head...), json.RawMessage(`{"r":1}`))
	failover := append(append([]json.RawMessage(nil), head...), json.RawMessage(`{"f":1}`))
	want := ResponsesWSBridgeReplayItemsBytes(replay) + len(failover)*responsesWSBridgeHistoryItemOverhead + len(`{"f":1}`)
	require.Equal(t, want, ResponsesWSBridgeReplayUnionBytes(replay, failover))

	// A shorter view of the same backing bytes is a different body and must not
	// be treated as already counted.
	body := json.RawMessage(`{"long":"value"}`)
	view := body[:7]
	require.Equal(t,
		ResponsesWSBridgeReplayItemsBytes([]json.RawMessage{body})+ResponsesWSBridgeReplayItemsBytes([]json.RawMessage{view}),
		ResponsesWSBridgeReplayUnionBytes([]json.RawMessage{body}, []json.RawMessage{view}))
}

// Retaining a turn can need more budget than the turn held (each sequence gets
// its own header array). When that growth does not fit, the history must be
// dropped instead of being kept under-accounted.
func TestOpenAIWSHTTPBridgeEndOfTurnResizeFailureDropsHistory(t *testing.T) {
	const n = 200
	itemRaw := `{"type":"message","role":"user","content":"x"}`
	items := make([]string, n)
	for i := range items {
		items[i] = itemRaw
	}
	outItem := `{"type":"message","id":"m1","role":"assistant","content":[]}`
	itemsBytes := n * (len(itemRaw) + responsesWSBridgeHistoryItemOverhead)
	collector := len(outItem) + responsesWSBridgeHistoryItemOverhead + len("m1")
	free := itemsBytes + collector + 100

	conn := &ResponsesWSBridgeHistory{}
	pre := ResponsesWSBridgeHistoryLimit - free
	require.True(t, conn.TryReserve(pre))
	t.Cleanup(func() { conn.Release(pre) })
	processBytes := sharedResponsesWSBridgeHistory.bytes.Load()

	heldAtTurn2 := -1
	hooks := &OpenAIWSIngressHooks{BridgeHistory: conn, BeforeTurn: func(turn int) error {
		if turn == 2 {
			heldAtTurn2 = conn.bytes - pre
		}
		return nil
	}}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		bridgeHistoryTestResponse(http.StatusOK, fmt.Sprintf(
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_first\",\"output\":[%s]}}\n\n", outItem)),
		bridgeHistoryTestResponse(http.StatusOK, bridgeHistoryTestCompleted("resp_second")),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 74, Platform: PlatformGrok, Type: AccountTypeOAuth,
		Credentials: map[string]any{"base_url": xai.DefaultCLIBaseURL},
	}
	done := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wsConn, err := coderws.Accept(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = wsConn.CloseNow() }()
		_, firstMessage, err := wsConn.Read(r.Context())
		if err != nil {
			done <- err
			return
		}
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ginCtx.Request = r
		done <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, wsConn, account, "access-token", firstMessage, hooks)
	}))
	defer wsServer.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.CloseNow() })

	require.NoError(t, client.Write(ctx, coderws.MessageText,
		[]byte(`{"type":"response.create","model":"grok","input":[`+strings.Join(items, ",")+`]}`)))
	_, frame, err := client.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "resp_first", gjson.GetBytes(frame, "response.id").String())

	require.NoError(t, client.Write(ctx, coderws.MessageText,
		[]byte(`{"type":"response.create","model":"grok","previous_response_id":"resp_first","input":"next"}`)))
	runErr := <-done
	require.Zero(t, heldAtTurn2, "history that does not fit must be released, not kept under-accounted")
	var closeErr *OpenAIWSClientCloseError
	require.True(t, errors.As(runErr, &closeErr))
	require.Equal(t, coderws.StatusTryAgainLater, closeErr.StatusCode())
	require.Len(t, upstream.requests, 1)
	require.Equal(t, processBytes, sharedResponsesWSBridgeHistory.bytes.Load())
}
