package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestManagedNativeSearchPreemptionSettlement(t *testing.T) {
	testNativeSearchPreemptionSettlement(t, false)
}

func TestHTTPBridgeNativeSearchPreemptionSettlement(t *testing.T) {
	testNativeSearchPreemptionSettlement(t, true)
}

func testNativeSearchPreemptionSettlement(t *testing.T, bridge bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	for _, completedSearch := range []bool{false, true} {
		for _, success := range []bool{false, true} {
			t.Run(fmt.Sprintf("completed_search=%v/success=%v", completedSearch, success), func(t *testing.T) {
				controlCtx, cancel := context.WithCancelCause(context.Background())
				defer cancel(context.Canceled)
				cfg := passthroughLifecycleConfig()
				cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 10
				cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 10
				cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 10
				svc := newPassthroughLifecycleService(cfg, nil)
				account := passthroughLifecycleAccount()
				account.Extra["openai_apikey_responses_websockets_v2_mode"] = OpenAIWSIngressModeCtxPool
				var sendUpstream func(string)
				if bridge {
					cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
					cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
					reader, writer := io.Pipe()
					defer func() { _ = reader.Close() }()
					defer func() { _ = writer.Close() }()
					svc.httpUpstream = &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       reader,
					}}
					sendUpstream = func(payload string) {
						t.Helper()
						written := make(chan error, 1)
						go func() {
							_, err := fmt.Fprintf(writer, "data: %s\n\n", payload)
							written <- err
						}()
						select {
						case err := <-written:
							require.NoError(t, err)
						case <-time.After(3 * time.Second):
							t.Fatal("bridge did not read upstream event")
						}
					}
				} else {
					upstream := newStagedPassthroughConn()
					pool := newOpenAIWSConnPool(cfg)
					pool.setClientDialerForTest(&stagedPassthroughDialer{conn: upstream})
					defer pool.Close()
					svc.openaiWSPool = pool
					sendUpstream = upstream.Send
				}
				type callback struct {
					turn   int
					result *OpenAIForwardResult
					err    error
				}
				callbacks := make(chan callback, 4)
				server, serverErr := startPassthroughLifecycleServerWithHooks(t, controlCtx, svc, account, func(*gin.Context) *OpenAIWSIngressHooks {
					return &OpenAIWSIngressHooks{AfterTurn: func(turn int, result *OpenAIForwardResult, err error) {
						callbacks <- callback{turn, result, err}
					}}
				})
				defer server.Close()
				client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"gpt-5.4","stream":true,"reasoning":{"effort":"high"}}`)
				defer func() { _ = client.CloseNow() }()
				send := func(payload string) {
					t.Helper()
					sendUpstream(payload)
					_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
					require.NoError(t, err)
				}
				takeCallback := func() callback {
					t.Helper()
					select {
					case got := <-callbacks:
						return got
					case <-time.After(3 * time.Second):
						t.Fatal("missing AfterTurn callback")
						return callback{}
					}
				}
				send(`{"type":"response.output_text.delta","delta":"Searching"}`)
				searchStatus := "searching"
				if completedSearch {
					searchStatus = "completed"
				}
				send(fmt.Sprintf(`{"type":"response.web_search_call.%s","item_id":"ws_1"}`, searchStatus))
				var got callback
				if success {
					send(`{"type":"response.completed","response":{"id":"resp_settled","usage":{"input_tokens":123,"output_tokens":45}}}`)
					got = takeCallback()
					require.NoError(t, got.err)
				}
				cancel(errOpenAIWSSessionPreempted)
				if success {
					_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
					require.Error(t, err)
					require.Equal(t, coderws.StatusGoingAway, coderws.CloseStatus(err))
				}
				select {
				case err := <-serverErr:
					require.Same(t, errOpenAIWSSessionPreempted, err)
				case <-time.After(3 * time.Second):
					t.Fatal("ingress did not exit after preemption")
				}
				if !success && completedSearch {
					got = takeCallback()
					require.Same(t, errOpenAIWSSessionPreempted, got.err)
				}
				if success || completedSearch {
					require.Equal(t, 1, got.turn)
					require.NotNil(t, got.result)
					wantSearches := 0
					if completedSearch {
						wantSearches = 1
					}
					require.Equal(t, wantSearches, got.result.NativeWebSearchCalls)
					require.Equal(t, "gpt-5.4", got.result.Model)
					require.NotNil(t, got.result.RequestedReasoningEffort)
					require.Equal(t, "high", *got.result.RequestedReasoningEffort)
					require.True(t, got.result.Stream)
					require.True(t, got.result.OpenAIWSMode)
					if success {
						require.Equal(t, 123, got.result.Usage.InputTokens)
						require.Equal(t, 45, got.result.Usage.OutputTokens)
					} else {
						require.Equal(t, OpenAIUsage{}, got.result.Usage)
						require.Empty(t, got.result.RequestID)
						require.Empty(t, got.result.UpstreamTerminalEvent)
					}
				}
				require.Empty(t, callbacks)
			})
		}
	}
}
