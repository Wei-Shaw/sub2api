package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestNormalizeOpenAIResponsesInputItemTypes_BackfillsMessageRoles(t *testing.T) {
	body := []byte(`{
		"model":"deepseek-v4.1-flash",
		"input":[
			{"role":"system","content":"be concise"},
			{"role":"developer","type":null,"content":"follow rules"},
			{"role":"user","type":"","content":[{"type":"input_text","text":"hi"}]},
			{"role":"assistant","content":[{"type":"output_text","text":"hello"}]},
			{"role":"assistant","type":"   ","content":"world"}
		]
	}`)

	out, changed, err := normalizeOpenAIResponsesInputItemTypes(body)
	require.NoError(t, err)
	require.True(t, changed)
	require.True(t, gjson.ValidBytes(out))

	items := gjson.GetBytes(out, "input").Array()
	require.Len(t, items, 5)
	for i, item := range items {
		require.Equal(t, "message", item.Get("type").String(), "item %d should backfill type=message", i)
	}
	require.Equal(t, "hello", items[3].Get("content.0.text").String())
	require.Equal(t, "world", items[4].Get("content").String())
}

func TestNormalizeOpenAIResponsesInputItemTypes_PreservesExistingAndNonMessageItems(t *testing.T) {
	fixtures := []struct {
		name string
		body string
	}{
		{
			name: "already_typed_items",
			body: `{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":"hi"},{"type":"message","role":"assistant","content":"ok"},{"type":"function_call","call_id":"call_1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"ok"},{"type":"reasoning","id":"rs_1","summary":[]},{"type":"item_reference","id":"msg_1"}]}`,
		},
		{
			name: "non_message_roles_not_backfilled",
			body: `{"model":"gpt-5.4","input":[{"role":"tool","content":"result"},{"role":"function","name":"fn","content":"result"},{"role":"custom_role","content":"opaque"},{"content":"missing_role"}]}`,
		},
		{
			name: "non_string_non_null_type_not_overwritten",
			body: `{"model":"gpt-5.4","input":[{"role":"assistant","type":123,"content":"bad"},{"role":"user","type":{},"content":"bad"},{"role":"user","type":false,"content":"bad"}]}`,
		},
		{
			name: "string_input_or_missing_or_non_object_elements",
			body: `{"model":"gpt-5.4","input":"plain string"}`,
		},
		{
			name: "empty_input_array",
			body: `{"model":"gpt-5.4","input":[]}`,
		},
		{
			name: "scalar_input_elements",
			body: `{"model":"gpt-5.4","input":[null,42,"raw"]}`,
		},
		{
			name: "missing_input",
			body: `{"model":"gpt-5.4"}`,
		},
	}

	for _, tt := range fixtures {
		t.Run(tt.name, func(t *testing.T) {
			orig := []byte(tt.body)
			out, changed, err := normalizeOpenAIResponsesInputItemTypes(orig)
			require.NoError(t, err)
			require.False(t, changed)
			require.True(t, bytes.Equal(orig, out))
		})
	}
}

func TestNormalizeOpenAIResponsesInputItemTypes_InvalidJSONRemainsUntouched(t *testing.T) {
	for _, raw := range []string{
		"",
		`{"input":[{"role":"assistant","content":"hi"}]} trailing`,
		`{"input":[{"role":"assistant","content":"hi"}]`,
		`[{"role":"assistant","content":"hi"}]`,
	} {
		orig := []byte(raw)
		out, changed, err := normalizeOpenAIResponsesInputItemTypes(orig)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, orig, out)
	}
}

func TestNormalizeOpenAIResponsesInputItemTypes_DuplicateKeysFollowLastWins(t *testing.T) {
	// Item-level duplicate "type" where last wins with empty string -> should backfill.
	bodyBackfill := []byte(`{"model":"gpt-5.4","input":[{"role":"assistant","type":"reasoning","type":"","content":"hi"}]}`)
	out, changed, err := normalizeOpenAIResponsesInputItemTypes(bodyBackfill)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "message", gjson.GetBytes(out, "input.0.type").String())

	// Item-level duplicate "type" where last wins with non-empty type -> should keep "message" or "reasoning" untouched.
	bodyKeep := []byte(`{"model":"gpt-5.4","input":[{"role":"assistant","type":"","type":"message","content":"hi"}]}`)
	outKeep, changedKeep, err := normalizeOpenAIResponsesInputItemTypes(bodyKeep)
	require.NoError(t, err)
	require.False(t, changedKeep)
	require.Equal(t, bodyKeep, outKeep)

	// Top-level duplicate "input" where last wins with typeless assistant item.
	bodyDupInput := []byte(`{"model":"gpt-5.4","input":[],"input":[{"role":"assistant","content":"hi"}]}`)
	outDupInput, changedDupInput, err := normalizeOpenAIResponsesInputItemTypes(bodyDupInput)
	require.NoError(t, err)
	require.True(t, changedDupInput)
	require.Equal(t, "message", gjson.GetBytes(outDupInput, "input.0.type").String())
}

