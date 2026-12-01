package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesOutputReasoningAlwaysHasSummaryArray(t *testing.T) {
	raw, err := json.Marshal(ResponsesOutput{Type: "reasoning", ID: "rs_1", EncryptedContent: "x"})
	require.NoError(t, err)
	require.True(t, gjson.GetBytes(raw, "summary").IsArray(), string(raw))
	require.Len(t, gjson.GetBytes(raw, "summary").Array(), 0)
	require.Equal(t, "x", gjson.GetBytes(raw, "encrypted_content").String())

	withSummary, err := json.Marshal(ResponsesOutput{Type: "reasoning", Summary: []ResponsesSummary{{Type: "summary_text", Text: "t"}}})
	require.NoError(t, err)
	require.Equal(t, "t", gjson.GetBytes(withSummary, "summary.0.text").String())

	// 其他类型输出不变：不会多出 summary 字段
	msg, err := json.Marshal(ResponsesOutput{Type: "message", ID: "m"})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(msg, "summary").Exists())
}

func TestAnthropicToResponsesResponse_SignatureOptIn(t *testing.T) {
	stop := "tool_use"
	resp := &AnthropicResponse{
		ID: "msg_1",
		Content: []AnthropicContentBlock{
			{Type: "thinking", Signature: "sig"},
			{Type: "tool_use", ID: "toolu_1", Name: "f", Input: json.RawMessage(`{}`)},
		},
		StopReason: &stop,
	}

	// 默认：只带 signature 的 thinking 块不出 reasoning 项（行为不变）
	plain := AnthropicToResponsesResponse(resp)
	require.Len(t, plain.Output, 1)
	require.Equal(t, "function_call", plain.Output[0].Type)

	opted := AnthropicToResponsesResponseWithOptions(resp, AnthropicToResponsesOptions{ThinkingSignatureAsEncryptedContent: true})
	require.Len(t, opted.Output, 2)
	require.Equal(t, "reasoning", opted.Output[0].Type)
	require.Equal(t, "sig", opted.Output[0].EncryptedContent)
	require.Equal(t, "function_call", opted.Output[1].Type)
}

func signatureOnlyThinkingEvents() []*AnthropicStreamEvent {
	idx0, idx1 := 0, 1
	return []*AnthropicStreamEvent{
		{Type: "message_start", Message: &AnthropicResponse{ID: "msg_1", Model: "m"}},
		{Type: "content_block_start", Index: &idx0, ContentBlock: &AnthropicContentBlock{Type: "thinking"}},
		{Type: "content_block_delta", Delta: &AnthropicDelta{Type: "signature_delta", Signature: "sig-1"}},
		{Type: "content_block_stop"},
		{Type: "content_block_start", Index: &idx1, ContentBlock: &AnthropicContentBlock{Type: "tool_use", ID: "toolu_1", Name: "f"}},
		{Type: "content_block_delta", Delta: &AnthropicDelta{Type: "input_json_delta", PartialJSON: `{"a":1}`}},
		{Type: "content_block_stop"},
		{Type: "message_delta", Delta: &AnthropicDelta{StopReason: "tool_use"}, Usage: &AnthropicUsage{OutputTokens: 3}},
		{Type: "message_stop"},
	}
}

func TestAnthropicEventToResponses_SignatureDeltaDefaultDropped(t *testing.T) {
	state := NewAnthropicEventToResponsesState()
	var events []ResponsesStreamEvent
	for _, evt := range signatureOnlyThinkingEvents() {
		events = append(events, AnthropicEventToResponsesEvents(evt, state)...)
	}
	for _, evt := range events {
		if evt.Type == "response.output_item.done" && evt.Item.Type == "reasoning" {
			require.Empty(t, evt.Item.EncryptedContent)
		}
	}
}

func TestAnthropicEventToResponses_SignatureDeltaToEncryptedContent(t *testing.T) {
	state := NewAnthropicEventToResponsesState()
	state.ThinkingSignatureAsEncryptedContent = true
	var events []ResponsesStreamEvent
	for _, evt := range signatureOnlyThinkingEvents() {
		events = append(events, AnthropicEventToResponsesEvents(evt, state)...)
	}

	var done []ResponsesOutput
	for _, evt := range events {
		require.NotEqual(t, "response.reasoning_summary_text.done", evt.Type, "signature-only reasoning has no summary part")
		if evt.Type == "response.output_item.done" {
			done = append(done, *evt.Item)
		}
	}
	require.Len(t, done, 2)
	require.Equal(t, "reasoning", done[0].Type)
	require.Equal(t, "sig-1", done[0].EncryptedContent)
	require.Equal(t, "function_call", done[1].Type)
	require.Equal(t, `{"a":1}`, done[1].Arguments)

	completed := events[len(events)-1]
	require.Equal(t, "response.completed", completed.Type)
	require.Len(t, completed.Response.Output, 2)
	require.Equal(t, "sig-1", completed.Response.Output[0].EncryptedContent)
}
