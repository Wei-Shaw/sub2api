package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type interruptTestUpstream struct {
	*stagedPassthroughConn
}

func (c interruptTestUpstream) WriteJSON(ctx context.Context, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return c.WriteFrame(ctx, coderws.MessageText, payload)
}

func TestOpenAIWSIngressInterruptKeepsNativeLease(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, ackOrder := range []string{"before_terminal", "after_terminal", "already_completed"} {
		t.Run(ackOrder, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			upstream := newStagedPassthroughConn()
			cfg := passthroughLifecycleConfig()
			cfg.Gateway.OpenAIWS.OAuthEnabled = true
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 3
			svc := newPassthroughLifecycleService(cfg, upstream)
			svc.openaiWSPool = newOpenAIWSConnPool(cfg)
			svc.openaiWSPool.setClientDialerForTest(&stagedPassthroughDialer{conn: interruptTestUpstream{upstream}})
			account := passthroughLifecycleAccount()
			account.Type = AccountTypeOAuth
			account.Credentials = map[string]any{"access_token": "fixture-token"}
			account.Extra = map[string]any{"openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool}
			settled := make(chan *OpenAIForwardResult, 2)
			server, serverErr := startPassthroughLifecycleServerWithHooks(t, ctx, svc, account, func(*gin.Context) *OpenAIWSIngressHooks {
				return &OpenAIWSIngressHooks{AfterTurn: func(_ int, result *OpenAIForwardResult, _ error) {
					settled <- result
				}}
			})
			defer server.Close()
			client := dialPassthroughLifecycleClient(t, server)
			defer func() { _ = client.CloseNow() }()
			send := func(payload string) {
				t.Helper()
				writeCtx, stop := context.WithTimeout(ctx, time.Second)
				defer stop()
				require.NoError(t, client.Write(writeCtx, coderws.MessageText, []byte(payload)))
			}
			receive := func(kind string) []byte {
				t.Helper()
				payload, err := readPassthroughLifecycleFrame(t, client, time.Second)
				require.NoError(t, err)
				require.Equal(t, kind, gjson.GetBytes(payload, "type").String())
				return payload
			}

			require.Equal(t, "response.create", gjson.GetBytes(requirePassthroughUpstreamWrite(t, upstream, time.Second), "type").String())
			upstream.Send(`{"type":"response.created","response":{"id":"resp_interrupted"}}`)
			receive("response.created")
			send(`{"type":"response.interrupt","response_id":"resp_mismatch","mode":"discard_partial_items"}`)
			require.Equal(t, "response_not_found", gjson.GetBytes(receive("response.interrupt.failed"), "error.code").String())

			const interrupt = `{"type":"response.interrupt","response_id":"resp_interrupted","mode":"discard_partial_items"}`
			const accepted = `{"type":"response.interrupt.accepted","response_id":"resp_interrupted"}`
			const interrupted = `{"type":"response.incomplete","response":{"id":"resp_interrupted","incomplete_details":{"reason":"interrupted"},"usage":{"input_tokens":7,"output_tokens":2}}}`
			const completed = `{"type":"response.completed","response":{"id":"resp_interrupted","usage":{"input_tokens":7,"output_tokens":2}}}`
			terminal := "response.incomplete"
			if ackOrder == "already_completed" {
				terminal = "response.completed"
				upstream.Send(completed)
				receive(terminal)
				send(interrupt)
				require.Equal(t, "response_not_active", gjson.GetBytes(receive("response.interrupt.failed"), "error.code").String())
			} else {
				send(interrupt)
				send(interrupt)
				control := requirePassthroughUpstreamWrite(t, upstream, time.Second)
				require.JSONEq(t, interrupt, string(control))
				send(`{"type":"response.interrupt","response_id":"resp_interrupted","mode":"invalid"}`)
				require.Equal(t, "invalid_interrupt", gjson.GetBytes(receive("response.interrupt.failed"), "error.code").String())
				if ackOrder == "before_terminal" {
					upstream.Send(accepted)
					receive("response.interrupt.accepted")
				}
				upstream.Send(interrupted)
				receive(terminal)
				if ackOrder == "after_terminal" {
					// The cancelled turn's usage and concurrency settlement do not
					// depend on whether the upstream ACK has been delivered yet.
					select {
					case result := <-settled:
						require.Equal(t, terminal, result.UpstreamTerminalEvent)
						require.Equal(t, 7, result.Usage.InputTokens)
					case <-time.After(time.Second):
						t.Fatal("interrupt acknowledgement delayed turn settlement")
					}
					upstream.Send(accepted)
					receive("response.interrupt.accepted")
				}
			}

			send(`{"type":"response.create","model":"gpt-5.1","stream":false,"previous_response_id":"resp_interrupted","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Continue"}]}]}`)
			followUp := requirePassthroughUpstreamWrite(t, upstream, time.Second)
			require.Equal(t, "response.create", gjson.GetBytes(followUp, "type").String())
			require.Equal(t, "resp_interrupted", gjson.GetBytes(followUp, "previous_response_id").String())
			require.Len(t, gjson.GetBytes(followUp, "input").Array(), 1)
			upstream.Send(`{"type":"response.completed","response":{"id":"resp_next","usage":{"input_tokens":11,"output_tokens":3}}}`)
			require.Equal(t, "resp_next", gjson.GetBytes(receive("response.completed"), "response.id").String())
			require.EqualValues(t, 1, svc.SnapshotOpenAIWSPoolMetrics().AcquireTotal)
			if ackOrder != "after_terminal" {
				select {
				case result := <-settled:
					require.Equal(t, terminal, result.UpstreamTerminalEvent)
					require.Equal(t, 7, result.Usage.InputTokens)
				case <-time.After(time.Second):
					t.Fatal("first turn did not settle")
				}
			}

			require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			select {
			case err := <-serverErr:
				require.NoError(t, err)
			case <-time.After(time.Second):
				t.Fatal("ingress did not finish")
			}
		})
	}
}