func TestNormalizeOpenAIResponsesInputItemTypes_PreservesLargeImageAndPrecision(t *testing.T) {
	imagePayload := strings.Repeat("A", 2<<20)
	body := []byte(`{"model":"gpt-5.4","opaque":9007199254740993,"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + imagePayload + `"}]},{"role":"assistant","content":"looked at image"}]}`)

	out, changed, err := normalizeOpenAIResponsesInputItemTypes(body)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "9007199254740993", gjson.GetBytes(out, "opaque").Raw)
	require.Equal(t, "message", gjson.GetBytes(out, "input.1.type").String())
	require.Equal(t, "data:image/png;base64,"+imagePayload, gjson.GetBytes(out, "input.0.content.0.image_url").String())
}

func TestNormalizeOpenAIResponsesInputItemTypes_EnablesItemIDSanitization(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","input":[{"id":"item_bad_msg","call_id":"call_stray","role":"assistant","content":"hi"}]}`)

	typed, changed, err := normalizeOpenAIResponsesInputItemTypes(body)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "message", gjson.GetBytes(typed, "input.0.type").String())

	sanitized, sanitizedChanged, err := sanitizeOpenAIResponsesInputItemIDs(typed)
	require.NoError(t, err)
	require.True(t, sanitizedChanged)
	require.False(t, gjson.GetBytes(sanitized, "input.0.id").Exists())
	require.False(t, gjson.GetBytes(sanitized, "input.0.call_id").Exists())
}

func TestNormalizeOpenAIResponsesWebSocketCompatibility_BackfillsOmittedMessageType(t *testing.T) {
	account := newOpenAIImageGenerationControlTestAccount()
	body := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}]}`)

	out, changed, err := normalizeOpenAIResponsesWebSocketCompatibilityBodyWithConfig(nil, body, account, false)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "message", gjson.GetBytes(out, "input.0.type").String())
	require.Equal(t, "message", gjson.GetBytes(out, "input.1.type").String())
}

func TestOpenAIGatewayService_Forward_BackfillsOmittedMessageType(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, stream := range []bool{false, true} {
		name := "non_stream"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			var resp *http.Response
			if stream {
				upstreamSSE := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test\",\"model\":\"deepseek-v4-1-flash-1017\",\"output\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":2,\"total_tokens\":12}}}\n\ndata: [DONE]\n\n"
				resp = &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(upstreamSSE)),
				}
			} else {
				resp = &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"resp_test","model":"deepseek-v4-1-flash-1017","output":[],"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`)),
				}
			}

			upstream := &httpUpstreamRecorder{resp: resp}
			svc := newOpenAIImageGenerationControlTestService(upstream)
			c, _ := newOpenAIImageGenerationControlTestContext(false, "Kilo-Code/7.8.40")
			account := newOpenAIImageGenerationControlTestAccount()
			account.Credentials["base_url"] = "https://api.mistral.ai/v1"
			account.Credentials["model_mapping"] = map[string]any{"deepseek-v4.1-flash": "deepseek-v4-1-flash-1017"}

			streamFlag := "false"
			if stream {
				streamFlag = "true"
			}
			body := []byte(`{"model":"deepseek-v4.1-flash","stream":` + streamFlag + `,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"ping"}]},{"role":"assistant","content":[{"type":"output_text","text":"pong"}]},{"role":"user","content":[{"type":"input_text","text":"again"}]}]}`)

			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "message", gjson.GetBytes(upstream.lastBody, "input.0.type").String())
			require.Equal(t, "message", gjson.GetBytes(upstream.lastBody, "input.1.type").String())
			require.Equal(t, "message", gjson.GetBytes(upstream.lastBody, "input.2.type").String())
			require.Equal(t, "pong", gjson.GetBytes(upstream.lastBody, "input.1.content.0.text").String())
		})
	}
}
