package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPrepareResponsesWSReplay(t *testing.T) {
	_, history, err := PrepareResponsesWSReplay([]byte(`{"input":"initial question"}`), nil, false, 4096, nil)
	require.NoError(t, err)
	history = append(history, json.RawMessage(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}`))
	body, _, err := PrepareResponsesWSReplay([]byte(`{"previous_response_id":"resp_first","input":"next question"}`), history, true, 4096, nil)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
	require.JSONEq(t, `[
		{"type":"message","role":"user","content":"initial question"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]},
		{"type":"message","role":"user","content":"next question"}
	]`, gjson.GetBytes(body, "input").Raw)

	_, _, err = PrepareResponsesWSReplay([]byte(`{"previous_response_id":"resp_first","input":[{"type":"function_call_output","call_id":"absent","output":"result"}]}`),
		history, true, 4096, nil)
	require.ErrorIs(t, err, ErrResponsesWSReplayMissingToolCall)
}

func TestResponsesWSReplayOutputLimit(t *testing.T) {
	const call = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":"{}"}`
	remaining := len(call) + len("fc_1") + responsesWSBridgeHistoryItemOverhead
	output := NewResponsesWSReplayOutput(func(size int) bool {
		if size > remaining {
			return false
		}
		remaining -= size
		return true
	})
	output.AddEvent("response.output_item.done", []byte(`{"item":`+call+`}`))
	output.AddEvent("response.completed", []byte(`{"response":{"output":[`+call+`]}}`))
	items, complete := output.Snapshot()
	require.True(t, complete)
	require.Len(t, items, 1)
	require.Zero(t, remaining)
	output.AddEvent("response.output_item.done", []byte(`{"item":{"type":"message","role":"assistant","content":"extra"}}`))
	items, complete = output.Snapshot()
	require.False(t, complete)
	require.Empty(t, items)
}
