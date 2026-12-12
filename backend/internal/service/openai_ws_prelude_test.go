package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type openAIWSPreludeTestConn struct {
	*stagedPassthroughConn
}

func (c openAIWSPreludeTestConn) WriteJSON(ctx context.Context, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return c.WriteFrame(ctx, coderws.MessageText, payload)
}

func TestOpenAIWSPreludeCloseRetriesOnTheSameClientConnection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := openAIWSPreludeTestConn{newStagedPassthroughConn()}
			second := openAIWSPreludeTestConn{newStagedPassthroughConn()}
			dialer := &openAIWSQueueDialer{conns: []openAIWSClientConn{first, second}}
			cfg := passthroughLifecycleConfig()
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 3
			service := newPassthroughLifecycleService(cfg, first.stagedPassthroughConn)
			service.openaiWSPassthroughDialer = dialer
			service.openaiWSPool = newOpenAIWSConnPool(cfg)
			service.openaiWSPool.setClientDialerForTest(dialer)
			account := passthroughLifecycleAccount()
			account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
			type settlement struct {
				result *OpenAIForwardResult
				err    error
			}
			settlements := make(chan settlement, 2)
			server, serverErr := startPassthroughLifecycleServerWithHooks(t, ctx, service, account, func(*gin.Context) *OpenAIWSIngressHooks {
				return &OpenAIWSIngressHooks{AfterTurn: func(_ int, result *OpenAIForwardResult, err error) {
					settlements <- settlement{result, err}
				}}
			})
			defer server.Close()
			client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"gpt-5.1","stream":true,"input":[{"role":"user","content":"original"}]}`)
			defer func() { _ = client.CloseNow() }()
			sentFirst := requirePassthroughUpstreamWrite(t, first.stagedPassthroughConn, time.Second)
			first.Send(`{"type":"codex.rate_limits","plan_type":"fixture"}`)
			first.Send(`{"type":"codex.response.metadata","headers":{"x-fixture-attempt":"discarded"}}`)
			first.Fail(coderws.CloseError{Code: coderws.StatusNormalClosure})
			second.Send(`{"type":"codex.response.metadata","headers":{"x-fixture-attempt":"completed"}}`)
			second.Send(`{"type":"response.created","response":{"id":"resp_retry"}}`)
			second.Send(`{"type":"response.completed","response":{"id":"resp_retry","usage":{"input_tokens":7,"output_tokens":2}}}`)
			firstDownstream, err := readPassthroughLifecycleFrame(t, client, time.Second)
			require.NoError(t, err)
			require.Equal(t, "completed", gjson.GetBytes(firstDownstream, "headers.x-fixture-attempt").String(),
				"only metadata from the successful attempt belongs on the client connection")
			sentSecond := requirePassthroughUpstreamWrite(t, second.stagedPassthroughConn, time.Second)
			require.JSONEq(t, string(sentFirst), string(sentSecond))
			require.Equal(t, 2, dialer.DialCount())
			for _, event := range []string{"response.created", "response.completed"} {
				payload, err := readPassthroughLifecycleFrame(t, client, time.Second)
				require.NoError(t, err)
				require.Equal(t, event, gjson.GetBytes(payload, "type").String())
			}
			require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			select {
			case err := <-serverErr:
				require.NoError(t, err)
			case <-time.After(2 * time.Second):
				t.Fatal("ingress did not finish")
			}
			require.Len(t, settlements, 1)
			done := <-settlements
			require.NoError(t, done.err)
			require.Equal(t, 7, done.result.Usage.InputTokens)
		})
	}
}

func TestOpenAIWSPreludeCloseChecksTheCurrentTurnHistory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, testCase := range []struct {
		name     string
		callID   string
		accepted bool
		retry    bool
	}{
		{name: "complete tool history", callID: "call_saved", retry: true},
		{name: "missing tool history", callID: "call_missing"},
		{name: "already accepted", callID: "call_saved", accepted: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := openAIWSPreludeTestConn{newStagedPassthroughConn()}
			second := openAIWSPreludeTestConn{newStagedPassthroughConn()}
			dialer := &openAIWSQueueDialer{conns: []openAIWSClientConn{first, second}}
			cfg := passthroughLifecycleConfig()
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 3
			svc := newPassthroughLifecycleService(cfg, first.stagedPassthroughConn)
			svc.openaiWSPool = newOpenAIWSConnPool(cfg)
			svc.openaiWSPool.setClientDialerForTest(dialer)
			account := passthroughLifecycleAccount()
			account.Extra["openai_apikey_responses_websockets_v2_mode"] = OpenAIWSIngressModeCtxPool
			server, serverErr := startPassthroughLifecycleServer(t, ctx, svc, account)
			defer server.Close()
			client := dialPassthroughLifecycleClientWithPayload(t, server,
				`{"type":"response.create","model":"gpt-5.1","stream":true,"store":false,"input":[{"role":"user","content":"original"}]}`)
			defer func() { _ = client.CloseNow() }()
			requirePassthroughUpstreamWrite(t, first.stagedPassthroughConn, time.Second)
			first.Send(`{"type":"response.completed","response":{"id":"resp_parent","output":[{"type":"function_call","id":"fc_fixture","call_id":"call_saved","name":"lookup","arguments":"{}"}],"usage":{"input_tokens":7,"output_tokens":2}}}`)
			receive := func(kind string) {
				t.Helper()
				payload, err := readPassthroughLifecycleFrame(t, client, time.Second)
				require.NoError(t, err)
				require.Equal(t, kind, gjson.GetBytes(payload, "type").String())
			}
			receive("response.completed")
			followup := `{"type":"response.create","model":"gpt-5.1","stream":true,"store":false,"previous_response_id":"resp_parent","input":[{"type":"function_call_output","call_id":"` +
				testCase.callID + `","output":"result"}]}`
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(followup)))
			attempt := requirePassthroughUpstreamWrite(t, first.stagedPassthroughConn, time.Second)
			require.Equal(t, "resp_parent", gjson.GetBytes(attempt, "previous_response_id").String())
			first.Send(`{"type":"codex.response.metadata","headers":{"x-fixture-attempt":"discarded"}}`)
			if testCase.accepted {
				first.Send(`{"type":"response.created","response":{"id":"resp_begun"}}`)
				receive("codex.response.metadata")
				receive("response.created")
			}
			first.Fail(coderws.CloseError{Code: coderws.StatusNormalClosure})
			if testCase.retry {
				replayed := requirePassthroughUpstreamWrite(t, second.stagedPassthroughConn, time.Second)
				require.False(t, gjson.GetBytes(replayed, "previous_response_id").Exists())
				require.Contains(t, string(replayed), "original")
				require.Equal(t, "call_saved", gjson.GetBytes(replayed, "input.1.call_id").String())
				require.Equal(t, "result", gjson.GetBytes(replayed, "input.2.output").String())
				second.Send(`{"type":"response.completed","response":{"id":"resp_retry","usage":{"input_tokens":9,"output_tokens":3}}}`)
				receive("response.completed")
				require.Equal(t, 2, dialer.DialCount())
				require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			}
			select {
			case err := <-serverErr:
				if testCase.retry {
					require.NoError(t, err)
				} else {
					require.True(t, IsOpenAIWSUpstreamNormalClose(err), "%v", err)
					require.Equal(t, 1, dialer.DialCount())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("ingress did not finish")
			}
		})
	}
}

