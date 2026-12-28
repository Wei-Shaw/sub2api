package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestPassthroughNativeSearchAbnormalClose(t *testing.T) {
	for _, settledTurn := range []bool{false, true} {
		for _, completedSearch := range []bool{false, true} {
			t.Run(fmt.Sprintf("settled=%v/search=%v", settledTurn, completedSearch), func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				controlCtx, cancel := context.WithCancelCause(context.Background())
				defer cancel(context.Canceled)
				upstream := newStagedPassthroughConn()
				svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
				type callback struct {
					turn   int
					result *OpenAIForwardResult
					err    error
				}
				callbacks := make(chan callback, 3)
				server, serverErr := startPassthroughLifecycleServerWithHooks(t, controlCtx, svc, passthroughLifecycleAccount(), func(*gin.Context) *OpenAIWSIngressHooks {
					return &OpenAIWSIngressHooks{AfterTurn: func(turn int, result *OpenAIForwardResult, err error) {
						callbacks <- callback{turn, result, err}
					}}
				})
				defer server.Close()
				client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"gpt-5.4","stream":true}`)
				defer func() { _ = client.CloseNow() }()
				send := func(payload string) {
					t.Helper()
					upstream.Send(payload)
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
				requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
				wantTurn := 1
				if settledTurn {
					send(`{"type":"response.created","response":{"id":"resp_settled"}}`)
					send(`{"type":"response.web_search_call.completed","item_id":"ws_settled"}`)
					send(`{"type":"response.completed","response":{"id":"resp_settled","usage":{"input_tokens":123,"output_tokens":45}}}`)
					got := takeCallback()
					require.NoError(t, got.err)
					require.Equal(t, 1, got.turn)
					require.Equal(t, 1, got.result.NativeWebSearchCalls)
					require.Equal(t, 123, got.result.Usage.InputTokens)
					writeCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
					err := client.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"search again"}`))
					stop()
					require.NoError(t, err)
					requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
					wantTurn++
				}
				send(`{"type":"response.created","response":{"id":"resp_unsettled"}}`)
				if completedSearch {
					send(`{"type":"response.web_search_call.completed","item_id":"ws_unsettled"}`)
				} else {
					send(`{"type":"response.web_search_call.searching","item_id":"ws_unsettled"}`)
				}
				upstreamErr := errors.New("upstream abnormal close without terminal")
				upstream.Fail(upstreamErr)
				_, readErr := readPassthroughLifecycleFrame(t, client, 3*time.Second)
				require.Error(t, readErr)
				got := takeCallback()
				require.Equal(t, wantTurn, got.turn)
				require.ErrorIs(t, got.err, upstreamErr)
				var turnErr *openAIWSIngressTurnError
				require.ErrorAs(t, got.err, &turnErr)
				require.Equal(t, "read_upstream", turnErr.stage)
				require.True(t, turnErr.wroteDownstream)
				if completedSearch {
					require.NotNil(t, got.result)
					require.Equal(t, 1, got.result.NativeWebSearchCalls)
					require.Equal(t, OpenAIUsage{}, got.result.Usage)
					require.Empty(t, got.result.RequestID)
					require.Empty(t, got.result.UpstreamTerminalEvent)
					require.Equal(t, "gpt-5.4", got.result.Model)
					require.True(t, got.result.OpenAIWSMode)
				} else {
					require.Nil(t, got.result)
				}
				select {
				case err := <-serverErr:
					require.Same(t, got.err, err)
				case <-time.After(3 * time.Second):
					t.Fatal("passthrough did not exit")
				}
				require.Empty(t, callbacks)
			})
		}
	}
}

func TestPassthroughNativeSearchGracefulDrainTimeout(t *testing.T) {
	for _, completedSearch := range []bool{false, true} {
		t.Run(fmt.Sprintf("search=%v", completedSearch), func(t *testing.T) {
			testPassthroughNativeSearchExitSettlement(t, nil, true, completedSearch)
		})
	}
}

func TestPassthroughNativeSearchCancellationSettlement(t *testing.T) {
	for _, boundary := range []struct {
		name  string
		cause error
	}{
		{"preemption", errOpenAIWSSessionPreempted},
		{"lease_loss", ErrOpenAIWSIngressLeaseLost},
		{"request_cancellation", context.Canceled},
	} {
		for _, settledTurn := range []bool{false, true} {
			for _, completedSearch := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/settled=%v/search=%v", boundary.name, settledTurn, completedSearch), func(t *testing.T) {
					testPassthroughNativeSearchExitSettlement(t, boundary.cause, settledTurn, completedSearch)
				})
			}
		}
	}
}

