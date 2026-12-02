//go:build unit

package service

import (
	"context"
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
