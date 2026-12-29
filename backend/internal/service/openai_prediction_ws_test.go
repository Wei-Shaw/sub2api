package service

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Desktop 26.1218.6710: JSON.stringify after deleting $schema from the
// bundled Zod output for object({suggestion: string().trim().nullable()}).
const desktopPredictionPrompt = "official\n\nReturn only JSON matching this schema: " +
	`{"type":"object","properties":{"suggestion":{"type":["string","null"]}},"required":["suggestion"],"additionalProperties":false}.`

func TestCodexPredictionDesktopSchema(t *testing.T) {
	cfg := predictionConfig{Prompt: "official"}
	require.True(t, cfg.matches(desktopPredictionPrompt))
	for _, replacement := range []string{
		`["string"]`, `["string",null]`, `["number","null"]`, `["string","null","object"]`,
		`["string","null"],"description":"extra"`, `["string","null"],"type":"string"`,
	} {
		require.False(t, cfg.matches(strings.Replace(desktopPredictionPrompt, `["string","null"]`, replacement, 1)), replacement)
	}
	require.False(t, cfg.matches(desktopPredictionPrompt+"\nExtra instructions"))
}

// Reduced thread/sample capture. The fork has its own thread ID and a
// prewarm handshake, but uses the parent's session-id and prompt_cache_key.
func TestCodexPredictionDesktopWS(t *testing.T) {
	const handshake = `{"request_kind":"prewarm","thread_id":"fork","session_id":"fork","thread_source":"composer_predictions"}`
	const metadata = `{"request_kind":"turn","history_initialization":"warm_fork","thread_id":"fork","session_id":"fork","forked_from_thread_id":"parent","thread_source":"composer_predictions","turn_trigger":"composer_predictions","prediction_source_thread_id":"parent","prediction_source_turn_id":"turn","prediction_trigger":"live"}`
	prewarm := fmt.Sprintf(`{"type":"response.create","model":"gpt-5.1","generate":false,"input":[],"prompt_cache_key":"parent","client_metadata":{"x-codex-turn-metadata":%q}}`, handshake)
	const frame = `{"type":"response.create","model":"gpt-5.1","stream":true,"store":false,"prompt_cache_key":"parent",
		"client_metadata":{"thread_id":"fork","session_id":"fork","x-codex-turn-metadata":%q},
		"input":[
			{"type":"additional_tools","role":"developer","tools":[]},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"skills"},{"type":"input_text","text":"permissions"},{"type":"input_text","text":"tools"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context/>"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"What is the mean?"}]},
			{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"5"}]},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"<mcp_tools/>"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}
		]}`
	body := fmt.Sprintf(frame, metadata, desktopPredictionPrompt)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/v1/responses", nil)
	c.Request.Header.Set("session-id", "parent")
	c.Request.Header.Set("thread-id", "fork")
	c.Request.Header.Set(openAIWSTurnMetadataHeader, handshake)
	cfg := newOpenAIWSExecutionScopeTestConfig()
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	svc := &OpenAIGatewayService{cfg: cfg}
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
		Schedulable: true, Concurrency: 1}
	group := int64(14)
	svc.settingService = NewSettingService(&codexPolicyMigrationRepoStub{values: map[string]string{
		SettingKeyFreeCodexComposerPredictions: "true",
	}}, cfg)
	svc.predictions.store(group, predictionEntry{config: &predictionConfig{Prompt: "official"}, retryAt: time.Now().Add(time.Minute)})
	waived := func(payload string) bool {
		return svc.waivePrediction(t.Context(), &OpenAIRecordUsageInput{
			Account: account, APIKey: &APIKey{GroupID: &group}, ComposerPrediction: InspectCodexPrediction(c, []byte(payload)),
		})
	}
	// The partial handshake marker labels even the empty warmup, but
	// cannot authorize a waiver without a full per-frame source and prompt.
	require.True(t, InspectCodexPrediction(c, []byte(prewarm)).marked)
	require.False(t, waived(prewarm))
	require.False(t, waived(fmt.Sprintf(frame, metadata, "custom")))
	require.False(t, waived(fmt.Sprintf(frame, strings.Replace(metadata, "prediction_source_turn_id", "other", 1), desktopPredictionPrompt)))
	multipart := strings.Replace(body, `."}]`, `."},{"type":"input_text","text":"extra"}]`, 1)
	require.True(t, gjson.Valid(multipart))
	require.False(t, waived(multipart))
	c.Request.Header.Add(openAIWSTurnMetadataHeader, metadata)
	require.False(t, waived(body))
	c.Request.Header.Set(openAIWSTurnMetadataHeader, handshake)
	require.Equal(t, desktopPredictionPrompt, InspectCodexPrediction(c, []byte(body)).candidate)
	require.True(t, waived(body))

	parent, _ := gin.CreateTestContext(httptest.NewRecorder())
	parent.Request = httptest.NewRequest("GET", "/v1/responses", nil)
	parent.Request.Header.Set("session-id", "parent")
	parent.Request.Header.Set("thread-id", "parent")
	hash := svc.GenerateSessionHash(parent, nil)
	require.NotEmpty(t, hash)
	require.Equal(t, hash, svc.GenerateSessionHash(c, []byte(body)))
	parent.Request.Header.Del("session-id")
	require.Equal(t, hash, svc.GenerateSessionHash(parent, []byte(`{"prompt_cache_key":"parent"}`)))

	// Exercise both native and OAuth passthrough ingress on one socket.
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough} {
		t.Run(mode, func(t *testing.T) {
			wsAccount := &Account{ID: account.ID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
				Schedulable: true, Concurrency: 1, Extra: map[string]any{"openai_oauth_responses_websockets_v2_mode": mode}}
			upstream := newStagedPassthroughConn()
			gateway := newPassthroughLifecycleService(cfg, upstream)
			native := &openAIWSCaptureConn{events: [][]byte{
				[]byte(`{"type":"response.completed","response":{"id":"resp_warm","model":"gpt-5.1"}}`),
				[]byte(`{"type":"response.completed","response":{"id":"resp_sample","model":"gpt-5.1","usage":{"input_tokens":20,"output_tokens":5}}}`),
			}}
			pool := newOpenAIWSConnPool(cfg)
			defer pool.Close()
			pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: native})
			gateway.openaiWSPool = pool

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			got := make(chan string, 1)
			second := make(chan string, 1)
			hooks := &OpenAIWSIngressHooks{
				BeforeRequest: func(turn int, payload []byte, _ string) error {
					if turn == 2 {
						second <- string(payload)
					}
					return nil
				},
				AfterTurn: func(turn int, _ *OpenAIForwardResult, err error) {
					if turn == 2 && err == nil {
						select {
						case raw := <-second:
							got <- raw
						default:
							got <- ""
						}
					}
				},
			}
			server, _ := startPassthroughHookRecordingServer(t, ctx, gateway, wsAccount, hooks)
			defer server.Close()
			conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &coderws.DialOptions{HTTPHeader: c.Request.Header})
			require.NoError(t, err)
			defer conn.CloseNow()
			for i, payload := range []string{prewarm, body} {
				writeOpenAIWSExecutionScopeRequest(t, conn, payload)
				if mode == OpenAIWSIngressModePassthrough {
					sent := requirePassthroughUpstreamWrite(t, upstream, time.Second)
					require.Equal(t, "parent", gjson.GetBytes(sent, "prompt_cache_key").String())
					upstream.Send(string(native.events[i]))
				}
				require.Equal(t, "response.completed", gjson.GetBytes(readOpenAIWSExecutionScopeEvent(t, conn), "type").String())
			}
			select {
			case raw := <-got:
				require.Equal(t, body, raw)
				require.True(t, waived(raw))
			case <-ctx.Done():
				t.Fatal("missing second turn")
			}
			if mode == OpenAIWSIngressModeCtxPool {
				require.Equal(t, "parent", gjson.GetBytes(captureOpenAIWSWrite(t, native, 1), "prompt_cache_key").String())
			}
		})
	}
}