func TestOpenAIWSAttemptPreludeKeepsPotentialGenerationSignals(t *testing.T) {
	for _, payload := range []string{
		`{"type":"response.created","response":{"id":"resp_begun"}}`,
		`{"type":"codex.response.metadata","response_id":"resp_begun"}`,
		`{"type":"codex.response.metadata","usage":{"input_tokens":1}}`,
		`{"type":"codex.rate_limits","rate_limits":{"allowed":false}}`,
		`{"type":"unexpected_event"}`,
	} {
		var prelude openAIWSAttemptPrelude
		require.True(t, prelude.stage([]byte(`{"type":"codex.rate_limits"}`), "codex.rate_limits"))
		require.False(t, prelude.stage([]byte(payload), gjson.Get(payload, "type").String()))
		require.Len(t, prelude.commit(), 1)
		require.False(t, prelude.stage([]byte(`{"type":"codex.rate_limits"}`), "codex.rate_limits"))
	}
}

func TestOpenAIWSPreludeNormalCloseUsesOneRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := openAIWSPreludeTestConn{newStagedPassthroughConn()}
			second := openAIWSPreludeTestConn{newStagedPassthroughConn()}
			dialer := &openAIWSQueueDialer{conns: []openAIWSClientConn{first, second}}
			cfg := passthroughLifecycleConfig()
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			svc := newPassthroughLifecycleService(cfg, first.stagedPassthroughConn)
			svc.openaiWSPassthroughDialer = dialer
			svc.openaiWSPool = newOpenAIWSConnPool(cfg)
			svc.openaiWSPool.setClientDialerForTest(dialer)
			account := passthroughLifecycleAccount()
			account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
			settled := make(chan error, 2)
			server, serverErr := startPassthroughLifecycleServerWithHooks(t, ctx, svc, account, func(*gin.Context) *OpenAIWSIngressHooks {
				return &OpenAIWSIngressHooks{AfterTurn: func(_ int, result *OpenAIForwardResult, err error) {
					if result != nil {
						settled <- nil
						return
					}
					settled <- err
				}}
			})
			defer server.Close()
			client := dialPassthroughLifecycleClient(t, server)
			defer func() { _ = client.CloseNow() }()
			for _, attempt := range []openAIWSPreludeTestConn{first, second} {
				requirePassthroughUpstreamWrite(t, attempt.stagedPassthroughConn, time.Second)
				attempt.Send(`{"type":"codex.rate_limits"}`)
				attempt.Fail(coderws.CloseError{Code: coderws.StatusNormalClosure})
			}
			// Read the gateway's close before awaiting serverErr so the frame
			// handshake also completes when the passthrough path closes explicitly.
			_, err := readPassthroughLifecycleFrame(t, client, time.Second)
			require.Error(t, err)
			select {
			case result := <-serverErr:
				require.True(t, IsOpenAIWSUpstreamNormalClose(result), "%v", result)
			case <-time.After(time.Second):
				t.Fatal("ingress did not finish after the retry failed")
			}
			require.Equal(t, 2, dialer.DialCount())
			require.Len(t, settled, 1)
			require.Error(t, <-settled)
		})
	}
}
