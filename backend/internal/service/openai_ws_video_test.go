//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSHTTPBridgeVideoContinuation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const user = `{"type":"message","role":"user","content":[
		{"type":"input_video_reference","execution":"client","video_id":"clip"}
	]}`
	const meta = `{"type":"video_metadata_call","id":"vmc_1","call_id":"call_meta","execution":"client","video_id":"clip"}`
	const info = `{"type":"video_metadata_call_output","call_id":"call_meta","execution":"client",
		"output":{"width":128,"height":128,"duration_seconds":3,"source_fps":1,"has_audio":false}}`
	const reasoning = `{"type":"reasoning","summary":[],"encrypted_content":"opaque"}`
	const read = `{"type":"video_read_call","id":"vrc_2","call_id":"call_read","video_id":"clip",` +
		`"start_seconds":0,"end_seconds":1,"modalities":["frames"],"frames":{"fps":1},"status":"completed"}`
	// The response may omit execution. The replay input requires it.
	replayRead := `{"execution":"client",` + read[1:]
	const result = `{"type":"video_read_call_output","call_id":"call_read","execution":"client",
		"output":"Frame unavailable","status":"completed"}`
	const tools = `[{"type":"video_read","execution":"client"}]`

	response := func(id, item string) *http.Response {
		data := fmt.Sprintf(`data: {"type":"response.completed","response":{"id":%q,"model":"gpt-6.3-astra",`+
			`"status":"completed","output":[%s],"usage":{"input_tokens":1,"output_tokens":1}}}`, id, item)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(data + "\n\n")),
		}
	}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		response("resp_1", meta), response("resp_2", reasoning+","+read), response("resp_3", ""),
	}}
	cfg := newWSFailLoudTestConfig()
	cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
	svc := &OpenAIGatewayService{
		cfg: cfg, httpUpstream: upstream, cache: &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
	}
	account := &Account{
		ID: 9123, Name: "video", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Concurrency: 1, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "test-token"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}
	server, done := startWSIngressTestServer(t, svc, account)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()
	// Turn 2 names its parent. Turn 3 relies on matching the result to the
	// preceding read on the same connection. HTTP needs the full sequence.
	for i, fields := range []string{
		`"input":[` + user + `]`,
		`"previous_response_id":"resp_1","input":[` + info + `]`,
		`"input":[` + result + `]`,
	} {
		req := fmt.Sprintf(`{"type":"response.create","store":false,"model":"gpt-6.3-astra","tools":%s,%s}`, tools, fields)
		require.NoError(t, client.Write(ctx, websocket.MessageText, []byte(req)))
		_, event, err := client.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("resp_%d", i+1), gjson.GetBytes(event, "response.id").String(), string(event))
		if i == 1 {
			require.JSONEq(t, read, gjson.GetBytes(event, "response.output.1").Raw)
		}
	}
	require.NoError(t, client.Close(websocket.StatusNormalClosure, "done"))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.Len(t, upstream.bodies, 3)
	for i, items := range [][]string{{user}, {user, meta, info}, {user, meta, info, reasoning, replayRead, result}} {
		require.False(t, gjson.GetBytes(upstream.bodies[i], "previous_response_id").Exists())
		require.JSONEq(t, tools, gjson.GetBytes(upstream.bodies[i], "tools").Raw)
		require.JSONEq(t, "["+strings.Join(items, ",")+"]", gjson.GetBytes(upstream.bodies[i], "input").Raw, "turn %d", i+1)
	}
}

func TestOpenAIWSVideoReplayPreservesHostedReads(t *testing.T) {
	const read = `{"type":"video_read_call","id":"vrc_1","call_id":"call_hosted","execution":"server","file_id":"file_1","status":"completed"}`
	const output = `{"type":"video_read_call_output","call_id":"call_hosted","execution":"server","status":"completed","output":"unavailable"}`
	var collector openAIWSToolCallReplayCollector
	collector.AddEvent("response.output_item.done", []byte(`{"item":`+read+`}`))
	collector.AddEvent("response.completed", []byte(`{"response":{"output":[`+read+`,`+output+`]}}`))
	require.Equal(t, []json.RawMessage{json.RawMessage(read), json.RawMessage(output)}, collector.Items())
	require.Equal(t, collector.AllItems(), collector.Items())
}

func TestOpenAIWSVideoRetryRequiresMatchingCall(t *testing.T) {
	for _, typ := range []string{"video_metadata_call", "video_read_call"} {
		t.Run(typ, func(t *testing.T) {
			payload := []byte(`{"type":"response.create","previous_response_id":"resp_parent"}`)
			call := json.RawMessage(`{"type":"` + typ + `","id":"item_1","call_id":"call_video"}`)
			output := json.RawMessage(`{"type":"` + typ + `_output","call_id":"call_video","output":"unavailable"}`)
			_, safe, err := buildOpenAIWSCurrentTurnRetryPayload(payload, []json.RawMessage{output}, true, "gpt-6.3-astra")
			require.NoError(t, err)
			require.False(t, safe)
			retry, safe, err := buildOpenAIWSCurrentTurnRetryPayload(payload, []json.RawMessage{call, output}, true, "gpt-6.3-astra")
			require.NoError(t, err)
			require.True(t, safe)
			require.False(t, gjson.GetBytes(retry, "previous_response_id").Exists())
			require.JSONEq(t, string(call), gjson.GetBytes(retry, "input.0").Raw)
			require.JSONEq(t, string(output), gjson.GetBytes(retry, "input.1").Raw)
		})
	}
}