func testPassthroughNativeSearchExitSettlement(t *testing.T, cause error, settledTurn, completedSearch bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	controlCtx, cancel := context.WithCancelCause(context.Background())
	defer cancel(context.Canceled)
	upstream := newStagedPassthroughConn()
	cfg := passthroughLifecycleConfig()
	cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 10
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 10
	cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 10
	svc := newPassthroughLifecycleService(cfg, upstream)
	type callback struct {
		turn   int
		result *OpenAIForwardResult
		err    error
	}
	callbacks := make(chan callback, 4)
	server, serverErr := startPassthroughLifecycleServerWithHooks(t, controlCtx, svc, passthroughLifecycleAccount(), func(*gin.Context) *OpenAIWSIngressHooks {
		return &OpenAIWSIngressHooks{AfterTurn: func(turn int, result *OpenAIForwardResult, err error) {
			callbacks <- callback{turn, result, err}
		}}
	})
	defer server.Close()
	client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"gpt-5.4","stream":true}`)
	defer func() { _ = client.CloseNow() }()
	send := func(payload string) {
		t.Helper()
		upstream.Send(payload)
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
	requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	wantTurn := 1
	if settledTurn {
		send(`{"type":"response.created","response":{"id":"resp_settled"}}`)
		send(`{"type":"response.web_search_call.completed","item_id":"ws_settled"}`)
		send(`{"type":"response.completed","response":{"id":"resp_settled","usage":{"input_tokens":123,"output_tokens":45}}}`)
		got := takeCallback()
		require.NoError(t, got.err)
		require.Equal(t, 1, got.turn)
		require.NotNil(t, got.result)
		require.Equal(t, 1, got.result.NativeWebSearchCalls)
		require.Equal(t, 123, got.result.Usage.InputTokens)
		require.Equal(t, 45, got.result.Usage.OutputTokens)
		writeCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		err := client.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"search again"}`))
		stop()
		require.NoError(t, err)
		requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
		wantTurn++
	}
	send(`{"type":"response.created","response":{"id":"resp_unsettled"}}`)
	if completedSearch {
		send(`{"type":"response.web_search_call.completed","item_id":"ws_unsettled"}`)
	} else {
		send(`{"type":"response.web_search_call.searching","item_id":"ws_unsettled"}`)
	}
	exitStartedAt := time.Now()
	if cause == nil {
		require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	} else {
		cancel(cause)
		_, readErr := readPassthroughLifecycleFrame(t, client, 3*time.Second)
		require.Error(t, readErr)
		if !errors.Is(cause, errOpenAIWSSessionPreempted) {
			var closeErr coderws.CloseError
			require.ErrorAs(t, readErr, &closeErr)
			if errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
				require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
				require.Equal(t, "websocket ingress capacity lease lost; please reconnect", closeErr.Reason)
			} else {
				require.Equal(t, coderws.StatusGoingAway, closeErr.Code)
				require.Equal(t, "websocket request canceled", closeErr.Reason)
			}
		}
	}
	var returnedErr error
	select {
	case returnedErr = <-serverErr:
	case <-time.After(3 * time.Second):
		t.Fatal("passthrough did not exit")
	}
	if cause == nil {
		require.NoError(t, returnedErr)
		require.GreaterOrEqual(t, time.Since(exitStartedAt), 1200*time.Millisecond)
	} else if errors.Is(cause, errOpenAIWSSessionPreempted) {
		require.Same(t, errOpenAIWSSessionPreempted, returnedErr)
	} else {
		require.ErrorIs(t, returnedErr, cause)
		var closeErr *OpenAIWSClientCloseError
		require.ErrorAs(t, returnedErr, &closeErr)
	}
	if completedSearch {
		got := takeCallback()
		require.Equal(t, wantTurn, got.turn)
		if returnedErr == nil {
			require.NoError(t, got.err)
		} else {
			require.Same(t, returnedErr, got.err)
		}
		require.NotNil(t, got.result)
		require.Equal(t, 1, got.result.NativeWebSearchCalls)
		require.Equal(t, OpenAIUsage{}, got.result.Usage)
		require.Empty(t, got.result.RequestID)
		require.Empty(t, got.result.UpstreamTerminalEvent)
		require.Nil(t, got.result.FirstTokenMs)
		require.Equal(t, "gpt-5.4", got.result.Model)
		require.True(t, got.result.Stream)
		require.True(t, got.result.OpenAIWSMode)
	}
	require.Empty(t, callbacks)
}