func TestOpenAIWSIngressHTTPBridgeDeclinesInterruptAndKeepsSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	account := passthroughLifecycleAccount()
	account.Extra["openai_apikey_responses_websockets_v2_mode"] = OpenAIWSIngressModeHTTPBridge
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), newStagedPassthroughConn())
	first, emit := io.Pipe()
	defer func() { _ = emit.Close() }()
	httpUpstream := &httpUpstreamRecorder{responses: []*http.Response{
		{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: first},
		{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_http_next\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n",
		))},
	}}
	svc.httpUpstream = httpUpstream
	server, serverErr := startPassthroughLifecycleServer(t, ctx, svc, account)
	defer server.Close()
	client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"gpt-5.1","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"First"}]}]}`)
	defer func() { _ = client.CloseNow() }()
	receive := func(kind string) []byte {
		t.Helper()
		payload, err := readPassthroughLifecycleFrame(t, client, time.Second)
		require.NoError(t, err)
		require.Equal(t, kind, gjson.GetBytes(payload, "type").String())
		return payload
	}
	_, err := io.WriteString(emit,
		"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_http_first\"}}\n\n"+
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n")
	require.NoError(t, err)
	receive("response.created")
	receive("response.output_text.delta")
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.interrupt","response_id":"resp_http_first","mode":"discard_partial_items"}`)))
	require.Equal(t, "interrupt_not_supported", gjson.GetBytes(receive("response.interrupt.failed"), "error.code").String())
	_, err = io.WriteString(emit, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_http_first\",\"usage\":{\"input_tokens\":4,\"output_tokens\":1}}}\n\n")
	require.NoError(t, err)
	require.NoError(t, emit.Close())
	receive("response.completed")
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","stream":true,"previous_response_id":"resp_http_first","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Next"}]}]}`)))
	require.Equal(t, "resp_http_next", gjson.GetBytes(receive("response.completed"), "response.id").String())
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case err := <-serverErr:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("HTTP bridge did not finish")
	}
	require.Len(t, httpUpstream.bodies, 2)
	require.Contains(t, string(httpUpstream.bodies[1]), "First")
	require.Contains(t, string(httpUpstream.bodies[1]), "Next")
}