func TestPassthroughNativeSearchPreservesUnsettledImageOutputs(t *testing.T) {
	t.Run("zero_turn_graceful_exit_keeps_image_and_search", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		controlCtx, cancel := context.WithCancelCause(context.Background())
		defer cancel(context.Canceled)
		upstream := newStagedPassthroughConn()
		cfg := passthroughLifecycleConfig()
		cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 10
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 10
		cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 10
		svc := newPassthroughLifecycleService(cfg, upstream)
		type callback struct {
			turn   int
			result *OpenAIForwardResult
			err    error
		}
		callbacks := make(chan callback, 2)
		server, serverErr := startPassthroughLifecycleServerWithHooks(t, controlCtx, svc, passthroughLifecycleAccount(), func(*gin.Context) *OpenAIWSIngressHooks {
			return &OpenAIWSIngressHooks{AfterTurn: func(turn int, result *OpenAIForwardResult, err error) {
				callbacks <- callback{turn, result, err}
			}}
		})
		defer server.Close()
		client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"gpt-5.4","stream":true}`)
		defer func() { _ = client.CloseNow() }()
		send := func(payload string) {
			t.Helper()
			upstream.Send(payload)
			_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
			require.NoError(t, err)
		}
		requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
		send(`{"type":"response.created","response":{"id":"resp_zero_turn"}}`)
		send(`{"type":"response.web_search_call.completed","item_id":"ws_zero"}`)
		send(`{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_zero","status":"completed","size":"1024x1024","result":"aW1nMA=="}}`)
		require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
		select {
		case err := <-serverErr:
			require.NoError(t, err)
		case <-time.After(3 * time.Second):
			t.Fatal("passthrough did not exit")
		}
		select {
		case got := <-callbacks:
			require.NoError(t, got.err)
			require.Equal(t, 1, got.turn)
			require.NotNil(t, got.result)
			require.Equal(t, 1, got.result.NativeWebSearchCalls)
			require.Equal(t, 1, got.result.ImageCount)
			require.Equal(t, []string{"1024x1024"}, got.result.ImageOutputSizes)
		case <-time.After(3 * time.Second):
			t.Fatal("missing AfterTurn callback")
		}
		require.Empty(t, callbacks)
	})

	t.Run("later_turn_abnormal_close_isolates_unsettled_turn_images", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		controlCtx, cancel := context.WithCancelCause(context.Background())
		defer cancel(context.Canceled)
		upstream := newStagedPassthroughConn()
		svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
		type callback struct {
			turn   int
			result *OpenAIForwardResult
			err    error
		}
		callbacks := make(chan callback, 3)
		server, serverErr := startPassthroughLifecycleServerWithHooks(t, controlCtx, svc, passthroughLifecycleAccount(), func(*gin.Context) *OpenAIWSIngressHooks {
			return &OpenAIWSIngressHooks{AfterTurn: func(turn int, result *OpenAIForwardResult, err error) {
				callbacks <- callback{turn, result, err}
			}}
		})
		defer server.Close()
		client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"gpt-5.4","stream":true}`)
		defer func() { _ = client.CloseNow() }()
		send := func(payload string) {
			t.Helper()
			upstream.Send(payload)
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
		requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
		send(`{"type":"response.created","response":{"id":"resp_turn1"}}`)
		send(`{"type":"response.web_search_call.completed","item_id":"ws_1"}`)
		send(`{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_1","status":"completed","size":"1024x1024","result":"aW1nMQ=="}}`)
		send(`{"type":"response.completed","response":{"id":"resp_turn1","usage":{"input_tokens":10,"output_tokens":5}}}`)
		first := takeCallback()
		require.NoError(t, first.err)
		require.Equal(t, 1, first.turn)
		require.Equal(t, 1, first.result.NativeWebSearchCalls)
		require.Equal(t, 1, first.result.ImageCount)
		require.Equal(t, []string{"1024x1024"}, first.result.ImageOutputSizes)

		writeCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		err := client.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"turn 2"}`))
		stop()
		require.NoError(t, err)
		requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
		send(`{"type":"response.created","response":{"id":"resp_turn2"}}`)
		send(`{"type":"response.web_search_call.completed","item_id":"ws_2"}`)
		send(`{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_2","status":"completed","size":"1536x1024","result":"aW1nMg=="}}`)
		upstreamErr := errors.New("upstream abnormal close turn 2")
		upstream.Fail(upstreamErr)
		_, readErr := readPassthroughLifecycleFrame(t, client, 3*time.Second)
		require.Error(t, readErr)

		second := takeCallback()
		require.Equal(t, 2, second.turn)
		require.ErrorIs(t, second.err, upstreamErr)
		require.NotNil(t, second.result)
		require.Equal(t, 1, second.result.NativeWebSearchCalls)
		require.Equal(t, 1, second.result.ImageCount)
		require.Equal(t, []string{"1536x1024"}, second.result.ImageOutputSizes)
		select {
		case err := <-serverErr:
			require.Same(t, second.err, err)
		case <-time.After(3 * time.Second):
			t.Fatal("passthrough did not exit")
		}
		require.Empty(t, callbacks)
	})
}
